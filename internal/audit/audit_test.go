package audit

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestHashChain(t *testing.T) {
	ctx := t.Context()
	st := storetest.Open(t)
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO audit_log (id, created_at, source, actor, ip, operation, target, status, details) VALUES ('00000000-0000-7000-8000-000000000000', '2026-01-01T00:00:00Z', 'ui', 'old', '', 'legacy', '', 200, '{}')`); err != nil {
		t.Fatal(err)
	}
	r := NewRecorder(st)
	for i := range 5 {
		r.Record(ctx, Entry{Source: "ui", Actor: "admin", Operation: "op", Status: 200 + i, Details: map[string]any{"i": i}})
	}
	v, err := Verify(ctx, st)
	if err != nil || !v.OK || v.Checked != 5 || v.Legacy != 1 {
		t.Fatalf("verify %+v %v", v, err)
	}
	var mid, last string
	if err := st.DB.QueryRowContext(ctx, `SELECT id FROM audit_log WHERE status = 202`).Scan(&mid); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE audit_log SET actor = 'mallory' WHERE id = ?`, mid); err != nil {
		t.Fatal(err)
	}
	if v, _ := Verify(ctx, st); v.OK || v.BrokenAt != mid || v.Reason != "hash" {
		t.Fatalf("tampered %+v", v)
	}
	if _, err := st.DB.ExecContext(ctx, `DELETE FROM audit_log WHERE id = ?`, mid); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRowContext(ctx, `SELECT id FROM audit_log WHERE status = 203`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if v, _ := Verify(ctx, st); v.OK || v.BrokenAt != last || v.Reason != "link" {
		t.Fatalf("deleted %+v", v)
	}
}
