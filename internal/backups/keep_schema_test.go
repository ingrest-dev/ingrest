package backups

import (
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

func TestKeepFieldsOptional(t *testing.T) {
	reg := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	s := reg.Schema(reflect.TypeFor[BackupKeep](), true, "")
	for _, body := range []map[string]any{{"daily": 7}, {"hourly": 24, "weekly": 4}, {}} {
		res := &huma.ValidateResult{}
		huma.Validate(reg, s, huma.NewPathBuffer(nil, 0), huma.ModeWriteToServer, body, res)
		if len(res.Errors) > 0 {
			t.Errorf("keep %v: %v", body, res.Errors)
		}
	}
	res := &huma.ValidateResult{}
	huma.Validate(reg, s, huma.NewPathBuffer(nil, 0), huma.ModeWriteToServer, map[string]any{"daily": -1}, res)
	if len(res.Errors) == 0 {
		t.Error("negative keep passed")
	}
}
