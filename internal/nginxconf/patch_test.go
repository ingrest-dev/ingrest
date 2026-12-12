package nginxconf

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const patchBase = `# site: app
upstream app_app {
    server 127.0.0.1:8080;
}
server {
    listen 80;
    # field: spec.domains
    server_name a.test;
    # field: spec.headers
    add_header X-A "1";
    # field: spec.locations[0]
    location /api/ {
        proxy_pass http://app_app;
        proxy_read_timeout 30s;
    }
    # field: spec.proxy
    location / {
        proxy_pass http://app_app;
    }
}
`

func patch(t *testing.T, conf, base, next string, force bool) PatchResult {
	t.Helper()
	res, err := Patch(mustParse(t, conf), mustParse(t, base), mustParse(t, next), force)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestPatchKeepsHandEdits(t *testing.T) {
	conf := StripMarkers(patchBase)
	conf = strings.Replace(conf, "    server_name a.test;\n", "    server_name a.test;\n    # my tweak\n    gzip_vary on;\n", 1)
	conf = strings.Replace(conf, "        proxy_pass http://app_app;\n    }\n}", "        proxy_pass http://app_app;\n        proxy_buffering off;\n    }\n}", 1)

	next := strings.Replace(patchBase, `add_header X-A "1";`, `add_header X-A "2";`+"\n    add_header X-B b;", 1)
	next = strings.Replace(next, "proxy_read_timeout 30s;", "proxy_read_timeout 60s;", 1)
	next = strings.Replace(next, "    # field: spec.proxy\n", "    # field: spec.locations[1]\n    location /new/ {\n        return 204;\n    }\n    # field: spec.proxy\n", 1)
	next = strings.Replace(next, "server 127.0.0.1:8080;", "server 127.0.0.1:8080;\n    server 127.0.0.1:8081 backup;", 1)

	res := patch(t, conf, patchBase, next, false)
	if len(res.Conflicts) > 0 {
		t.Fatalf("conflicts %v", res.Conflicts)
	}
	want := `# site: app
upstream app_app {
    server 127.0.0.1:8080;
    server 127.0.0.1:8081 backup;
}
server {
    listen 80;
    server_name a.test;
    # my tweak
    gzip_vary on;
    add_header X-A "2";
    add_header X-B b;
    location /api/ {
        proxy_pass http://app_app;
        proxy_read_timeout 60s;
    }
    location /new/ {
        return 204;
    }
    location / {
        proxy_pass http://app_app;
        proxy_buffering off;
    }
}
`
	if got := res.File.String(); got != want {
		t.Fatalf("got\n%s", got)
	}
}

func TestPatchConflicts(t *testing.T) {
	conf := strings.Replace(StripMarkers(patchBase), `add_header X-A "1";`, `add_header X-A "mine";`, 1)
	next := strings.Replace(patchBase, `add_header X-A "1";`, `add_header X-A "2";`, 1)
	res := patch(t, conf, patchBase, next, false)
	if !slices.Equal(res.Conflicts, []string{"spec.headers"}) || res.File.String() != conf {
		t.Fatalf("conflicts %v\n%s", res.Conflicts, res.File)
	}
	res = patch(t, conf, patchBase, next, true)
	if len(res.Conflicts) > 0 || !strings.Contains(res.File.String(), `add_header X-A "2";`) {
		t.Fatalf("force: %v\n%s", res.Conflicts, res.File)
	}

	gone := strings.Replace(StripMarkers(patchBase), "    location /api/ {\n        proxy_pass http://app_app;\n        proxy_read_timeout 30s;\n    }\n", "", 1)
	next = strings.Replace(patchBase, "proxy_read_timeout 30s;", "proxy_read_timeout 60s;", 1)
	if res := patch(t, gone, patchBase, next, false); !slices.Equal(res.Conflicts, []string{"spec.locations[0]"}) {
		t.Fatalf("removed location: %v", res.Conflicts)
	}

	extra := strings.Replace(StripMarkers(patchBase), "proxy_read_timeout 30s;", "proxy_read_timeout 30s;\n        proxy_buffering off;", 1)
	next = strings.Replace(patchBase, "    # field: spec.locations[0]\n    location /api/ {\n        proxy_pass http://app_app;\n        proxy_read_timeout 30s;\n    }\n", "", 1)
	if res := patch(t, extra, patchBase, next, false); !slices.Equal(res.Conflicts, []string{"spec.locations[0]"}) {
		t.Fatalf("delete edited location: %v", res.Conflicts)
	}
}

func TestPatchUnchanged(t *testing.T) {
	conf := strings.Replace(StripMarkers(patchBase), "listen 80;", "listen 80;\n    access_log off;", 1)
	res := patch(t, conf, patchBase, patchBase, false)
	if res.File.String() != conf {
		t.Fatal("unchanged render touched the file")
	}
}

func TestDrift(t *testing.T) {
	base := mustParse(t, patchBase)
	conf := strings.Replace(StripMarkers(patchBase), `add_header X-A "1";`, `add_header X-A "mine";`, 1)
	conf = strings.Replace(conf, "proxy_read_timeout 30s;", "proxy_read_timeout 30s;\n        proxy_buffering off;", 1)
	if got := Drift(mustParse(t, conf), base); !slices.Equal(got, []string{"spec.headers"}) {
		t.Fatalf("drift %v", got)
	}
	f := mustParse(t, conf)
	if n := f.NodeAt(12); n == nil || n.Name != "proxy_buffering" {
		t.Fatalf("node at 12: %+v", n)
	}
	if tag := base.Tag(Locate(base, f.Path(f.NodeAt(11)))); tag != "spec.locations[0]" {
		t.Fatalf("tag %q", tag)
	}
}

func TestPatchCases(t *testing.T) {
	const redirect = "server {\n    listen 80;\n    server_name a;\n    location / {\n        return 301 https://$host$request_uri;\n    }\n}\n"
	cases := []struct {
		name, conf, base, next string
		force                  bool
		want                   string
		conflicts              []string
	}{
		{
			name: "location gains ^~ and keeps a hand edit inside",
			conf: "server {\n    location /a/ {\n        add_header X 1;\n        deny all;\n    }\n}\n",
			base: "server {\n    location /a/ {\n        deny all;\n    }\n}\n",
			next: "server {\n    location ^~ /a/ {\n        deny all;\n        location ~ \\.php$ {\n            return 403;\n        }\n    }\n}\n",
			want: "server {\n    location ^~ /a/ {\n        add_header X 1;\n        deny all;\n        location ~ \\.php$ {\n            return 403;\n        }\n    }\n}\n",
		},
		{
			name: "location drops ^~ and keeps a hand edit inside",
			conf: "server {\n    location ^~ /a/ {\n        add_header X 1;\n        deny all;\n        location ~ \\.php$ {\n            return 403;\n        }\n    }\n}\n",
			base: "server {\n    location ^~ /a/ {\n        deny all;\n        location ~ \\.php$ {\n            return 403;\n        }\n    }\n}\n",
			next: "server {\n    location /a/ {\n        return 200;\n    }\n}\n",
			want: "server {\n    location /a/ {\n        add_header X 1;\n        return 200;\n    }\n}\n",
		},
		{
			name: "location with ^~ set by hand stays",
			conf: "server {\n    location ^~ /a/ {\n        deny all;\n    }\n}\n",
			base: "server {\n    location /a/ {\n        deny all;\n    }\n}\n",
			next: "server {\n    location /a/ {\n        allow all;\n    }\n}\n",
			want: "server {\n    location ^~ /a/ {\n        allow all;\n    }\n}\n",
		},
		{
			name: "listen moves to the SNI socket",
			conf: "server {\n    listen 443 ssl;\n    server_name a;\n    server_tokens off;\n}\n",
			base: "server {\n    listen 443 ssl;\n    server_name a;\n}\n",
			next: "server {\n    listen unix:/run/https.sock ssl proxy_protocol;\n    server_name a;\n}\n",
			want: "server {\n    listen unix:/run/https.sock ssl proxy_protocol;\n    server_name a;\n    server_tokens off;\n}\n",
		},
		{
			name: "default server moves to the SNI socket",
			conf: "server {\n    listen 443 ssl default_server reuseport;\n    listen [::]:443 ssl default_server reuseport;\n    server_name _;\n    server_tokens off;\n}\n",
			base: "server {\n    listen 443 ssl default_server reuseport;\n    listen [::]:443 ssl default_server reuseport;\n    server_name _;\n}\n",
			next: "server {\n    listen unix:/run/https.sock ssl default_server proxy_protocol;\n    server_name _;\n}\n",
			want: "server {\n    listen unix:/run/https.sock ssl default_server proxy_protocol;\n    server_name _;\n    server_tokens off;\n}\n",
		},
		{
			name: "default server leaves the SNI socket",
			conf: "server {\n    listen unix:/run/https.sock ssl default_server proxy_protocol;\n    server_name _;\n    server_tokens off;\n}\n",
			base: "server {\n    listen unix:/run/https.sock ssl default_server proxy_protocol;\n    server_name _;\n}\n",
			next: "server {\n    listen 443 ssl default_server reuseport;\n    listen [::]:443 ssl default_server reuseport;\n    server_name _;\n}\n",
			want: "server {\n    listen 443 ssl default_server reuseport;\n    listen [::]:443 ssl default_server reuseport;\n    server_name _;\n    server_tokens off;\n}\n",
		},
		{
			name: "default server swaps its only listen inside http",
			conf: "http {\n    server {\n        listen 80 default_server;\n        return 444;\n    }\n    server {\n        listen 443 ssl default_server;\n        server_name _;\n    }\n}\n",
			base: "http {\n    server {\n        listen 80 default_server;\n        return 444;\n    }\n    server {\n        listen 443 ssl default_server;\n        server_name _;\n    }\n}\n",
			next: "http {\n    server {\n        listen 80 default_server;\n        return 444;\n    }\n    server {\n        listen 8443 ssl default_server;\n        server_name _;\n    }\n}\n",
			want: "http {\n    server {\n        listen 80 default_server;\n        return 444;\n    }\n    server {\n        listen 8443 ssl default_server;\n        server_name _;\n    }\n}\n",
		},
		{
			name: "tls on adds a redirect server and keeps the main one",
			conf: "server {\n    listen 80;\n    server_name a;\n    location /hand/ {\n        return 200;\n    }\n}\n",
			base: "server {\n    listen 80;\n    server_name a;\n}\n",
			next: redirect + "server {\n    listen 443 ssl;\n    server_name a;\n}\n",
			want: redirect + "server {\n    listen 443 ssl;\n    server_name a;\n    location /hand/ {\n        return 200;\n    }\n}\n",
		},
		{
			name: "tls off drops the redirect server",
			conf: redirect + "server {\n    listen 443 ssl;\n    server_name a;\n    server_tokens off;\n}\n",
			base: redirect + "server {\n    listen 443 ssl;\n    server_name a;\n}\n",
			next: "server {\n    listen 80;\n    server_name a;\n}\n",
			want: "server {\n    listen 80;\n    server_name a;\n    server_tokens off;\n}\n",
		},
		{
			name: "duplicate keys deleted from the end",
			conf: "server {\n    listen 443 ssl;\n    listen 443 quic;\n    ssl_certificate a;\n    ssl_certificate b;\n}\n",
			base: "server {\n    listen 443 ssl;\n    listen 443 quic;\n    ssl_certificate a;\n    ssl_certificate b;\n}\n",
			next: "server {\n    listen 80;\n}\n",
			want: "server {\n    listen 80;\n}\n",
		},
		{
			name:      "set on a removed directive conflicts",
			conf:      "server {\n    listen 80;\n}\n",
			base:      "server {\n    listen 80;\n    # field: spec.headers\n    add_header X-A 1;\n}\n",
			next:      "server {\n    listen 80;\n    # field: spec.headers\n    add_header X-A 2;\n}\n",
			want:      "server {\n    listen 80;\n}\n",
			conflicts: []string{"spec.headers"},
		},
		{
			name:  "force puts a removed directive back in place",
			conf:  "server {\n    listen 80;\n    server_name a;\n}\n",
			base:  "server {\n    listen 80;\n    add_header X-A 1;\n    server_name a;\n}\n",
			next:  "server {\n    listen 80;\n    add_header X-A 2;\n    server_name a;\n}\n",
			force: true,
			want:  "server {\n    listen 80;\n    add_header X-A 2;\n    server_name a;\n}\n",
		},
		{
			name:  "force puts a removed block back with its children",
			conf:  "server {\n    listen 80;\n    location / {\n        proxy_pass x;\n    }\n}\n",
			base:  "server {\n    listen 80;\n    location /api/ {\n        proxy_read_timeout 30s;\n    }\n    location / {\n        proxy_pass x;\n    }\n}\n",
			next:  "server {\n    listen 80;\n    location /api/ {\n        proxy_read_timeout 90s;\n        proxy_buffering off;\n    }\n    location / {\n        proxy_pass x;\n    }\n}\n",
			force: true,
			want:  "server {\n    listen 80;\n    location /api/ {\n        proxy_read_timeout 90s;\n        proxy_buffering off;\n    }\n    location / {\n        proxy_pass x;\n    }\n}\n",
		},
		{
			name: "insert lands before the next sibling when earlier ones are gone",
			conf: "server {\n    return 444;\n}\n",
			base: "server {\n    server_name a;\n    return 444;\n}\n",
			next: "server {\n    server_name a;\n    rewrite ^ /x;\n    return 444;\n}\n",
			want: "server {\n    rewrite ^ /x;\n    return 444;\n}\n",
		},
		{
			name: "insert after a trailing comment without a newline",
			conf: "# note",
			base: "",
			next: "a 1;\n",
			want: "# note\na 1;\n",
		},
		{
			name: "a name with a hash never takes the key of a twin",
			conf: "a;\na;\na#1;\n",
			base: "a;\na;\na#1;\n",
			next: "",
			want: "",
		},
		{
			name: "multi-line quoted value keeps its lines when indented",
			conf: "http {\n    a 1;\n}\n",
			base: "http {\n    a 1;\n}\n",
			next: "http {\n    a 1;\n    return 200 \"x\ny\";\n}\n",
			want: "http {\n    a 1;\n    return 200 \"x\ny\";\n}\n",
		},
		{
			name: "insert at the start of a one-line block keeps its children",
			conf: "server{0;0{}}",
			base: "server{0;0{}}",
			next: "server{1;0;0{}}",
			want: "server{\n    1;\n    0;0{}}",
		},
		{
			name: "insert after the last child of a one-line block closes it on its own line",
			conf: "http {\n    server { a 1; }\n}\n",
			base: "http {\n    server { a 1; }\n}\n",
			next: "http {\n    server { a 1; b 2; }\n}\n",
			want: "http {\n    server { a 1;\n        b 2;\n    }\n}\n",
		},
		{
			name: "insert between children of a one-line block",
			conf: "server { a 1; c 3; }\n",
			base: "server { a 1; c 3; }\n",
			next: "server { a 1; b 2; c 3; }\n",
			want: "server { a 1;\n    b 2;\n    c 3; }\n",
		},
		{
			name: "multi-line Lua string keeps its lines when indented",
			conf: "http {\n}\n",
			base: "http {\n}\n",
			next: "http {\n    content_by_lua_block {\n        ngx.say([[\nline\n  two]], \"a\\\nb\")\n    }\n}\n",
			want: "http {\n    content_by_lua_block {\n        ngx.say([[\nline\n  two]], \"a\\\nb\")\n    }\n}\n",
		},
		{
			name: "insert into an empty file",
			conf: "",
			base: "",
			next: "map $a $b {\n    default 1;\n}\n",
			want: "map $a $b {\n    default 1;\n}\n",
		},
		{
			name: "renamed route keeps neighbours",
			conf: "server {\n    location /a/ {\n        return 200;\n    }\n    location / {\n        return 404;\n    }\n}\n",
			base: "server {\n    location /a/ {\n        return 200;\n    }\n    location / {\n        return 404;\n    }\n}\n",
			next: "server {\n    location /b/ {\n        return 200;\n    }\n    location / {\n        return 404;\n    }\n}\n",
			want: "server {\n    location /b/ {\n        return 200;\n    }\n    location / {\n        return 404;\n    }\n}\n",
		},
		{
			name: "quoted args keep their quotes",
			conf: "server {\n    add_header X-A \"1\" always;\n}\n",
			base: "server {\n    add_header X-A \"1\" always;\n}\n",
			next: "server {\n    add_header X-A \"a b\" always;\n}\n",
			want: "server {\n    add_header X-A \"a b\" always;\n}\n",
		},
		{
			name: "lua block body change",
			conf: "server {\n    access_by_lua_block { a() }\n    # mine\n}\n",
			base: "server {\n    access_by_lua_block { a() }\n}\n",
			next: "server {\n    access_by_lua_block { b(\"}\") }\n}\n",
			want: "server {\n    access_by_lua_block { b(\"}\") }\n    # mine\n}\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := patch(t, c.conf, c.base, c.next, c.force)
			if got := res.File.String(); got != c.want {
				t.Fatalf("got\n%s\nwant\n%s", got, c.want)
			}
			if !slices.Equal(res.Conflicts, c.conflicts) {
				t.Fatalf("conflicts %v, want %v", res.Conflicts, c.conflicts)
			}
		})
	}
}

