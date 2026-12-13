package sites

import (
	"encoding/json"
	"errors"
	"reflect"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

var specSchema = sync.OnceValues(func() (huma.Registry, *huma.Schema) {
	reg := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	s := reg.Schema(reflect.TypeFor[Spec](), true, "")
	if s.Ref != "" {
		s = reg.SchemaFromRef(s.Ref)
	}
	return reg, s
})

func specErrors(raw []byte) map[string]bool {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return map[string]bool{err.Error(): true}
	}
	reg, s := specSchema()
	res := &huma.ValidateResult{}
	huma.Validate(reg, s, huma.NewPathBuffer(nil, 0), huma.ModeWriteToServer, doc, res)
	out := map[string]bool{}
	for _, err := range res.Errors {
		var d *huma.ErrorDetail
		if errors.As(err, &d) {
			out[d.Location+": "+d.Message] = true
		} else {
			out[err.Error()] = true
		}
	}
	return out
}

func withinLimits(readers []nginxconf.Reader[Site]) []nginxconf.Reader[Site] {
	seen := map[string]map[string]bool{}
	check := func(sp Spec) map[string]bool {
		raw, err := json.Marshal(sp)
		if err != nil {
			return map[string]bool{err.Error(): true}
		}
		errs, ok := seen[string(raw)]
		if !ok {
			errs = specErrors(raw)
			seen[string(raw)] = errs
		}
		return errs
	}
	out := make([]nginxconf.Reader[Site], len(readers))
	for i, r := range readers {
		read := r.Read
		r.Read = func(f *nginxconf.File, v *Site) bool {
			before := check(v.Spec)
			if !read(f, v) {
				return false
			}
			for e := range check(v.Spec) {
				if !before[e] {
					return false
				}
			}
			return true
		}
		out[i] = r
	}
	return out
}
