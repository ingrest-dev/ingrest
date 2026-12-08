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
	for _, c := range []struct {
		err    error
		status int
	}{
		{fmt.Errorf("connect: %w", &pgconn.PgError{Code: "3D000", Message: `database "x" does not exist`}), http.StatusUnprocessableEntity},
		{fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}), http.StatusBadGateway},
		{errors.New("dial tcp 127.0.0.1:5432: connection refused"), http.StatusBadGateway},
	} {
		var ae *api.Error
		if !errors.As(apiErr(connFailure(c.err, "x")), &ae) || ae.Status != c.status {
			t.Errorf("%v: %v, want %d", c.err, ae, c.status)
		}
	}
}
