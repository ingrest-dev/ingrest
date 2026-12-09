package postgres

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestMissingKeepsTheAPIStatus(t *testing.T) {
	for _, c := range []struct {
		err     error
		missing bool
		status  int
	}{
		{fielderr.New(ErrMissing, "database", "database x does not exist"), true, http.StatusUnprocessableEntity},
		{sqlErr(&pgconn.PgError{Code: "42704", Message: `role "x" does not exist`}), true, http.StatusBadRequest},
		{sqlErr(&pgconn.PgError{Code: "3D000", Message: `database "x" does not exist`}), true, http.StatusBadRequest},
		{sqlErr(&pgconn.PgError{Code: "2BP01", Message: "role x cannot be dropped"}), false, http.StatusBadRequest},
		{&pgconn.PgError{Code: "22021", Message: `invalid byte sequence for encoding "UTF8": 0x00`}, false, http.StatusBadRequest},
		{fmt.Errorf("dump: %w", &pgconn.PgError{Code: "22021"}), false, http.StatusBadRequest},
	} {
		if errors.Is(c.err, ErrMissing) != c.missing {
			t.Errorf("%v: missing %v", c.err, !c.missing)
		}
		var ae *api.Error
		if !errors.As(apiErr(c.err), &ae) || ae.Status != c.status {
			t.Errorf("%v: api %v", c.err, apiErr(c.err))
		}
	}
}

func TestNULDatabaseNameIsMissing(t *testing.T) {
	for _, name := range []string{"\x00", "app\x00", "\x00app"} {
		_, err := (&Service{}).databaseExists(t.Context(), db.PgInstance{}, name)
		var ae *api.Error
		if !errors.Is(err, ErrMissing) || !errors.As(apiErr(err), &ae) || ae.Status != http.StatusUnprocessableEntity {
			t.Errorf("%q: %v", name, err)
		}
	}
}
