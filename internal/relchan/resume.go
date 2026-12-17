package relchan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const downloadAttempts = 3

var RetryDelay = 5 * time.Second

func DownloadFile(ctx context.Context, client *http.Client, rawURL string, limit int64, f *os.File, logf func(string, ...any)) (int64, error) {
	var n int64
	for attempt := 1; ; attempt++ {
		got, retry, err := getFrom(ctx, client, rawURL, limit, f, n)
		n = got
		if err == nil {
			return n, nil
		}
		if !retry || attempt == downloadAttempts || ctx.Err() != nil {
			return n, err
		}
		logf("download stopped after %d bytes (%v), attempt %d of %d resumes in %s", n, err, attempt+1, downloadAttempts, RetryDelay)
		select {
		case <-ctx.Done():
			return n, ctx.Err()
		case <-time.After(RetryDelay):
		}
	}
}

func cutShort(err error) bool {
	var ne net.Error
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, httpx.ErrStalled) || errors.As(err, &ne)
}

func rangeStart(contentRange string) int64 {
	start, _, _ := strings.Cut(strings.TrimPrefix(contentRange, "bytes "), "-")
	v, err := strconv.ParseInt(start, 10, 64)
	if err != nil {
		return -1
	}
	return v
}

func getFrom(ctx context.Context, client *http.Client, rawURL string, limit int64, f *os.File, have int64) (int64, bool, error) {
	ctx, guard, stop := httpx.WatchDownload(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return have, false, err
	}
	req.Header.Set("User-Agent", "ingrest/"+version.Version)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := client.Do(req)
	if err != nil {
		err = httpx.StallError(ctx, err)
		return have, cutShort(err), err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && have > 0 && rangeStart(resp.Header.Get("Content-Range")) == have:
	case resp.StatusCode == http.StatusOK:
		if err := f.Truncate(0); err != nil {
			return 0, false, err
		}
		have = 0
	case resp.StatusCode == http.StatusPartialContent:
		if err := f.Truncate(0); err != nil {
			return 0, false, err
		}
		return 0, true, fmt.Errorf("GET %s: the server answered another range than bytes=%d-", rawURL, have)
	case resp.StatusCode >= http.StatusInternalServerError:
		return have, true, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	default:
		return have, false, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	if _, err := f.Seek(have, io.SeekStart); err != nil {
		return have, false, err
	}
	n, err := io.Copy(f, guard.Reader(io.LimitReader(resp.Body, limit-have+1)))
	have += n
	if err != nil {
		err = httpx.StallError(ctx, err)
		return have, cutShort(err), err
	}
	if have > limit {
		return have, false, fmt.Errorf("GET %s: response is larger than %d bytes", rawURL, limit)
	}
	return have, false, nil
}
