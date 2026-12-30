package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	fetchBin     = "/usr/local/bin/wal-g"
	fetchKey     = "/run/walg-key"
	fetchStore   = "/backup"
	filePrefix   = "WALG_FILE_PREFIX="
	sshKeyPrefix = "SSH_PRIVATE_KEY_PATH="
	hostCAs      = "/etc/ssl/certs/ca-certificates.crt"
	baseFolder   = "basebackups_005"
	baseSentinel = "_backup_stop_sentinel.json"
	fuseMagic    = 0x65735546
)

var hostLoader = map[string][2]string{
	"amd64": {"/lib64/ld-linux-x86-64.so.2", "/usr/lib/x86_64-linux-gnu"},
	"arm64": {"/lib/ld-linux-aarch64.so.1", "/usr/lib/aarch64-linux-gnu"},
}

type baseFetch struct {
	cli    *client.Client
	target db.PgInstance
	w      *walg
	backup string
	log    Logger
}

func bindRO(source, target string) mount.Mount {
	return mount.Mount{Type: mount.TypeBind, Source: source, Target: target, ReadOnly: true}
}

func (s *Service) unpackBase(ctx context.Context, f baseFetch) error {
	tmp, err := s.walTmp("fetch-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.Chmod(f.w.bin, 0o755); err != nil { //nolint:gosec
		return err
	}
	cfg, hc, err := s.fetchSpec(f, tmp)
	if err != nil {
		return err
	}
	res, err := f.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc})
	if err != nil {
		return fmt.Errorf("wal-g container: %w", err)
	}
	defer engine.ForceRemove(ctx, f.cli, res.ID, true)
	if _, err := f.cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start the wal-g container: %w", err)
	}
	tail := &textx.TailWriter{Max: 64 << 10}
	code, err := followContainer(ctx, f.cli, res.ID, io.MultiWriter(f.log, tail), io.MultiWriter(f.log, tail))
	if err != nil || code == 0 {
		return err
	}
	return fmt.Errorf("wal-g backup-fetch: %s", walgError(tail.String()))
}

func (s *Service) fetchSpec(f baseFetch, tmp string) (*container.Config, *container.HostConfig, error) {
	loader, ok := hostLoader[runtime.GOARCH]
	if !ok {
		return nil, nil, fmt.Errorf("wal-g does not run on %s", runtime.GOARCH)
	}
	data := dataTarget(int(f.target.Major))
	mounts := []mount.Mount{
		{Type: mount.TypeVolume, Source: ContainerName(f.target.Name), Target: data, VolumeOptions: &mount.VolumeOptions{NoCopy: true}},
		bindRO(f.w.bin, fetchBin), bindRO(loader[0], loader[0]), bindRO(loader[1], loader[1]),
	}
	if _, err := os.Stat(hostCAs); err == nil {
		mounts = append(mounts, bindRO(hostCAs, hostCAs))
	}
	env := []string{"HOME=/tmp", "TMPDIR=/tmp"}
	network := container.NetworkMode("host")
	for _, e := range f.w.env {
		name, value, _ := strings.Cut(e, "=")
		switch {
		case slices.Contains([]string{"PATH", "HOME", "TMPDIR"}, name) || strings.HasPrefix(name, "PG"):
			continue
		case strings.HasPrefix(e, filePrefix):
			shared, err := shareBackup(value, f.backup, tmp)
			if err != nil {
				return nil, nil, err
			}
			mounts, network, e = append(mounts, shared...), "none", filePrefix+fetchStore
		case strings.HasPrefix(e, sshKeyPrefix):
			key := filepath.Join(tmp, "key")
			if err := s.copyKey(value, key); err != nil {
				return nil, nil, err
			}
			mounts, e = append(mounts, bindRO(key, fetchKey)), sshKeyPrefix+fetchKey
		}
		env = append(env, e)
	}
	uid := strconv.Itoa(pgUID)
	cfg := &container.Config{
		Image:      f.target.Image,
		Entrypoint: []string{fetchBin},
		Cmd:        []string{"backup-fetch", path.Join(data, pgdataRel(int(f.target.Major))), f.backup},
		Env:        env,
		User:       uid + ":" + uid,
		Labels:     map[string]string{labelSystem: "true", labelComp: "postgres-tool", labelPG: f.target.ID},
	}
	hc := &container.HostConfig{
		NetworkMode:    network,
		ReadonlyRootfs: true,
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		Tmpfs:          map[string]string{"/tmp": ""},
		Mounts:         mounts,
	}
	return cfg, hc, nil
}

