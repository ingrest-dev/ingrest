package vulns

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	kevEvery    = time.Hour
	kevMetaFile = "kev.meta.json"
)

func (s *Service) reportPath(targetID string) string {
	return s.dir("reports", targetID+".json.gz")
}

func storeReport(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".report-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	zw := gzip.NewWriter(tmp)
	_, err = io.Copy(zw, in)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func loadReport(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(zr, maxReport+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxReport {
		err = errors.New("stored report is too large")
	}
	return err
}

func (s *Service) storedReport(targetID string) (*report, error) {
	f, err := os.Open(s.reportPath(targetID))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	var r report
	if err := json.NewDecoder(io.LimitReader(zr, maxReport)).Decode(&r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Service) pruneReports(keep map[string]bool) error {
	entries, err := os.ReadDir(s.dir("reports"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json.gz")
		if ok && keep[id] {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir("reports"), e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Service) getJSON(req *http.Request, limit int64, out any) error {
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s%s: HTTP %d", req.URL.Host, req.URL.Path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(out)
}

type kevMeta struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	CheckedAt    time.Time `json:"checked_at"`
	Error        string    `json:"error,omitempty"`
}

func (s *Service) kevMeta() (kevMeta, error) {
	var meta kevMeta
	raw, err := os.ReadFile(filepath.Join(s.intel.dir, kevMetaFile))
	if err != nil {
		return meta, err
	}
	return meta, json.Unmarshal(raw, &meta)
}

func (s *Service) saveKEVMeta(meta kevMeta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(filepath.Join(s.intel.dir, kevMetaFile), raw, 0o600)
}

func (s *Service) refreshKEV(ctx context.Context, every time.Duration, logf func(string, ...any)) error {
	if err := os.MkdirAll(s.intel.dir, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(s.intel.dir, kevFile)
	meta, _ := s.kevMeta()
	_, statErr := os.Stat(dst)
	if statErr == nil && s.d.Now().Sub(meta.CheckedAt) < max(every, kevEvery)-time.Minute {
		return nil
	}
	err := s.fetchKEV(ctx, dst, statErr == nil, &meta, logf)
	meta.CheckedAt, meta.Error = s.d.Now(), ""
	if err != nil {
		meta.Error = textx.Clip(err.Error(), 300)
	}
	if serr := s.saveKEVMeta(meta); err == nil {
		err = serr
	}
	return err
}

func (s *Service) fetchKEV(ctx context.Context, dst string, have bool, meta *kevMeta, logf func(string, ...any)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.d.KEVURL, nil)
	if err != nil {
		return err
	}
	if have {
		if meta.ETag != "" {
			req.Header.Set("If-None-Match", meta.ETag)
		}
		if meta.LastModified != "" {
			req.Header.Set("If-Modified-Since", meta.LastModified)
		}
	}
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && have:
	case resp.StatusCode == http.StatusOK:
		logf("Downloading the CISA KEV catalog")
		if err := s.saveBody(resp.Body, dst); err != nil {
			return err
		}
		meta.ETag, meta.LastModified = resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	default:
		return fmt.Errorf("%s: HTTP %d", s.d.KEVURL, resp.StatusCode)
	}
	return nil
}

func (s *Service) saveBody(body io.Reader, dst string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(body, maxIntel+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n > maxIntel {
		return errors.New("response is too large")
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
