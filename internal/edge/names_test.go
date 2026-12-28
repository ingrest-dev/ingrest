package edge

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

func hostOf(n int) string {
	label := strings.Repeat("a", 59) + "."
	return "b" + strings.Repeat(label, n/60+1)[:n-2] + "c"
}

type nameRig struct {
	*applyRig
	t     *testing.T
	names []string
	extra string
	sni   []string
}

func newNameRig(t *testing.T) *nameRig {
	r := &nameRig{applyRig: newApplyRig(t), t: t, names: []string{"a.test"}}
	r.m.SetSource(func(context.Context) (Bundle, []byte, error) { return r.bundle(), []byte(`[]`), nil })
	return r
}

func (r *nameRig) bundle() Bundle {
	b := bundleOf(r.extra + "server {\n    server_name " + strings.Join(r.names, " ") + ";\n}\n")
	if len(r.sni) > 0 {
		b.SNI = true
		b.Files["sni.map"] = []byte(strings.Join(r.sni, " unix:/s;\n") + " unix:/s;\n")
	}
	return b
}

func (r *nameRig) apply(step string) {
	r.t.Helper()
	if _, err := r.m.Apply(r.t.Context(), r.bundle(), Meta{Actor: "test"}, nil); err != nil {
		r.t.Fatal(step, err)
	}
}

func (r *nameRig) edit(step, old, text string) {
	r.t.Helper()
	c, err := r.m.Conf(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	if !strings.Contains(c.Content, old) {
		r.t.Fatalf("%s: %q is not in the configuration", step, old)
	}
	if _, err := r.m.SetConf(r.t.Context(), strings.Replace(c.Content, old, text, 1), c.Base, Meta{Actor: "test"}, false, false); err != nil {
		r.t.Fatal(step, err)
	}
}

func (r *nameRig) live(file string) *nginxconf.File {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.m.paths.Conf, "current", file))
	if err != nil {
		r.t.Fatal(err)
	}
	f, err := nginxconf.Parse(data)
	if err != nil {
		r.t.Fatal(err)
	}
	return f
}

func (r *nameRig) check(step, http, stream string) {
	r.t.Helper()
	main, site := r.live(ConfFile), r.live("http.d/a.conf")
	values := func(nodes []*nginxconf.Node, name string) []string {
		var out []string
		for _, n := range nginxconf.FindAll(nodes, name) {
			out = append(out, n.Values()...)
		}
		return out
	}
	fits := func(sizes, names []string) {
		size := 64
		if len(sizes) > 1 {
			r.t.Fatalf("%s: nginx refuses a size set twice: %v", step, sizes)
		}
		if len(sizes) == 1 {
			var err error
			if size, err = strconv.Atoi(sizes[0]); err != nil {
				r.t.Fatal(step, err)
			}
		}
		for _, n := range names {
			if need := 8 + (len(n)+2+7)/8*8 + 8; need > size {
				r.t.Fatalf("%s: a name of %d characters needs %d bytes, the bucket has %d", step, len(n), need, size)
			}
		}
	}
	names := slices.Clone(r.names)
	for _, srv := range nginxconf.FindAll(httpBlock(main), "server") {
		names = append(names, values(srv.Block, "server_name")...)
	}
	inMain := values(httpBlock(main), serverNamesSize)
	if got := strings.Join(inMain, " "); got != http {
		r.t.Fatalf("%s: http has %q, want %q", step, got, http)
	}
	fits(append(inMain, values(site.Nodes, serverNamesSize)...), names)
	block := nginxconf.Find(main.Nodes, "stream").Block
	inStream := values(block, sniNamesSize)
	if got := strings.Join(inStream, " "); got != stream {
		r.t.Fatalf("%s: stream has %q, want %q", step, got, stream)
	}
	fits(inStream, r.sni)
	firstMap := slices.IndexFunc(block, func(n *nginxconf.Node) bool { return n.Name == "map" })
	size := slices.IndexFunc(block, func(n *nginxconf.Node) bool { return n.Name == sniNamesSize })
	if size >= 0 && firstMap >= 0 && size > firstMap {
		r.t.Fatalf("%s: nginx takes %s only before the first map", step, sniNamesSize)
	}
}