func TestPatchHeldDelete(t *testing.T) {
	base := "server {\n    # field: spec.shield\n    set $mode block;\n    # field: spec.domains\n    server_name a;\n}\n"
	conf := "server {\n    set $mode mine;\n    server_name a;\n}\n"
	next := "server {\n    # field: spec.domains\n    server_name a;\n}\n"
	res := patch(t, conf, base, next, false)
	if res.File.String() != conf || !slices.Equal(res.Conflicts, []string{"spec.shield"}) {
		t.Fatalf("%v\n%s", res.Conflicts, res.File)
	}
	if d := Drift(mustParse(t, conf), res.Base); !slices.Equal(d, []string{"spec.shield"}) {
		t.Fatalf("held node not reported: %v\n%s", d, res.Base)
	}
	again := patch(t, res.File.String(), res.Base.String(), next, false)
	if !slices.Equal(again.Conflicts, []string{"spec.shield"}) || again.Base.String() != res.Base.String() {
		t.Fatalf("not stable: %v\n%s", again.Conflicts, again.Base)
	}
	forced := patch(t, res.File.String(), res.Base.String(), next, true)
	if strings.Contains(forced.File.String(), "$mode") || len(Drift(forced.File, forced.Base)) > 0 {
		t.Fatalf("force:\n%s", forced.File)
	}
}

