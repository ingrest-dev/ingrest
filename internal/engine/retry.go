package engine

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
)

var pullBackoff = []time.Duration{3 * time.Second, 10 * time.Second}

var transientMarks = []string{
	"i/o timeout", "client.timeout exceeded", "timeout awaiting", "tls handshake timeout", "deadline exceeded",
	"connection timed out", "operation timed out", "connection reset", "connection refused", "unexpected eof",
	"no route to host", "network is unreachable", "temporary failure in name resolution",
	"status: 500", "status: 502", "status: 503", "status: 504",
	"internal server error", "bad gateway", "service unavailable", "gateway timeout", "gateway time-out",
}

func RetryPull(ctx context.Context, logf func(string, ...any), pull func() error) error {
	for i := 0; ; i++ {
		err := pull()
		if err == nil || i >= len(pullBackoff) || ctx.Err() != nil || !TransientPull(err) {
			return err
		}
		logf("Pull failed: %v; trying again in %s", err, pullBackoff[i])
		t := time.NewTimer(pullBackoff[i])
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
	}
}

func TransientPull(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if ne, ok := errors.AsType[net.Error](err); ok && ne.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, m := range transientMarks {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}
