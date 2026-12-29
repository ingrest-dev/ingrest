package vulns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
)

const (
	minFree    = 512 << 20
	keepFree   = 256 << 20
	spaceCheck = 64 << 20
	maxReserve = 5 << 30
)

var (
	maxExport  int64 = 20 << 30
	exportWait       = 30 * time.Minute

	errNoSpace  = errors.New("not enough free disk space for the export")
	errTooLarge = errors.New("the container files are too large to scan")
	errTooSlow  = errors.New("reading the container files took too long")
)

func reserveOf(total uint64) uint64 { return min(max(total/20, minFree), maxReserve) }

func diskReserve(dir string) (uint64, error) {
	u, err := disk.Usage(dir)
	if err != nil {
		return 0, err
	}
	return reserveOf(u.Total), nil
}

func checkFree(dir string, need uint64) error {
	u, err := disk.Usage(dir)
	if err != nil {
		return err
	}
	if u.Free < need {
		return fmt.Errorf("%w: %d MiB free in %s", errNoSpace, u.Free>>20, dir)
	}
	return nil
}

type spaceWriter struct {
	w       io.Writer
	h       hash.Hash
	dir     string
	n, last int64
	reserve uint64
	limit   int64
}

func (w *spaceWriter) Write(p []byte) (int, error) {
	if w.limit > 0 && w.n+int64(len(p)) > w.limit {
		return 0, fmt.Errorf("%w: more than %d MiB", errTooLarge, w.limit>>20)
	}
	if w.n-w.last >= spaceCheck {
		w.last = w.n
		if err := checkFree(w.dir, max(w.reserve, keepFree)); err != nil {
			return 0, err
		}
	}
	n, err := w.w.Write(p)
	w.n += int64(n)
	if w.h != nil {
		w.h.Write(p[:n])
	}
	return n, err
}

func writeBlob(dir string, raw []byte) (string, error) {
	sum := sha256.Sum256(raw)
	d := hex.EncodeToString(sum[:])
	return "sha256:" + d, os.WriteFile(filepath.Join(dir, "blobs", "sha256", d), raw, 0o600)
}

func ociLayout(dir string, fill func(w io.Writer) error) error {
	blobs := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		return err
	}
	reserve, err := diskReserve(dir)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(blobs, ".layer-*")
	if err != nil {
		return err
	}
	sw := &spaceWriter{w: f, h: sha256.New(), dir: dir, reserve: reserve, limit: maxExport}
	err = fill(sw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	layer := hex.EncodeToString(sw.h.Sum(nil))
	if err := os.Rename(f.Name(), filepath.Join(blobs, layer)); err != nil {
		return err
	}
	cfgRaw, _ := json.Marshal(map[string]any{
		"architecture": goruntime.GOARCH, "os": "linux",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + layer}},
		"config": map[string]any{},
	})
	cfg, err := writeBlob(dir, cfgRaw)
	if err != nil {
		return err
	}
	manRaw, _ := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": cfg, "size": len(cfgRaw)},
		"layers": []map[string]any{{"mediaType": "application/vnd.oci.image.layer.v1.tar", "digest": "sha256:" + layer, "size": sw.n}},
	})
	man, err := writeBlob(dir, manRaw)
	if err != nil {
		return err
	}
	index, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"manifests":     []map[string]any{{"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": man, "size": len(manRaw)}},
	})
	if err := os.WriteFile(filepath.Join(dir, "index.json"), index, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o600)
}

func (t *trivy) clean(before time.Time) error {
	entries, err := os.ReadDir(t.work)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !slices.ContainsFunc([]string{"export-", "image-", "report-"}, func(p string) bool { return strings.HasPrefix(e.Name(), p) }) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(before) {
			errs = append(errs, os.RemoveAll(filepath.Join(t.work, e.Name())))
		}
	}
	return errors.Join(errs...)
}

func (t *trivy) scratch(prefix string, need uint64) (string, error) {
	if err := checkFree(t.work, need); err != nil {
		return "", err
	}
	return os.MkdirTemp(t.work, prefix+strconv.FormatInt(time.Now().UnixNano(), 36)+"-")
}

func (s *Service) scanExport(ctx context.Context, t *trivy, id, keep string) (*report, error) {
	if s.d.ExportFS == nil {
		return nil, errors.New("container export is not available")
	}
	reserve, err := diskReserve(t.work)
	if err != nil {
		return nil, err
	}
	dir, err := t.scratch("export-", reserve)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ectx, cancel := context.WithTimeoutCause(ctx, exportWait, errTooSlow)
	defer cancel()
	if err := ociLayout(dir, func(w io.Writer) error { return s.d.ExportFS(ectx, id, w) }); err != nil {
		if ctx.Err() == nil && ectx.Err() != nil {
			err = context.Cause(ectx)
		}
		return nil, fmt.Errorf("export: %w", err)
	}
	return t.scan(ctx, "image", dir, keep)
}

func (s *Service) scanImage(ctx context.Context, t *trivy, runtime, image string, size int64, keep string) (*report, error) {
	if s.d.SaveImage == nil {
		return nil, errors.New("image export is not available")
	}
	dir, err := t.scratch("image-", minFree+uint64(max(size, 0)))
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	tar := filepath.Join(dir, "image.tar")
	f, err := os.OpenFile(tar, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	err = s.d.SaveImage(ctx, runtime, image, &spaceWriter{w: f, dir: dir})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	return t.scan(ctx, "image", tar, keep)
}
