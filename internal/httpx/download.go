package httpx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
)

var ErrNotFound = errors.New("not found")

func Download(ctx context.Context, client *http.Client, url, dir, pattern string, limit int64) (*os.File, string, error) {
	ctx, guard, stop := WatchDownload(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, "", StallError(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		return nil, "", fmt.Errorf("download %s: %w", url, ErrNotFound)
	}
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("download %s: %s", url, res.Status)
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, "", err
	}
	fail := func(err error) (*os.File, string, error) {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), guard.Reader(io.LimitReader(res.Body, limit+1)))
	if err != nil {
		return fail(StallError(ctx, err))
	}
	if n > limit {
		return fail(errors.New("download is too large"))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	return f, hex.EncodeToString(h.Sum(nil)), nil
}
