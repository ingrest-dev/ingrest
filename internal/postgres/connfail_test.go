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
	for _, c := range []struct {
		err    error
		down   bool
		status int
	}{
		{fmt.Errorf("connect: %w", &pgconn.PgError{Code: "3D000", Message: `database "x" does not exist`}), true, http.StatusUnprocessableEntity},
		{fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}), true, http.StatusBadGateway},
		{refused, false, http.StatusBadGateway},
		{refused, true, http.StatusConflict},
	} {
		var ae *api.Error
		if !errors.As(apiErr(connFailure(c.err, "x", func() bool { return c.down })), &ae) || ae.Status != c.status {
			t.Errorf("%v down=%v: %v, want %d", c.err, c.down, ae, c.status)
		}
	}
}
