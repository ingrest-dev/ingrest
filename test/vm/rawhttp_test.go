//go:build vm

package vm

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func rawGet(ctx context.Context, ip, host, target string) (int, string, error) {
	return rawDo(ctx, ip, host, http.MethodGet, target, "")
}

func rawDo(ctx context.Context, ip, host, method, target, body string) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ip, "80"))
	if err != nil {
		return 0, "", err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: leakprobe\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", method, target, host, len(body), body); err != nil {
		return 0, "", err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, string(data), err
}

func (h *Host) waitBody(t *testing.T, host, target, want string) {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	for {
		status, body, err := rawGet(t.Context(), h.IP, host, target)
		if err == nil && status == 200 && strings.Contains(body, want) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%s%s: %d %v %.200s", host, target, status, err, body)
		}
		time.Sleep(time.Second)
	}
}
