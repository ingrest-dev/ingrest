package nginxconf

import (
	"slices"
	"strings"
	"testing"
)

func serverConf(body ...string) string {
	return "server {\n    " + strings.Join(body, "\n    ") + "\n}\n"
}

func checkOrder(t *testing.T, text string, want ...string) {
	t.Helper()
	rest := text
	for _, w := range want {
		_, after, ok := strings.Cut(rest, w)
		if !ok {
			t.Fatalf("want the order %q in\n%s", want, text)
		}
		rest = after
	}
}

func TestPatchFollowsRuleOrder(t *testing.T) {
	const access = "# field: spec.access"
	base := serverConf(access, "allow 10.0.0.0/8; # office", "deny 10.0.0.66;", "deny all;")
	swapped := serverConf(access, "deny 10.0.0.66;", "allow 10.0.0.0/8; # office", "deny all;")
	added := serverConf(access, "deny 10.0.0.66;", "deny 10.0.0.67;", "allow 10.0.0.0/8; # office", "deny all;")
	raw := serverConf("# field: spec.raw", "if ($a) {", "    return 403;", "}", "if ($b) {", "    return 404;", "}",
		"location ~ ^/a {", "    return 403;", "}", "location ~ ^/a/b {", "    return 404;", "}")
	rawSwapped := serverConf("# field: spec.raw", "if ($b) {", "    return 404;", "}", "if ($a) {", "    return 403;", "}",
		"location ~ ^/a/b {", "    return 404;", "}", "location ~ ^/a {", "    return 403;", "}")
	for name, c := range map[string]struct {
		conf, base, next string
		want             []string
		conflict         string
		force            bool
	}{
		"swap":      {conf: StripMarkers(base), base: base, next: swapped, want: []string{"deny 10.0.0.66;\n", "allow 10.0.0.0/8; # office\n", "deny all;"}},
		"swap back": {conf: StripMarkers(swapped), base: swapped, next: base, want: []string{"allow 10.0.0.0/8; # office\n", "deny 10.0.0.66;\n", "deny all;"}},
		"swap and add": {
			conf: StripMarkers(base), base: base, next: added,
			want: []string{"deny 10.0.0.66;", "deny 10.0.0.67;", "allow 10.0.0.0/8; # office", "deny all;"},
		},
		"own rule and note stay": {
			conf: serverConf("allow 10.0.0.0/8; # office", "allow 192.0.2.1;", "# noisy host", "deny 10.0.0.66;", "deny all;"), base: base, next: swapped,
			want: []string{"# noisy host\n    deny 10.0.0.66;", "allow 192.0.2.1;", "allow 10.0.0.0/8; # office", "deny all;"},
		},
		"one line": {
			conf: "server { allow 10.0.0.0/8; deny 10.0.0.66; deny all; # mine\n}", base: base, next: swapped,
			want: []string{"deny 10.0.0.66; ", "allow 10.0.0.0/8; ", "deny all; # mine"},
		},
		"order set by hand": {
			conf: serverConf("deny all;", "allow 10.0.0.0/8;", "deny 10.0.0.66;"), base: base, next: swapped,
			want: []string{"deny all;", "allow 10.0.0.0/8;", "deny 10.0.0.66;"}, conflict: "spec.access",
		},
		"order set by hand, force": {
			conf: serverConf("deny all;", "allow 10.0.0.0/8;", "deny 10.0.0.66;"), base: base, next: swapped, force: true,
			want: []string{"deny 10.0.0.66;", "allow 10.0.0.0/8;", "deny all;"},
		},
		"blocks": {conf: StripMarkers(raw), base: raw, next: rawSwapped, want: []string{"if ($b)", "404", "if ($a)", "403", "^/a/b {", "404", "^/a {", "403"}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := PatchHold(mustParse(t, c.conf), mustParse(t, c.base), mustParse(t, c.next), c.force)
			if err != nil {
				t.Fatal(err)
			}
			checkOrder(t, res.File.String(), c.want...)
			if c.conflict == "" {
				if len(res.Conflicts) > 0 || len(Drift(res.File, res.Base)) > 0 {
					t.Fatalf("conflicts %v, drift %v", res.Conflicts, Drift(res.File, res.Base))
				}
				return
			}
			if !slices.Equal(res.Conflicts, []string{c.conflict}) || !slices.Equal(Drift(res.File, res.Base), []string{c.conflict}) {
				t.Fatalf("conflicts %v, drift %v, want %s", res.Conflicts, Drift(res.File, res.Base), c.conflict)
			}
			checkOrder(t, res.Base.String(), "allow 10.0.0.0/8;", "deny 10.0.0.66;", "deny all;")
		})
	}
}

func TestDriftIgnoresOwnBlocksBetweenRoutes(t *testing.T) {
	base := serverConf("# field: spec.locations[0].path", "location ~ ^/a {", "}", "# field: spec.locations[1].path", "location ~ ^/b {", "}",
		"# field: spec.raw", "location ~ ^/c {", "}")
	if d := Drift(mustParse(t, serverConf("location ~ ^/c {", "}", "location ~ ^/a {", "}", "location ~ ^/b {", "}")), mustParse(t, base)); len(d) > 0 {
		t.Fatalf("drift %v", d)
	}
	if d := Drift(mustParse(t, serverConf("location ~ ^/b {", "}", "location ~ ^/a {", "}", "location ~ ^/c {", "}")), mustParse(t, base)); !slices.Equal(d, []string{"spec.locations.list"}) {
		t.Fatalf("drift %v", d)
	}
}
