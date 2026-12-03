package engine

import (
	"strings"
	"testing"
)

func TestDrainJSON(t *testing.T) {
	for _, c := range []struct {
		in, err string
	}{
		{`{"status":"Pulling"}` + "\n" + `{"status":"Done"}`, ""},
		{"", ""},
		{`{"status":"a"}{"errorDetail":{"message":"denied"},"error":"short"}`, "denied"},
		{`{"error":"manifest unknown"}`, "manifest unknown"},
		{`{"status":`, "unexpected EOF"},
	} {
		err := DrainJSON(strings.NewReader(c.in))
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: %v, want %q", c.in, err, c.err)
		}
	}
}