func (r *nameRig) settle(step, http, stream string) {
	r.t.Helper()
	ctx := r.t.Context()
	r.check(step, http, stream)
	version := r.m.CurrentVersion()
	r.apply(step)
	if r.m.CurrentVersion() != version {
		r.t.Fatalf("%s: applying the same sites again made a new version", step)
	}
	c, err := r.m.Conf(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(c.Drift) != 0 || strings.Contains(c.Content, serverNamesSize+largeBucket) || strings.Contains(c.Content, sniNamesSize+largeBucket) {
		r.t.Fatalf("%s: the panel size shows up as an edit, drift %v\n%s", step, c.Drift, c.Content)
	}
	if strings.Count(strings.TrimPrefix(string(r.live(ConfFile).Src), DiskHeader), "\n") != strings.Count(c.Content, "\n") {
		r.t.Fatalf("%s: line numbers of the live file differ from the editor", step)
	}
	if _, _, err := r.m.UpdateSettings(ctx, func(s *Settings) {
		t := s.tuning()
		t.KeepaliveTimeout++
		s.Tuning = t
	}, Meta{Actor: "test"}); err != nil {
		r.t.Fatalf("%s: settings are refused: %v", step, err)
	}
	r.check(step+", settings saved", http, stream)
}

func TestLongNamesFitTheHash(t *testing.T) {
	r := newNameRig(t)
	for _, s := range []struct {
		name         string
		names, sni   []string
		http, stream string
	}{
		{"short names", []string{"a.test", hostOf(46)}, nil, "", ""},
		{"long name", []string{"a.test", hostOf(47)}, nil, "512", ""},
		{"longest name", []string{hostOf(253), "a.test"}, nil, "512", ""},
		{"long wildcard", []string{"*." + hostOf(200)}, nil, "512", ""},
		{"long name gone", []string{"a.test"}, nil, "", ""},
		{"long regex", []string{"~^" + strings.Repeat("a", 30) + "$"}, nil, "", ""},
		{"short passthrough", []string{"a.test"}, []string{"b.test", hostOf(46)}, "", ""},
		{"long passthrough", []string{"a.test"}, []string{"b.test", hostOf(47)}, "", "512"},
		{"both long", []string{hostOf(60)}, []string{"*." + hostOf(251)}, "512", "512"},
		{"passthrough gone", []string{hostOf(60)}, nil, "512", ""},
		{"long passthrough at once", []string{"a.test"}, []string{hostOf(253)}, "", "512"},
		{"all short", []string{"a.test"}, []string{"b.test"}, "", ""},
	} {
		r.names, r.sni = s.names, s.sni
		r.apply(s.name)
		r.settle(s.name, s.http, s.stream)
	}
}

func TestLongNamesKeepOwnSizes(t *testing.T) {
	const tokens = "server_tokens off;"
	r := newNameRig(t)
	names := func(step string, http, stream int, wantHTTP, wantStream string) {
		t.Helper()
		r.names, r.sni = []string{hostOf(http)}, []string{hostOf(stream)}
		r.apply(step)
		r.settle(step, wantHTTP, wantStream)
	}
	names("long names", 60, 60, "512", "512")
	r.edit("own sizes", tokens, tokens+"\n    "+serverNamesSize+" 128;")
	r.edit("own sizes", "stream {\n", "stream {\n    "+sniNamesSize+" 128;\n")
	r.settle("own sizes", "128", "128")
	names("short names", 20, 20, "128", "128")
	names("long names again", 100, 100, "128", "128")
	r.edit("own sizes gone", "\n    "+serverNamesSize+" 128;", "")
	r.edit("own sizes gone", "    "+sniNamesSize+" 128;\n", "")
	r.settle("own sizes gone", "512", "512")
	names("short at the end", 20, 20, "", "")
}

func TestLongNamesGiveWayToSiteFiles(t *testing.T) {
	const tokens = "server_tokens off;"
	r := newNameRig(t)
	r.names = []string{hostOf(60)}
	for _, s := range []struct{ name, extra, http string }{
		{"no own size", "", "512"},
		{"own size in the site file", serverNamesSize + " 128;\n", ""},
		{"own size after another directive", "map $uri $x { default 1; } " + serverNamesSize + " 128;\n", ""},
		{"only a comment", "# " + serverNamesSize + " 128;\n", "512"},
		{"own size back", serverNamesSize + " 256;\n", ""},
		{"gone", "", "512"},
	} {
		r.extra = s.extra
		r.apply(s.name)
		r.settle(s.name, s.http, "")
	}
	r.extra = "include /srv/sites/shared/http.conf;\n"
	r.apply("included file")
	if got := nginxconf.Find(httpBlock(r.live(ConfFile)), serverNamesSize); got != nil {
		t.Fatal("a file the site includes may set the size already")
	}
	r.extra = ""
	r.apply("include gone")
	r.settle("include gone", "512", "")
	r.edit("include in the main file", tokens, tokens+"\n    include /srv/sites/shared/http.conf;")
	if got := nginxconf.Find(httpBlock(r.live(ConfFile)), serverNamesSize); got != nil {
		t.Fatal("a file the main configuration includes may set the size already")
	}
}

func TestLongNamesInTheMainFile(t *testing.T) {
	r := newNameRig(t)
	r.names, r.sni = []string{hostOf(60)}, []string{"b.test"}
	r.apply("long site")
	r.edit("own server", "    server_tokens off;\n", "    server_tokens off;\n    server {\n        listen 8081;\n        server_name "+hostOf(70)+";\n    }\n")
	r.edit("own map", "stream {\n", "stream {\n    map $remote_addr $own {\n        default 0;\n    }\n")
	r.settle("own server and map", "512", "")
	r.names = []string{"a.test"}
	r.apply("long site gone")
	r.settle("long site gone", "512", "")
	r.sni = []string{hostOf(60)}
	r.apply("long passthrough under an own map")
	r.settle("long passthrough under an own map", "512", "512")
}

func TestLongNamesAfterRestore(t *testing.T) {
	r := newNameRig(t)
	short := r.m.CurrentVersion()
	r.names, r.sni = []string{hostOf(60)}, []string{hostOf(70)}
	r.apply("long names")
	r.settle("long names", "512", "512")
	long := r.m.CurrentVersion()
	restore := func(step, version, http, stream string) {
		t.Helper()
		if _, err := r.m.RestoreConf(t.Context(), version, Meta{Actor: "test"}, false); err != nil {
			t.Fatal(step, err)
		}
		r.settle(step, http, stream)
	}
	r.edit("another edit", "server_tokens off;", "server_tokens on;")
	restore("version before the long names", short, "512", "512")
	r.names, r.sni = []string{"a.test"}, nil
	r.apply("short names")
	r.settle("short names", "", "")
	restore("version with the long names", long, "", "")
}
