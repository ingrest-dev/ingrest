package compose

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/osuser"
)

func NumericUser(s string) (int, int, bool) {
	name, group, grouped := strings.Cut(s, ":")
	uid, err := strconv.Atoi(name)
	if err != nil || uid <= 0 {
		return 0, 0, false
	}
	if !grouped {
		return uid, uid, true
	}
	gid, err := strconv.Atoi(group)
	if err != nil || gid < 0 {
		return 0, 0, false
	}
	return uid, gid, true
}

func HostOwner(runtime string, uid, gid int) (int, int, error) {
	name := engine.UserOf(runtime)
	if name == "" {
		return uid, gid, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	return MapOwner(uid, gid, u, "/etc/subuid", "/etc/subgid")
}

func MapOwner(cuid, cgid int, u *user.User, subuid, subgid string) (int, int, error) {
	uid, ok := engine.MapSubID(cuid, engine.SubRanges(subuid, u.Username, u.Uid))
	if !ok {
		return 0, 0, fmt.Errorf("uid %d is outside the subuid range of %s", cuid, u.Username)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return 0, 0, err
	}
	if cgid != 0 {
		var ok bool
		if gid, ok = engine.MapSubID(cgid, engine.SubRanges(subgid, u.Username, u.Uid)); !ok {
			return 0, 0, fmt.Errorf("gid %d is outside the subgid range of %s", cgid, u.Username)
		}
	}
	return uid, gid, nil
}

func OwnedByHost(fi fs.FileInfo, uid, gid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int64(st.Uid) == int64(uid) && int64(st.Gid) == int64(gid)
}

type ChownFunc func(root *os.Root, path string, uid, gid int) error

func Lchown(root *os.Root, path string, uid, gid int) error {
	return root.Lchown(path, uid, gid)
}

func ApplyOwner(root *os.Root, path string, uid, gid int, chown ChownFunc) (bool, error) {
	if err := root.MkdirAll(path, 0o750); err != nil {
		return false, err
	}
	fi, err := root.Lstat(path)
	if err != nil {
		return false, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is a symlink", path)
	}
	if OwnedByHost(fi, uid, gid) {
		return false, nil
	}
	return true, fs.WalkDir(root.FS(), path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return chown(root, p, uid, gid)
	})
}

func Cred(runtime string) (*syscall.Credential, error) {
	name := engine.UserOf(runtime)
	if name == "" {
		return nil, nil
	}
	a, err := osuser.Lookup(name)
	if err != nil {
		return nil, err
	}
	return a.Credential(), nil
}
