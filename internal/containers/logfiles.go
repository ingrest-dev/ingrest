package containers

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"golang.org/x/sys/unix"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/osuser"
)

type ContainerLogFile struct {
	Runtime string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Driver  string `json:"driver"`
	MaxSize string `json:"max_size,omitempty"`
	MaxFile int    `json:"max_file,omitempty"`
	Size    int64  `json:"size" doc:"Bytes of the log files on disk, rotated ones included"`
	Limited bool   `json:"limited" doc:"The log is rotated or kept outside of files"`
	Path    string `json:"-"`
}

func (s *Service) LogFiles(ctx context.Context) ([]ContainerLogFile, error) {
	ctx, cancel := context.WithTimeout(ctx, listWait)
	defer cancel()
	out := []ContainerLogFile{}
	for _, h := range s.runtimes(ctx) {
		ids, err := containerIDs(ctx, h)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", h.rt.Name(), err)
		}
		root := ""
		if info, err := h.rt.Info(ctx); err == nil {
			root = info.RootDir
		}
		found, _ := inspectAll(ctx, h, ids)
		for _, c := range found {
			out = append(out, logFileOf(h.rt.Name(), c, root))
		}
	}
	slices.SortFunc(out, func(a, b ContainerLogFile) int { return cmp.Compare(b.Size, a.Size) })
	return out, nil
}

func logFile(ctx context.Context, h handle, id, root string) (ContainerLogFile, error) {
	ins, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return ContainerLogFile{}, err
	}
	return logFileOf(h.rt.Name(), ins.Container, root), nil
}

func logFileOf(kind string, c container.InspectResponse, root string) ContainerLogFile {
	f := ContainerLogFile{Runtime: kind, ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), Path: c.LogPath}
	if c.HostConfig != nil {
		f.Driver = c.HostConfig.LogConfig.Type
		f.MaxSize = c.HostConfig.LogConfig.Config["max-size"]
		f.MaxFile, _ = strconv.Atoi(c.HostConfig.LogConfig.Config["max-file"])
	}
	switch f.Driver {
	case "json-file":
		f.Limited = f.MaxSize != ""
		f.Size = globSize(f.Path + "*")
	case "local":
		f.Limited = true
		if root != "" {
			f.Path = filepath.Join(root, "containers", c.ID, "local-logs", "container.log")
			f.Size = globSize(f.Path + "*")
		}
	default:
		f.Limited, f.Path = true, ""
	}
	return f
}

func globSize(pattern string) int64 {
	matches, _ := filepath.Glob(pattern)
	var n int64
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.Mode().IsRegular() {
			n += st.Size()
		}
	}
	return n
}

func (s *Service) TruncateLog(ctx context.Context, runtime, id string) (int64, error) {
	h, err := s.handle(ctx, runtime)
	if err != nil {
		return 0, err
	}
	ictx, cancel := context.WithTimeout(ctx, s.limit())
	defer cancel()
	f, err := logFile(ictx, h, id, "")
	if err != nil {
		return 0, runtimeErr(err)
	}
	if f.Driver != "json-file" || f.Path == "" {
		return 0, invalid("id", "the log of %s is not a plain file", f.Name)
	}
	ref, err := os.OpenFile(f.Path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer func() { _ = ref.Close() }()
	st, err := ref.Stat()
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() || !ownedBy(runtime, st) {
		return 0, invalid("id", "the log of %s is not a file of its runtime user", f.Name)
	}
	file, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", ref.Fd()), os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()
	return st.Size(), file.Truncate(0)
}

func runtimeUser(runtime string) (uint32, []engine.SubRange, bool) {
	name := engine.UserOf(runtime)
	if name == "" {
		return 0, nil, false
	}
	u, err := osuser.Lookup(name)
	if err != nil {
		return 0, nil, true
	}
	return u.UID, engine.SubRanges("/etc/subuid", name, strconv.FormatUint(uint64(u.UID), 10)), true
}

func ownedBy(runtime string, fi os.FileInfo) bool {
	uid, subs, rootless := runtimeUser(runtime)
	if !rootless {
		return true
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || uid == 0 {
		return false
	}
	if st.Uid == uid {
		return true
	}
	return slices.ContainsFunc(subs, func(r engine.SubRange) bool { return int(st.Uid) >= r.Start && int(st.Uid) < r.Start+r.Count })
}
