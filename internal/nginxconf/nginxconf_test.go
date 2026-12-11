package nginxconf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vmContext(name string) Context {
	switch {
	case name == "edge.conf":
		return CtxMain
	case strings.HasPrefix(name, "stream.d_"):
		return CtxStream
	case name == "stubs_server.conf":
		return CtxServer
	}
	return CtxHTTP
}

func TestLiveConfig(t *testing.T) {
	files, _ := filepath.Glob("testdata/vm230/*.conf")
	if len(files) == 0 {
		t.Fatal("no fixtures")
	}
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := Parse(src)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if f.String() != string(src) {
			t.Fatalf("%s: round trip changed the file", path)
		}
		if issues := Validate(f, vmContext(filepath.Base(path)), Default()); len(issues) > 0 {
			t.Errorf("%s: %v", path, issues)
		}
	}
}

func TestLexer(t *testing.T) {
	src := `location ~* "\.(css|js)$" {
    set $a "x;y";
    rewrite ^/a${b}c} /x;
    content_by_lua_block {
        local s = "}" .. '{' -- }
        local t = [==[ } ]==]
        --[[ { ]]
        if x then ngx.say("{") end
    }
    add_header X-A "it's" always;
}
`
	f, err := ParseString(src)
	if err != nil {
		t.Fatal(err)
	}
	loc := f.Nodes[0]
	if loc.Args[1].Value != `\.(css|js)$` || len(loc.Block) != 4 {
		t.Fatalf("location: %+v", loc)
	}
	if v := loc.Block[0].Args[1].Value; v != "x;y" {
		t.Fatalf("set: %q", v)
	}
	if v := loc.Block[1].Args[0].Value; v != "^/a${b}c}" {
		t.Fatalf("rewrite: %q", v)
	}
	if lua := loc.Block[2]; !lua.Lua || !strings.Contains(lua.Body(f.Src), `ngx.say("{")`) {
		t.Fatalf("lua: %+v", lua)
	}
}

func TestSyntaxErrors(t *testing.T) {
	for src, want := range map[string]string{
		"server {\n  listen 80;\n":      "line 3: unexpected end of file",
		"listen 80\n}":                  `line 2: unexpected "}"`,
		"add_header X \"a\"b;":          "line 1: unexpected 'b'",
		"return 200 \"x;\n":             "line 1: unterminated quoted string",
		"content_by_lua_block { x = 1 ": "line 1: unterminated Lua block",
	} {
		_, err := ParseString(src)
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q: got %v, want %s", src, err, want)
		}
	}
}

func TestValidate(t *testing.T) {
	src := `listen 80;
add_header X-A;
gzip maybe;
location / {
    proxy_pass http://a;
    proxy_buffering on;
    worker_processes 2;
    if ($x) { return 403; }
}
foo bar;
location /b;
`
	f, err := ParseString(src)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, i := range Validate(f, CtxServer, Default()) {
		got = append(got, fmt.Sprintf("line %d: %s", i.Line, i.Msg))
	}
	want := []string{
		`line 2: "add_header" takes 2 or 3 arguments, got 1`,
		`line 3: "gzip" takes on or off, not "maybe"`,
		`line 7: "worker_processes" is not allowed in location blocks`,
		`line 10: unknown directive "foo"`,
		`line 11: "location" needs a block`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
	if issues := Validate(f, CtxServer, nil); len(issues) != 0 {
		t.Fatalf("no table: %v", issues)
	}
}

func mustParse(t *testing.T, src string) *File {
	t.Helper()
	f, err := ParseString(src)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestEdits(t *testing.T) {
	src := `server {
    # main site
    listen 80;
    server_name a.test;  # names

    location / {
        root /srv/a;
    }
    location /empty/ {}
}
`
	f := mustParse(t, src)
	srv := f.Nodes[0]
	step := func(nf *File, err error) *File {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return nf
	}
	f = step(f.SetArgs(Find(srv.Block, "server_name"), "a.test", "b test"))
	srv = f.Nodes[0]
	f = step(f.Insert(srv, Find(srv.Block, "listen"), Directive("listen", "443", "ssl")))
	srv = f.Nodes[0]
	f = step(f.Append(Find(srv.Block, "location", "/"), Directive("expires", "1d")))
	srv = f.Nodes[0]
	f = step(f.Append(Find(srv.Block, "location", "/empty/"), Directive("return", "404")))
	srv = f.Nodes[0]
	f = step(f.Delete(Find(srv.Block, "listen", "80")))
	srv = f.Nodes[0]
	f = step(f.Append(srv, "location /new/ {\n    return 204;\n}"))
	want := `server {
    # main site
    listen 443 ssl;
    server_name a.test "b test";  # names

    location / {
        root /srv/a;
        expires 1d;
    }
    location /empty/ {
        return 404;
    }
    location /new/ {
        return 204;
    }
}
`
	if f.String() != want {
		t.Fatalf("got\n%s", f.String())
	}
}

func Directive(name string, args ...string) string {
	var b strings.Builder
	b.WriteString(name)
	for _, a := range args {
		b.WriteByte(' ')
		b.WriteString(Quote(a))
	}
	b.WriteByte(';')
	return b.String()
}
