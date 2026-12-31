package postgres

import (
	"context"
	"errors"
	"testing"
)

func TestRestoreFactsLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	if _, err := l.conn.Exec(ctx, "CREATE ROLE zz_cloud LOGIN"); err != nil {
		t.Fatal(err)
	}
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := l.svc.connect(ctx, r, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(admin)
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+l.db+" OWNER TO zz_cloud"); err != nil {
		t.Fatal(err)
	}
	f, err := l.svc.RestoreFacts(ctx, l.id, l.db, l.db+"_copy")
	if err != nil || !f.Exists || f.Owner != "zz_cloud" || f.CopyExists || !f.Role || f.User != "postgres" {
		t.Fatalf("facts of a database %+v %v", f, err)
	}
	f, err = l.svc.RestoreFacts(ctx, l.id, "zz_cloud", l.db)
	if err != nil || f.Exists || f.Owner != "" || !f.CopyExists || !f.Role {
		t.Fatalf("facts of a dropped database with its role %+v %v", f, err)
	}
	if _, err := l.svc.RestoreFacts(context.WithoutCancel(ctx), "nope", l.db, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown instance: %v", err)
	}
}
