package maint

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestOverviewKeepsTheLastScan(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big"), make([]byte, 64<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	s := NewService(Deps{Store: storetest.Open(t), DataDir: dir, Now: func() time.Time { return at }})
	if _, ok, err := s.LastScan(t.Context()); ok || err != nil {
		t.Fatalf("a scan before any: %v %v", ok, err)
	}
	for step := range 2 {
		if err := s.Scan(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		scan, ok, err := s.LastScan(t.Context())
		if !ok || err != nil || !scan.At.Equal(at) {
			t.Fatalf("step %d: scan %+v %v %v", step, scan, ok, err)
		}
		var panel int64
		for _, p := range scan.Parts {
			if p.Key == PartPanel {
				panel = p.Size
			}
		}
		if panel < 64<<10 {
			t.Fatalf("step %d: panel part %d in %+v", step, panel, scan.Parts)
		}
		at = at.Add(24 * time.Hour)
		if err := os.WriteFile(filepath.Join(dir, "more"), make([]byte, 64<<10), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