func (s *Service) copyKey(src, dst string) error {
	if err := copyFile(src, dst); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return s.chownFile(f, pgUID, pgUID)
}

func backupEntries(name string) []string {
	return []string{path.Join(baseFolder, name), path.Join(baseFolder, name+baseSentinel)}
}

func copySize(w *walg, name string) (int64, error) {
	i := slices.IndexFunc(w.env, func(e string) bool { return strings.HasPrefix(e, filePrefix) })
	if i < 0 {
		return 0, nil
	}
	root, err := os.OpenRoot(strings.TrimPrefix(w.env[i], filePrefix))
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	entries := backupEntries(name)
	if openToAll(root, entries) {
		return 0, nil
	}
	return backupSize(root, entries)
}

func shareBackup(dir, name, tmp string) ([]mount.Mount, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	entries := backupEntries(name)
	from := dir
	if !openToAll(root, entries) {
		if err := copyBackup(root, entries, tmp); err != nil {
			return nil, fmt.Errorf("copy the base backup for unpacking: %w", err)
		}
		from = tmp
	}
	out := make([]mount.Mount, len(entries))
	for i, e := range entries {
		out[i] = bindRO(filepath.Join(from, e), path.Join(fetchStore, e))
	}
	return out, nil
}

func modeForAll(fi fs.FileInfo) fs.FileMode {
	if fi.IsDir() {
		return fi.Mode().Perm() | 0o005
	}
	return fi.Mode().Perm() | 0o004
}

func closedToOthers(dir string) bool {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for {
		if fi, err := os.Stat(dir); err == nil && fi.Mode().Perm()&0o001 == 0 {
			return true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
}

func openToAll(root *os.Root, entries []string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(root.Name(), &st); err != nil || st.Type == fuseMagic {
		return false
	}
	closed := closedToOthers(filepath.Join(root.Name(), baseFolder))
	for _, e := range entries {
		if err := fs.WalkDir(root.FS(), e, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := root.Lstat(p)
			if err != nil || modeForAll(fi) == fi.Mode().Perm() {
				return err
			}
			if !fi.IsDir() && !fi.Mode().IsRegular() {
				return errors.New("unexpected file type")
			}
			if !closed {
				return fs.ErrPermission
			}
			if err := root.Chmod(p, modeForAll(fi)); err != nil {
				return err
			}
			if fi, err = root.Lstat(p); err == nil && modeForAll(fi) != fi.Mode().Perm() {
				err = fs.ErrPermission
			}
			return err
		}); err != nil {
			return false
		}
	}
	return true
}

func walkBackup(root *os.Root, entries []string, each func(p string, fi fs.FileInfo) error) error {
	for _, e := range entries {
		if err := fs.WalkDir(root.FS(), e, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			return each(p, fi)
		}); err != nil {
			return err
		}
	}
	return nil
}

func backupSize(root *os.Root, entries []string) (int64, error) {
	var size int64
	err := walkBackup(root, entries, func(_ string, fi fs.FileInfo) error {
		size += fi.Size()
		return nil
	})
	return size, err
}

func copyBackup(root *os.Root, entries []string, tmp string) error {
	size, err := backupSize(root, entries)
	if err != nil {
		return err
	}
	if err := hostres.CheckFree(tmp, "copy of the base backup ("+fsutil.HumanBytes(size)+")", size); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(tmp, baseFolder), 0o700); err != nil {
		return err
	}
	return walkBackup(root, entries, func(p string, fi fs.FileInfo) error {
		dst := filepath.Join(tmp, filepath.FromSlash(p))
		if fi.IsDir() {
			if err := os.Mkdir(dst, 0o700); err != nil {
				return err
			}
			return os.Chmod(dst, 0o755) //nolint:gosec
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		in, err := root.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if err == nil {
			err = out.Chmod(0o644)
		}
		return errors.Join(err, out.Close())
	})
}
