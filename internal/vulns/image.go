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
	"strconv"
	"time"

	"github.com/shirou/gopsutil/v4/disk"
)

const (
	minFree    = 512 << 20
	keepFree   = 256 << 20
	spaceCheck = 64 << 20
)

var errNoSpace = errors.New("not enough free disk space for the export")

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
}

func (w *spaceWriter) Write(p []byte) (int, error) {
	if w.n-w.last >= spaceCheck {
		w.last = w.n
		if err := checkFree(w.dir, keepFree); err != nil {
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
	f, err := os.CreateTemp(blobs, ".layer-*")
	if err != nil {
		return err
	}
	sw := &spaceWriter{w: f, h: sha256.New(), dir: dir}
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

func (t *trivy) scratch(prefix string, size int64) (string, error) {
	if err := checkFree(t.work, minFree+uint64(max(size, 0))); err != nil {
		return "", err
	}
	return os.MkdirTemp(t.work, prefix+strconv.FormatInt(time.Now().UnixNano(), 36)+"-")
}

func (s *Service) scanExport(ctx context.Context, t *trivy, id, keep string) (*report, error) {
	if s.d.ExportFS == nil {
		return nil, errors.New("container export is not available")
	}
	dir, err := t.scratch("export-", 0)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := ociLayout(dir, func(w io.Writer) error { return s.d.ExportFS(ctx, id, w) }); err != nil {
		return nil, fmt.Errorf("export: %w", err)
	}
	return t.scan(ctx, "image", dir, keep)
}

func (s *Service) scanImage(ctx context.Context, t *trivy, runtime, image string, size int64, keep string) (*report, error) {
	if s.d.SaveImage == nil {
		return nil, errors.New("image export is not available")
	}
	dir, err := t.scratch("image-", size)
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
