package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEverySpecIsPinned(t *testing.T) {
	for _, s := range specs {
		for _, arch := range arches {
			if len(s.Sums[arch]) != 64 {
				t.Errorf("%s %s has no sha256 for %s: run make tool-sums", s.Name, s.Version, arch)
			}
		}
		if s.Checksums == nil {
			t.Errorf("%s has no checksum source", s.Name)
		}
	}
}

func TestCollectNeedsEveryAsset(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("b", 64) + "  other-file\n"))
	}))
	defer srv.Close()
	saved := specs
	t.Cleanup(func() { specs = saved })
	s := saved[0]
	s.Checksums = func(string) string { return srv.URL }
	specs = append(specs[:0:0], s)
	if _, err := collect(context.Background(), srv.Client()); err == nil || !strings.Contains(err.Error(), "is not listed") {
		t.Fatalf("missing asset: %v", err)
	}
}
