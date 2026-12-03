package api

import (
	"net/http"
	"testing"
	"time"
)

func TestProxyTimeoutLookup(t *testing.T) {
	r := &Registry{ops: []*Op{
		{Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/execute", ProxyTimeout: time.Minute},
		{Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/query"},
	}}
	for _, tc := range []struct {
		method, path string
		want         time.Duration
	}{
		{http.MethodPost, "/api/v1/postgres/a/databases/b/execute", time.Minute},
		{http.MethodGet, "/api/v1/postgres/a/databases/b/execute", 0},
		{http.MethodPost, "/api/v1/postgres/a/databases/b/query", 0},
		{http.MethodPost, "/api/v1/postgres/a/databases/execute", 0},
		{http.MethodPost, "/api/v1/postgres/a/databases/b/execute/x", 0},
	} {
		if got := r.ProxyTimeout(tc.method, tc.path); got != tc.want {
			t.Fatalf("%s %s: %v", tc.method, tc.path, got)
		}
	}
}
