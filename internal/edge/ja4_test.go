package edge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestJA4HookFollowsToggle(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	on := false
	bundle := func() Bundle {
		b := bundleOf("server {\n}\n")
		b.JA4 = on
		return b
	}
	r.m.SetSource(func(context.Context) (Bundle, []byte, error) { return bundle(), []byte(`[]`), nil })
	const hook = "ssl_client_hello_by_lua_block {"
	const edit = "server_names_hash_bucket_size 128;"
	edited := false
	fallback := "\n    ssl_certificate " + filepath.Join(r.m.paths.Certs, defaultCertDir, "cert.pem") + ";\n"
	check := func(step string) {
		t.Helper()
		c, err := r.m.Conf(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s := c.Content
		switch {
		case strings.Contains(s, hook) != on:
			t.Fatalf("%s: hook present %v, want %v\n%s", step, !on, on, s)
		case strings.Contains(s, fallback) != on:
			t.Fatalf("%s: http-level certificate present %v, want %v: every server needs an SSL context for the hook\n%s", step, !on, on, s)
		case strings.Count(s, `set $sh_ja4 "";`) != 2:
			t.Fatalf("%s: default servers must declare $sh_ja4\n%s", step, s)
		case !strings.Contains(s, `"ja4":"$sh_ja4"`):
			t.Fatalf("%s: log format lost ja4\n%s", step, s)
		case !strings.Contains(s, `require("ingrest.ja4")`):
			t.Fatalf("%s: init does not load ja4\n%s", step, s)
		case strings.Contains(s, edit) != edited:
			t.Fatalf("%s: hand edit present %v, want %v", step, !edited, edited)
		case len(c.Drift) != 0:
			t.Fatalf("%s: drift %v", step, c.Drift)
		}
	}
	apply := func(step string, v bool) {
		t.Helper()
		on = v
		if _, err := r.m.Apply(ctx, bundle(), Meta{Actor: "test"}, nil); err != nil {
			t.Fatal(step, err)
		}
		check(step)
	}
	apply("fresh", false)
	apply("turned on", true)
	c, err := r.m.Conf(ctx)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(c.Content, "server_tokens off;", "server_tokens off;\n    "+edit, 1)
	if _, err := r.m.SetConf(ctx, text, "", Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	edited = true
	check("hand edit")
	apply("turned off", false)
	apply("turned on again", true)
	apply("same state", true)
}
