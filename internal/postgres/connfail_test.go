package postgres

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/api"
)

func TestConnFailure(t *testing.T) {
	refused := errors.New("dial tcp 127.0.0.1:5432: connection refused")
	gone := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "3D000", Message: `database "x" does not exist`})
	auth := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01", Message: "password authentication failed"})
	for _, c := range []struct {
		name     string
		err      error
		down     bool
		wrap     func(error) error
		status   int
		location string
		missing  bool
	}{
		{name: "default db gone", err: gone, down: true, status: http.StatusBadGateway},
		{name: "default db gone via with", err: gone, wrap: func(e error) error { return missingDB(e, "") }, status: http.StatusBadGateway},
		{name: "named db gone", err: gone, wrap: func(e error) error { return missingDB(e, "x") }, status: http.StatusNotFound, missing: true},
		{name: "maintenance db gone", err: gone, wrap: func(e error) error { return maintenanceDB(e, "x") }, status: http.StatusUnprocessableEntity, location: "body.dbname"},
		{name: "auth", err: auth, down: true, status: http.StatusBadGateway},
		{name: "auth via with", err: auth, wrap: func(e error) error { return missingDB(e, "x") }, status: http.StatusBadGateway},
		{name: "refused", err: refused, status: http.StatusBadGateway},
		{name: "refused stopped", err: refused, down: true, status: http.StatusConflict},
		{name: "refused stopped via with", err: refused, down: true, wrap: func(e error) error { return missingDB(e, "x") }, status: http.StatusConflict},
	} {
		probes := 0
		err := connFailure(c.err, func() bool { probes++; return c.down })
		if c.wrap != nil {
			err = c.wrap(err)
		}
		if probes != 0 {
			t.Errorf("%s: probed before the API asked", c.name)
		}
		if pe, pg := errors.AsType[*pgconn.PgError](c.err); pg && !errors.Is(err, pe) || !pg && !errors.Is(err, c.err) {
			t.Errorf("%s: %v lost the cause", c.name, err)
		}
		if errors.Is(err, ErrMissing) != c.missing {
			t.Errorf("%s: missing = %v, want %v", c.name, !c.missing, c.missing)
		}
		if errors.Is(err, ErrStopped) {
			t.Errorf("%s: job error reads as stopped", c.name)
		}
		var ae *api.Error
		if !errors.As(apiErr(err), &ae) || ae.Status != c.status {
			t.Errorf("%s: %v, want %d", c.name, ae, c.status)
			continue
		}
		if c.location != "" && (len(ae.Errors) != 1 || ae.Errors[0].Location != c.location) {
			t.Errorf("%s: errors %v, want location %s", c.name, ae.Errors, c.location)
		}
		if _, pg := errors.AsType[*pgconn.PgError](c.err); pg && probes != 0 {
			t.Errorf("%s: probed the container after the server answered", c.name)
		}
	}
}
