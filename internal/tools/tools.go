package tools

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

const maxArchive = 512 << 20

var ErrBadBinary = errors.New("the binary failed its check")

type Format string

const (
	TarGz  Format = "tar.gz"
	Bzip2  Format = "bz2"
	Binary Format = "bin"
	Zip    Format = "zip"
)

type Spec struct {
	Name    string
	Version string
	URL     func(arch string) string
	Format  Format
	Member  string
	Members map[string]string
	Sums    map[string]string
	Size    int64

	Checksums func(arch string) string
}

type Tools struct {
	checked map[string]bool
	Dir     string
	Arch    string
	Client  *http.Client
	URL     func(name, def string) string

	mu    sync.Mutex
	slots map[string]chan struct{}
}

func New(dir string) *Tools {
	return &Tools{Dir: dir, Arch: runtime.GOARCH, Client: &http.Client{Timeout: 15 * time.Minute}}
}

func (t *Tools) Sweep(age time.Duration) {
	files, _ := filepath.Glob(filepath.Join(t.Dir, ".*"))
	for _, f := range files {
		if fi, err := os.Lstat(f); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > age {
			_ = os.Remove(f)
		}
	}
}

func (t *Tools) Drop(name string) {
	files, _ := filepath.Glob(filepath.Join(t.Dir, name+"-*"))
	for _, f := range files {
		_ = os.Remove(f)
	}
}

func (t *Tools) Path(spec Spec) string {
	return filepath.Join(t.Dir, spec.Name+"-"+spec.Version)
}

func (t *Tools) slot(ctx context.Context, dst string) (func(), error) {
	t.mu.Lock()
	if t.slots == nil {
		t.slots = map[string]chan struct{}{}
	}
	s, ok := t.slots[dst]
	if !ok {
		s = make(chan struct{}, 1)
		t.slots[dst] = s
	}
	t.mu.Unlock()
	select {
	case s <- struct{}{}:
		return func() { <-s }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *Tools) known(dst string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.checked[dst]
}

func (t *Tools) remember(dst string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.checked == nil {
		t.checked = map[string]bool{}
	}
	t.checked[dst] = true
}

func (t *Tools) intact(dst string) bool {
	if t.known(dst) {
		return true
	}
	got, err := fileSum(dst)
	if err != nil {
		return false
	}
	stamp := dst + ".sum"
	want, err := os.ReadFile(stamp)
	if err == nil && string(want) != got {
		_ = os.Remove(stamp)
		return false
	}
	if err != nil {
		if err := os.WriteFile(stamp, []byte(got), 0o600); err != nil {
			return false
		}
	}
	t.remember(dst)
	return true
}

func (t *Tools) Ensure(ctx context.Context, spec Spec, logf func(string, ...any)) (string, error) {
	return t.ensure(ctx, spec, logf, true)
}

func (t *Tools) ensure(ctx context.Context, spec Spec, logf func(string, ...any), prune bool) (string, error) {
	dst := t.Path(spec)
	release, err := t.slot(ctx, dst)
	if err != nil {
		return "", err
	}
	defer release()
	if fi, err := os.Stat(dst); err == nil && fi.Mode().IsRegular() {
		if t.intact(dst) {
			return dst, nil
		}
		logf("%s v%s is damaged, downloading it again", spec.Name, spec.Version)
		if err := os.Remove(dst); err != nil {
			return "", err
		}
	}
	if len(spec.Sums) == 0 {
		return "", fmt.Errorf("%s v%s has no pinned checksums: rebuild the panel after make tool-sums", spec.Name, spec.Version)
	}
	sum, ok := spec.Sums[t.Arch]
	if !ok {
		return "", fmt.Errorf("%s: unsupported architecture %s", spec.Name, t.Arch)
	}
	url := spec.URL(t.Arch)
	if t.URL != nil {
		url = t.URL(spec.Name, url)
	}
	if err := hostres.CheckFree(t.Dir, spec.Name, spec.Size); err != nil {
		return "", err
	}
	logf("Downloading %s v%s", spec.Name, spec.Version)
	if err := os.MkdirAll(t.Dir, 0o755); err != nil {
		return "", err
	}
	ctx, guard, stop := httpx.WatchDownload(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := t.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", spec.Name, httpx.StallError(ctx, err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", spec.Name, resp.Status)
	}
	archive, err := os.CreateTemp(t.Dir, "."+spec.Name+"-*.download")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(archive.Name()) }()
	defer func() { _ = archive.Close() }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(archive, h), guard.Reader(io.LimitReader(resp.Body, maxArchive+1)))
	if err != nil {
		return "", fmt.Errorf("download %s: %w", spec.Name, httpx.StallError(ctx, err))
	}
	if n > maxArchive {
		return "", fmt.Errorf("download %s: archive too large", spec.Name)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return "", fmt.Errorf("download %s: checksum mismatch: got %s, want %s", spec.Name, got, sum)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	switch spec.Format {
	case Bzip2:
		err = writeExecutable(bzip2.NewReader(archive), dst)
	case Binary:
		err = writeExecutable(archive, dst)
	case Zip:
		err = extractZipMember(archive, n, spec.member(t.Arch), dst)
	default:
		err = extractMember(archive, spec.member(t.Arch), dst)
	}
	if err != nil {
		return "", fmt.Errorf("unpack %s: %w", spec.Name, err)
	}
	logf("%s v%s verified (sha256 %s)", spec.Name, spec.Version, sum[:12])
	if prune {
		t.prune(spec.Name, dst)
	}
	return dst, nil
}

