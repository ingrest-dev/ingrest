package nginxconf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var fuzzSeeds = []string{
	"",
	"events {}\n",
	"http { server { listen 80; location / { return 200 \"a;b\"; } } }\n",
	"server {\n    # field: tuning\n    set $a \"b\\\"c\";\n    location ~* ^/x(y|z)$ { deny all; }\n}\n",
	"location /l { content_by_lua_block { local s = \"}\" ngx.say(s) } }\n",
	"map $a $b { default 0; ~x 1; }\n",
	"a 'b;c' \"d\" e\\;f;\n",
	"# only a comment",
	"{",
	"}",
}

func addConfSeeds(f *testing.F) []string {
	f.Helper()
	seeds := fuzzSeeds
	files, err := filepath.Glob("testdata/vm230/*")
	if err != nil {
		f.Fatal(err)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		seeds = append(seeds, string(data))
	}
	return seeds
}

func checkNodes(t *testing.T, nodes []*Node, size int) {
	t.Helper()
	Walk(nodes, func(n *Node) bool {
		if n.Start < 0 || n.End > size || n.Start > n.End {
			t.Fatalf("node %q at %d..%d in %d bytes", n.Name, n.Start, n.End, size)
		}
		return true
	})
}

func FuzzParse(f *testing.F) {
	for _, s := range addConfSeeds(f) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		file, err := ParseString(src)
		if err != nil {
			return
		}
		checkNodes(t, file.Nodes, len(src))
		again, err := ParseString(src)
		if err != nil {
			t.Fatalf("second parse: %v", err)
		}
		if !Same(src, string(again.Src)) {
			t.Fatal("parse changed the source")
		}
		Drift(file, file)
		Extra(file, again)
		Changes(file, again)
	})
}

func FuzzPatch(f *testing.F) {
	seeds := addConfSeeds(f)
	for i, s := range seeds {
		f.Add(s, seeds[(i+1)%len(seeds)])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		base, err := ParseString(a)
		if err != nil {
			return
		}
		next, err := ParseString(b)
		if err != nil {
			return
		}
		same, err := Patch(base, base, base, false)
		if err != nil {
			t.Fatalf("patch without changes: %v", err)
		}
		if len(same.Conflicts) != 0 || string(same.File.Src) != a {
			t.Fatalf("patch without changes rewrote the file: %v\n%q\n%q", same.Conflicts, a, same.File.Src)
		}
		res, err := Patch(base, base, next, false)
		if err != nil {
			return
		}
		if len(res.Conflicts) != 0 {
			t.Fatalf("no hand edit, yet conflicts: %v", res.Conflicts)
		}
		parsed, err := ParseString(string(res.File.Src))
		if err != nil {
			t.Fatalf("patched file does not parse: %v\n%q", err, res.File.Src)
		}
		if drift := Drift(parsed, next); len(drift) != 0 {
			t.Fatalf("patched file differs from the render: %v\n%q\n%q", drift, res.File.Src, b)
		}
		twice, err := Patch(parsed, next, next, false)
		if err != nil {
			t.Fatalf("second patch: %v", err)
		}
		if string(twice.File.Src) != string(parsed.Src) {
			t.Fatalf("second patch changed the file:\n%q\n%q", parsed.Src, twice.File.Src)
		}
		if strings.Contains(a+b, "own.invalid") {
			return
		}
		for _, src := range []string{ownServer + a, a + "\n" + ownServer} {
			conf, err := ParseString(src)
			if err != nil {
				continue
			}
			mine, err := Patch(conf, base, next, false)
			if err != nil {
				t.Fatalf("patch with an own server: %v\n%q", err, src)
			}
			got := string(mine.File.Src)
			own := strings.TrimSuffix(ownServer, "\n")
			if len(mine.Conflicts) != 0 || strings.Count(got, own) != 1 || !Same(strings.Replace(got, own, "", 1), string(res.File.Src)) {
				t.Fatalf("own server changed the patch: %v\n%q\n%q", mine.Conflicts, got, res.File.Src)
			}
			if drift := Drift(mustParse(t, got), next); len(drift) != 0 {
				t.Fatalf("own server brought drift %v\n%q", drift, got)
			}
		}
	})
}

const ownServer = "server {\n    listen 59999;\n    server_name own.invalid;\n}\n"
