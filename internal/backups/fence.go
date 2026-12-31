package backups

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/ingrest-dev/ingrest/internal/mounts"
)

const (
	FenceCommand = "restic-fence"
	maxFences    = 1000
	maxLinks     = 255
)

var FenceExe string

var systemTrees = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/run", "/sbin", "/sys", "/usr"}

func holds(dir, p string) bool {
	return dir == "/" || p == dir || inside(dir, p)
}

func walkLinks(path string) (links []string, real string) {
	rest, cur := strings.Split(filepath.Clean(path), "/"), "/"
	for len(rest) > 0 {
		c := rest[0]
		rest = rest[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		p := filepath.Join(cur, c)
		to, err := os.Readlink(p)
		if err != nil || len(links) >= maxLinks {
			cur = p
			continue
		}
		links = append(links, p)
		if filepath.IsAbs(to) {
			cur = "/"
		}
		rest = append(strings.Split(to, "/"), rest...)
	}
	return links, cur
}

func fencePoints(sources, uses []string) []string {
	keep := slices.Clone(systemTrees)
	for _, p := range slices.Concat(sources, uses) {
		links, _ := walkLinks(p)
		keep = append(keep, links...)
	}
	keep = append(keep, filepath.Join(homeDir(), ".ssh"))
	var out []string
	var add func(dir string)
	add = func(dir string) {
		if len(out) >= maxFences || slices.ContainsFunc(slices.Concat(keep, out), func(k string) bool { return holds(k, dir) }) {
			return
		}
		if !slices.ContainsFunc(keep, func(k string) bool { return holds(dir, k) }) {
			out = append(out, dir)
			return
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.IsDir() {
				add(filepath.Join(dir, e.Name()))
			}
		}
	}
	for _, p := range sources {
		_, dir := walkLinks(p)
		if st, err := os.Lstat(dir); err == nil && st.IsDir() {
			add(dir)
		}
	}
	return out
}

func (s *Service) guardSources(r *repo, bin string, args []string) (string, []string) {
	if FenceExe == "" || len(r.sources) == 0 {
		return bin, args
	}
	uses := []string{bin, s.backupsDir("cache"), s.backupsDir("tmp"), s.backupsDir("keys"), homeDir()}
	if r.view.kind == KindLocal {
		uses = append(uses, r.url)
	}
	points := fencePoints(r.sources, uses)
	if len(points) == 0 {
		return bin, args
	}
	full := append([]string{FenceCommand, strconv.Itoa(len(points))}, points...)
	return FenceExe, append(append(full, bin), args...)
}

func RunFenced(args []string) error {
	if len(args) == 0 {
		return errors.New("no folders given")
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 0 || len(args) < n+2 {
		return errors.New("bad arguments")
	}
	points, cmd := args[1:n+1], args[n+1:]
	runtime.LockOSThread()
	if err := fence(points); err != nil {
		fmt.Fprintf(os.Stderr, "note: the backup runs without the guard against links that change meanwhile: %v\n", err)
	}
	return &fs.PathError{Op: "exec", Path: cmd[0], Err: syscall.Exec(cmd[0], cmd, os.Environ())}
}

func fence(points []string) error {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	loose := looseMounts(string(raw))
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("new mount namespace: %w", err)
	}
	if err := unix.Mount("", "/", "", unix.MS_SLAVE|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("detach the mounts: %w", err)
	}
	var errs []error
	for _, p := range points {
		if i := slices.IndexFunc(loose, func(m string) bool { return holds(p, m) }); i >= 0 {
			errs = append(errs, fmt.Errorf("%s holds the mount %s that cannot be guarded", p, loose[i]))
			continue
		}
		if err := unix.Mount(p, p, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		if err := unix.MountSetattr(unix.AT_FDCWD, p, unix.AT_RECURSIVE, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSYMFOLLOW}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

func looseMounts(raw string) []string {
	var out []string
	for line := range strings.Lines(raw) {
		head, tail, ok := strings.Cut(line, " - ")
		if !ok || !strings.HasPrefix(tail, "autofs ") && !slices.Contains(strings.Fields(head), "unbindable") {
			continue
		}
		for _, e := range mounts.Parse(line) {
			out = append(out, e.Mount)
		}
	}
	return out
}