func TestSame(t *testing.T) {
	a := "server {\n    # field: x\n    listen 80;\n    add_header A \"1\";\n}\n"
	for _, b := range []string{"server { listen 80; add_header A 1; }", "server {\n\tlisten   80;\n    # other\n    add_header A '1';\n}"} {
		if !Same(a, b) {
			t.Fatalf("%q", b)
		}
	}
	for _, b := range []string{"server { listen 81; add_header A 1; }", "server { listen 80; }", "server {"} {
		if Same(a, b) {
			t.Fatalf("%q", b)
		}
	}
}

func TestLinearAndDepth(t *testing.T) {
	src := strings.Repeat("a;\n", 262144/3)
	st := time.Now()
	f, err := ParseString(src)
	if err != nil {
		t.Fatal(err)
	}
	Validate(f, CtxHTTP, Default())
	if d := time.Since(st); d > 2*time.Second {
		t.Fatalf("parse and validate took %v", d)
	}
	if n := f.NodeAt(80000); n == nil || n.Line != 80000 {
		t.Fatal("line lookup")
	}
	if _, err := ParseString(strings.Repeat("a {", 200) + strings.Repeat("}", 200)); err == nil || !strings.Contains(err.Error(), "nested too deeply") {
		t.Fatalf("depth: %v", err)
	}
	if _, err := ParseString(strings.Repeat("a {", 60) + strings.Repeat("}", 60)); err != nil {
		t.Fatal(err)
	}
}

