package panel

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestFieldErrorLocations(t *testing.T) {
	for _, c := range []struct {
		err error
		loc string
	}{
		{invalid("public.port", "no free port"), "body.public.port"},
		{fmt.Errorf("site: %w", fielderr.New(sites.ErrInvalid, "spec.domains[0]", "bad domain")), "body.domain"},
		{&fielderr.Error{Field: "port", Msg: "in use"}, "body.port"},
		{publicSiteErr(fmt.Errorf("site: %w", fielderr.New(sites.ErrInvalid, "spec.domains[0]", "taken"))), "body.public.domain"},
		{&fielderr.Error{Field: "listen", Msg: ErrPendingPort.Error(), Err: ErrPendingPort}, "body.listen"},
	} {
		var ae *api.Error
		if !errors.As(apiErr(c.err), &ae) || ae.Status != 422 || len(ae.Errors) != 1 || ae.Errors[0].Location != c.loc {
			t.Errorf("%v: got %#v, want 422 at %s", c.err, ae, c.loc)
		}
	}
}
