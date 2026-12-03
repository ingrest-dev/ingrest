package backups

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pkg/sftp"
)

type pipeConn struct {
	io.Reader
	io.WriteCloser
}

type flakyRename struct {
	sftp.FileCmder
	fail atomic.Bool
}

func (f *flakyRename) PosixRename(r *sftp.Request) error {
	if f.fail.Load() {
		return errors.New("connection reset")
	}
	return f.FileCmder.(sftp.PosixRenameFileCmder).PosixRename(r)
}

func memSFTP(t *testing.T, extensions ...string) (*sftpStore, *flakyRename) {
	t.Helper()
	if err := sftp.SetSFTPExtensions(extensions...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sftp.SetSFTPExtensions("hardlink@openssh.com", "posix-rename@openssh.com", "statvfs@openssh.com")
	})
	h := sftp.InMemHandler()
	cmd := &flakyRename{FileCmder: h.FileCmd}
	h.FileCmd = cmd
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	srv := sftp.NewRequestServer(pipeConn{sr, sw}, h)
	go func() { _ = srv.Serve() }()
	c, err := sftp.NewClientPipe(cr, cw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sw.Close(); _ = c.Close(); _ = sr.Close() })
	return &sftpStore{c: c, root: "/repo"}, cmd
}

func readObj(t *testing.T, s *sftpStore, name string) string {
	t.Helper()
	r, err := s.Open(t.Context(), name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSFTPPutKeepsTheObjectWhenRenameFails(t *testing.T) {
	for _, c := range []struct {
		name string
		ext  []string
	}{
		{"posix-rename", []string{"posix-rename@openssh.com"}},
		{"plain rename", []string{"statvfs@openssh.com"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, cmd := memSFTP(t, c.ext...)
			ctx := t.Context()
			if err := s.Put(ctx, "data/a", strings.NewReader("v1")); err != nil {
				t.Fatal(err)
			}
			if err := s.Put(ctx, "data/a", strings.NewReader("v2")); err != nil {
				t.Fatalf("overwrite: %v", err)
			}
			if got := readObj(t, s, "data/a"); got != "v2" {
				t.Fatalf("after overwrite %q", got)
			}
			cmd.fail.Store(true)
			err := s.Put(ctx, "data/a", strings.NewReader("v3"))
			cmd.fail.Store(false)
			if c.name == "posix-rename" && err == nil {
				t.Fatal("a failed rename must fail the put")
			}
			if got := readObj(t, s, "data/a"); got != "v2" && got != "v3" {
				t.Fatalf("a failed rename lost the object: %q", got)
			}
			if _, err := s.c.Lstat("/repo/data/a.part"); err == nil {
				t.Fatal("the temp file stayed behind")
			}
			if err := s.Put(ctx, "data/a", strings.NewReader("v4")); err != nil || readObj(t, s, "data/a") != "v4" {
				t.Fatalf("put after the failure: %v", err)
			}
		})
	}
}
