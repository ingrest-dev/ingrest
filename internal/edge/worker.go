package edge

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/osuser"
)

const (
	WorkerUser = "ingrest-edge"

	imageUID = 100
	imageGID = 101
	etcDir   = "etc"
)

type worker struct {
	uid, gid int
}

func lookupWorker() (worker, error) {
	a, err := osuser.Lookup(WorkerUser)
	if err != nil {
		return worker{}, err
	}
	return worker{int(a.UID), int(a.GID)}, nil
}

func ensureWorker() worker {
	if os.Geteuid() != 0 {
		return worker{imageUID, imageGID}
	}
	if w, err := lookupWorker(); err == nil {
		return w
	}
	out, err := exec.CommandContext(context.Background(), "useradd", "--system", "--user-group", "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", WorkerUser).CombinedOutput()
	if err != nil {
		slog.Error("create web server worker user", "err", err, "output", string(out))
	}
	w, err := lookupWorker()
	if err != nil {
		slog.Error("web server worker user", "err", err)
		return worker{imageUID, imageGID}
	}
	return w
}

func (m *Manager) worker() worker {
	m.workerOnce.Do(func() {
		if m.workerIDs == nil {
			w := ensureWorker()
			m.workerIDs = &w
		}
	})
	return *m.workerIDs
}

func (m *Manager) WorkerGID() int { return m.worker().gid }

func (m *Manager) Worker() WorkerInfo {
	w := m.worker()
	info := WorkerInfo{UID: w.uid, GID: w.gid}
	if w.uid != imageUID || w.gid != imageGID {
		info.User = WorkerUser
	}
	return info
}

func (p Paths) passwdFile() string { return filepath.Join(p.Conf, etcDir, "passwd") }

func (p Paths) groupFile() string { return filepath.Join(p.Conf, etcDir, "group") }

func (m *Manager) writeAccounts() error {
	w := m.worker()
	if err := os.MkdirAll(filepath.Join(m.paths.Conf, etcDir), 0o755); err != nil {
		return err
	}
	passwd := fmt.Sprintf("root:x:0:0:root:/root:/bin/sh\nedge:x:%d:%d:edge:/nonexistent:/usr/sbin/nologin\nnobody:x:65534:65534:nobody:/:/sbin/nologin\n", w.uid, w.gid)
	group := fmt.Sprintf("root:x:0:root\nedge:x:%d:edge\nnogroup:x:65534:\nnobody:x:65534:\n", w.gid)
	if err := writeIfChanged(m.paths.passwdFile(), passwd); err != nil {
		return err
	}
	return writeIfChanged(m.paths.groupFile(), group)
}

func writeIfChanged(path, data string) error {
	_, err := fsutil.WriteIfChanged(path, []byte(data), 0o644)
	return err
}

func (m *Manager) migrateOwner(ctx context.Context) {
	w := m.worker()
	if w.uid == imageUID && w.gid == imageGID {
		return
	}
	for _, dir := range []string{m.paths.Logs, m.paths.Cache, filepath.Join(m.paths.Conf, versionsDir)} {
		root, err := os.OpenRoot(dir)
		if err != nil {
			continue
		}
		_ = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return fs.SkipDir
			}
			chownOld(root, path, d, w)
			return nil
		})
		_ = root.Close()
	}
}

func chownOld(root *os.Root, path string, d fs.DirEntry, w worker) {
	info, err := d.Info()
	if err != nil {
		return
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	uid, gid := -1, -1
	if st.Uid == imageUID {
		uid = w.uid
	}
	if st.Gid == imageGID {
		gid = w.gid
	}
	if uid >= 0 || gid >= 0 {
		_ = root.Lchown(path, uid, gid)
	}
}