func pruneExcept(dir, name string, keep ...string) {
	files, _ := filepath.Glob(filepath.Join(dir, name+"-*"))
	for _, f := range files {
		if !slices.Contains(keep, strings.TrimSuffix(f, ".sum")) && !strings.HasPrefix(filepath.Base(f), ".") {
			_ = os.Remove(f)
		}
	}
}

func (t *Tools) prune(name, keep string) {
	Prune(t.Dir, name, keep)
}

func Prune(dir, name, keep string) {
	files, _ := filepath.Glob(filepath.Join(dir, name+"-*"))
	prev, prevAt := "", time.Time{}
	for _, f := range files {
		if f == keep || strings.HasSuffix(f, ".sum") || strings.HasPrefix(filepath.Base(f), ".") {
			continue
		}
		if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() && fi.ModTime().After(prevAt) {
			prev, prevAt = f, fi.ModTime()
		}
	}
	for _, f := range files {
		base := strings.TrimSuffix(f, ".sum")
		if base != keep && base != prev && !strings.HasPrefix(filepath.Base(f), ".") {
			_ = os.Remove(f)
		}
	}
}

func (t *Tools) Verify(ctx context.Context, spec, current Spec, args []string, logf func(string, ...any)) error {
	bin, err := t.ensure(ctx, spec, logf, false)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ctx.Err() == nil && (ok && ee.Exited() || errors.Is(err, syscall.ENOEXEC)) {
			err = fmt.Errorf("%w: %w", ErrBadBinary, err)
		}
		if bin != t.Path(current) {
			_ = os.Remove(bin + ".sum")
			_ = os.Remove(bin)
		}
		return fmt.Errorf("%s %s: %w: %s", spec.Name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	pruneExcept(t.Dir, spec.Name, bin, t.Path(current))
	logf("%s", strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]))
	return nil
}

func (s Spec) member(arch string) string {
	if m, ok := s.Members[arch]; ok {
		return m
	}
	return s.Member
}

func extractZipMember(r io.ReaderAt, size int64, member, dst string) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		if f.Name != member {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", member)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeExecutable(rc, dst)
		if cerr := rc.Close(); err == nil {
			err = cerr
		}
		return err
	}
	return fmt.Errorf("%s not found in the archive", member)
}

func extractMember(r io.Reader, member, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s not found in the archive", member)
		}
		if err != nil {
			return err
		}
		if hdr.Name != member && hdr.Name != "./"+member {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s is not a regular file", member)
		}
		return writeExecutable(tr, dst)
	}
}

func writeExecutable(r io.Reader, dst string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tool-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	n, err := io.Copy(tmp, io.LimitReader(r, maxArchive+1))
	if err == nil && n > maxArchive {
		err = errors.New("binary too large")
	}
	if err == nil {
		err = tmp.Chmod(0o700)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func (t *Tools) Changed() ([]string, error) {
	entries, err := os.ReadDir(t.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".sum")
		if !ok || e.IsDir() {
			continue
		}
		dst := filepath.Join(t.Dir, name)
		want, err := os.ReadFile(dst + ".sum")
		if err != nil {
			continue
		}
		got, err := fileSum(dst)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if got != strings.TrimSpace(string(want)) {
			out = append(out, name)
			t.mu.Lock()
			delete(t.checked, dst)
			t.mu.Unlock()
		}
	}
	return out, nil
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
