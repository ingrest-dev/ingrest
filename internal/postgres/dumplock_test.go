package postgres

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestDumpGivesUpOnALockedTable(t *testing.T) {
	s, r := dumpRig(t)
	var cmd []string
	s.tool = func(_ context.Context, _ db.PgInstance, spec toolSpec, out io.Writer) error {
		cmd = spec.cmd
		_, _ = io.WriteString(out, "pg_dump: error: query failed: ERROR:  canceling statement due to statement timeout\npg_dump: detail: Query was: LOCK TABLE public.t IN ACCESS SHARE MODE\n")
		return &ToolError{Tool: "pg_dump", Code: 1}
	}
	err := s.dump(t.Context(), nopLog{}, db.PgDump{InstanceID: r.ID, Database: "app", Format: "custom", File: "a.dump"}, false)
	if !slices.Contains(cmd, "--lock-wait-timeout=10min") {
		t.Fatalf("no limit on waiting for a lock: %v", cmd)
	}
	if err == nil || !strings.Contains(err.Error(), "a table stayed locked") {
		t.Fatalf("error %v", err)
	}
}

func TestDumpWithoutRightsIsNotCalledALock(t *testing.T) {
	s, r := dumpRig(t)
	s.tool = func(_ context.Context, _ db.PgInstance, _ toolSpec, out io.Writer) error {
		_, _ = io.WriteString(out, "pg_dump: error: query failed: ERROR:  permission denied for table t\npg_dump: detail: Query was: LOCK TABLE public.t IN ACCESS SHARE MODE\n")
		return &ToolError{Tool: "pg_dump", Code: 1}
	}
	if err := s.dump(t.Context(), nopLog{}, db.PgDump{InstanceID: r.ID, Database: "app", Format: "custom", File: "a.dump"}, false); err == nil || strings.Contains(err.Error(), "locked") {
		t.Fatalf("error %v", err)
	}
}
