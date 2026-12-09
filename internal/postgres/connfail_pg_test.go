package postgres

import (
	"errors"
	"net/http"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/api"
)

func TestLiveMissingDatabase(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	s := l.svc
	status := func(err error) (int, string) {
		var ae *api.Error
		if !errors.As(apiErr(err), &ae) {
			t.Fatalf("%v: no API error", err)
		}
		loc := ""
		if len(ae.Errors) == 1 {
			loc = ae.Errors[0].Location
		}
		return ae.Status, loc
	}

	if _, err := s.Extensions(ctx, l.id, "zz_absent"); !errors.Is(err, ErrMissing) {
		t.Fatalf("extensions of a missing database: %v", err)
	} else if code, _ := status(err); code != http.StatusNotFound {
		t.Fatalf("extensions of a missing database: %d", code)
	}
	if _, err := s.PrepareDrop(ctx, l.id, "zz_absent", false, "t"); !errors.Is(err, ErrMissing) {
		t.Fatalf("drop of a missing database: %v", err)
	} else if code, _ := status(err); code != http.StatusNotFound {
		t.Fatalf("drop of a missing database: %d", code)
	}

	pw := "postgres"
	r, err := s.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	in := PgConnectInput{Name: "live", Host: r.Host, Port: int(r.Port), User: r.Username, Password: &pw, SSLMode: "disable", DBName: "zz_absent"}
	if _, err := s.Update(ctx, l.id, in); err == nil {
		t.Fatal("update to a missing maintenance database passed")
	} else if code, loc := status(err); code != http.StatusUnprocessableEntity || loc != "body.dbname" {
		t.Fatalf("update to a missing maintenance database: %d %s", code, loc)
	}

	in.DBName = l.db + "_m"
	l.exec(t, "CREATE DATABASE "+in.DBName)
	if _, err := s.Update(ctx, l.id, in); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.DBName = ""
		_, _ = s.Update(t.Context(), l.id, in)
	})
	l.exec(t, "CREATE ROLE zz_cloud")
	l.exec(t, "DROP DATABASE "+in.DBName)

	for name, err := range map[string]error{
		"drop":      func() error { _, err := s.PrepareDrop(ctx, l.id, l.db, false, "t"); return err }(),
		"drop role": s.DropRole(ctx, l.id, "zz_cloud"),
	} {
		var ce *ConnError
		if errors.Is(err, ErrMissing) || !errors.As(err, &ce) {
			t.Fatalf("%s with the maintenance database gone: %v, want a connection error", name, err)
		}
		if code, _ := status(err); code != http.StatusBadGateway {
			t.Fatalf("%s with the maintenance database gone: %d", name, code)
		}
	}
}