func TestRebaseTakesTaggedLines(t *testing.T) {
	conf, err := ParseString("a 1;\nb 2;\nhand 3;\nhttp {\n    c 4;\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	next, err := ParseString("# field: locked\na 9;\n# field: free\nb 9;\n# field: locked\nd 9;\nhttp {\n    # field: locked\n    c 9;\n    e 9;\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Rebase(conf, next, func(tag string) bool { return tag == "locked" })
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"a 9;", "b 2;", "hand 3;", "d 9;", "c 9;"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "b 9;") {
		t.Fatalf("a free line changed:\n%s", got)
	}
}

func TestPatchHoldKeepsUnappliedLinesInBase(t *testing.T) {
	const base = "server {\n    set $shield \"\";\n}\n"
	const next = "server {\n    set $shield $sh_s_app;\n    limit_req zone=sh_a burst=5;\n}\n"
	hold := func(conf, base, next string) PatchResult {
		t.Helper()
		res, err := PatchHold(mustParse(t, conf), mustParse(t, base), mustParse(t, next), false)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	edited := "server {\n    set $shield \"x\";\n}\n"
	res := hold(edited, base, next)
	if len(res.Conflicts) == 0 {
		t.Fatal("conflict lost")
	}
	if res.Base.String() == next || !strings.Contains(res.Base.String(), `set $shield "";`) || !strings.Contains(res.Base.String(), "limit_req") {
		t.Fatalf("base advanced past the held line:\n%s", res.Base.String())
	}
	again := hold(res.File.String(), res.Base.String(), next)
	if len(again.Conflicts) == 0 {
		t.Fatal("the next render must see the conflict again")
	}
	fixed := hold(strings.ReplaceAll(res.File.String(), `"x"`, `""`), res.Base.String(), next)
	if len(fixed.Conflicts) != 0 || !strings.Contains(fixed.File.String(), "$sh_s_app") || fixed.Base.String() != next {
		t.Fatalf("retry failed: %v\n%s", fixed.Conflicts, fixed.File.String())
	}
	plain, err := Patch(mustParse(t, edited), mustParse(t, base), mustParse(t, next), false)
	if err != nil || plain.Base.String() != next {
		t.Fatalf("Patch must keep moving the base: %v", err)
	}
	inserted := hold("server {\n    limit_req zone=sh_a burst=9;\n    set $shield \"\";\n}\n", base, next)
	if len(inserted.Conflicts) == 0 || strings.Contains(inserted.Base.String(), "limit_req") {
		t.Fatalf("held insert stayed in the base:\n%s", inserted.Base.String())
	}
}

func TestLimitReqKeyedByZone(t *testing.T) {
	const base = "server {\n    limit_req zone=sh_a burst=5;\n    limit_req zone=sh_b burst=5;\n}\n"
	const next = "server {\n    limit_req zone=sh_b burst=5;\n}\n"
	res, err := Patch(mustParse(t, "server {\n    limit_req zone=sh_a burst=5;\n    limit_req zone=sh_b burst=50;\n}\n"), mustParse(t, base), mustParse(t, next), false)
	if err != nil || len(res.Conflicts) != 0 {
		t.Fatalf("%v %v", res.Conflicts, err)
	}
	if got := res.File.String(); strings.Contains(got, "sh_a") || !strings.Contains(got, "zone=sh_b burst=50") {
		t.Fatal(got)
	}
}

func TestOneLineBlockEditSequence(t *testing.T) {
	const hand = "hand 1;"
	steps := []string{
		"server { # field: t\n a 1; b 2; }\n",
		"server { # field: t\n a 1; # field: u\n c 3; # field: t\n b 2; }\n",
		"server { # field: t\n a 1; # field: u\n c 4; # field: t\n b 2; }\n",
		"server { # field: u\n c 4; # field: t\n b 2; }\n",
		"server { # field: t\n a 1; # field: u\n c 4; # field: t\n b 2; d \"x\ny\"; }\n",
		"server { # field: t\n b 2; d \"x\ny\"; }\n",
	}
	conf := mustParse(t, "server { a 1; "+hand+" b 2; }\n")
	base := steps[0]
	for i, next := range steps[1:] {
		res, err := PatchHold(conf, mustParse(t, base), mustParse(t, next), false)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		got := res.File.String()
		parsed, err := ParseString(got)
		if err != nil {
			t.Fatalf("step %d: patched file does not parse: %v\n%s", i, err, got)
		}
		if len(res.Conflicts) > 0 || !strings.Contains(got, hand) {
			t.Fatalf("step %d: conflicts %v or hand line lost\n%s", i, res.Conflicts, got)
		}
		if !Same(strings.Replace(got, hand, "", 1), next) {
			t.Fatalf("step %d: file does not follow the render\n%s\n--- render\n%s", i, got, StripMarkers(next))
		}
		if d := Drift(parsed, res.Base); len(d) > 0 {
			t.Fatalf("step %d: drift %v\n%s", i, d, got)
		}
		conf, base = parsed, res.Base.String()
	}
	held, err := PatchHold(mustParse(t, "server { a 1; c 9; b 2; }\n"),
		mustParse(t, "server { # field: t\n a 1; # field: u\n c 3; # field: t\n b 2; }\n"),
		mustParse(t, "server { # field: t\n a 1; b 2; }\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	nb, err := ParseString(held.Base.String())
	if err != nil || Locate(nb, []string{"server", "b"}) == nil || Locate(nb, []string{"server", "c"}) == nil {
		t.Fatalf("held delete broke the base: %v\n%s", err, held.Base)
	}
}

func TestHashNamesAndTrailingCommentEditSequence(t *testing.T) {
	steps := []string{
		"",
		"a 1;\na 2;\na#1 3;\n",
		"a 1;\na#1 3;\n",
		"a 1;\na#1 4;\nb\\#2 5;\n",
		"a#1 4;\nb\\#2 5;\nb#2 6;\n",
		"",
		"c 7;\n",
	}
	conf := mustParse(t, "# note")
	base := steps[0]
	for i, next := range steps[1:] {
		res, err := PatchHold(conf, mustParse(t, base), mustParse(t, next), false)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		got := res.File.String()
		parsed, err := ParseString(got)
		if err != nil {
			t.Fatalf("step %d: patched file does not parse: %v\n%s", i, err, got)
		}
		if len(res.Conflicts) > 0 || !Same(got, next) || len(parsed.Comments) != 1 {
			t.Fatalf("step %d: conflicts %v, comment or render lost\n%q\n--- render\n%q", i, res.Conflicts, got, next)
		}
		if d := Drift(parsed, res.Base); len(d) > 0 {
			t.Fatalf("step %d: drift %v\n%s", i, d, got)
		}
		conf, base = parsed, res.Base.String()
	}
}
