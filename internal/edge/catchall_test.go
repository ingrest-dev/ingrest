package edge

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"pgregory.net/rapid"
)

var httpsDefaultListen = regexp.MustCompile(`(?m)^[ \t]*listen (\S*443|unix:\S*/https\.sock) ssl default_server[^;]*;\n`)

type checkT interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

const (
	handLine         = "    merge_slashes off;\n"
	ownDefaultServer = "    server {\n        listen 8080 default_server;\n        return 444;\n    }\n"
)

func (r *applyRig) use(t checkT, b Bundle) {
	t.Helper()
	r.m.SetSource(func(context.Context) (Bundle, []byte, error) { return b, []byte(`[]`), nil })
	if _, err := r.m.Apply(context.Background(), b, Meta{Actor: "t"}, nil); err != nil {
		t.Fatal(err)
	}
}

func (r *applyRig) stored(t checkT) mainFile {
	t.Helper()
	var f mainFile
	if err := r.m.load(context.Background(), confKey, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func (r *applyRig) store(t checkT, f mainFile) {
	t.Helper()
	if err := r.m.save(context.Background(), confKey, f); err != nil {
		t.Fatal(err)
	}
}

func (r *applyRig) checkMain(t checkT, b Bundle, hand string) {
	t.Helper()
	ctx := context.Background()
	c, err := r.m.Conf(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Drift) != 0 {
		t.Fatalf("drift %v\n%s", c.Drift, c.Content)
	}
	s, err := r.m.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := r.m.renderConf(s, b)
	if err != nil {
		t.Fatal(err)
	}
	f := r.stored(t)
	if f.Base != rendered {
		t.Fatalf("base is not the render of the settings:\n%s", DiffFiles(map[string][]byte{"base": []byte(f.Base)}, map[string][]byte{"base": []byte(rendered)}))
	}
	conf := f.Conf
	if hand != "" {
		if strings.Count(conf, hand) != 1 {
			t.Fatalf("hand edit %q lost:\n%s", hand, conf)
		}
		conf = strings.Replace(conf, hand, "", 1)
	}
	if want := nginxconf.StripMarkers(f.Base); !nginxconf.Same(conf, want) {
		t.Fatalf("file drifted from the template:\n%s", DiffFiles(map[string][]byte{"conf": []byte(want)}, map[string][]byte{"conf": []byte(conf)}))
	}
	listens := httpsDefaultListen.FindAllString(f.Conf, -1)
	if len(listens) == 0 || slices.ContainsFunc(listens, func(l string) bool { return strings.Contains(l, "https.sock") != b.SNI }) {
		t.Fatalf("https default server listens %q with sni %v", listens, b.SNI)
	}
}

func breakDefaultListens(conf string) string {
	return httpsDefaultListen.ReplaceAllString(conf, "")
}

func withListen(conf, listen string) string {
	return strings.Replace(conf, "    server {\n        server_name _;\n", "    server {\n        "+listen+"\n        server_name _;\n", 1)
}

func TestCatchAllListensComeBackAtStart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sni    bool
		mutate func(f mainFile, sock string) string
	}{
		{"lost on 443", false, func(f mainFile, _ string) string { return breakDefaultListens(f.Conf) }},
		{"lost on the SNI socket", true, func(f mainFile, _ string) string { return breakDefaultListens(f.Conf) }},
		{"SNI socket left behind", false, func(f mainFile, sock string) string {
			return withListen(breakDefaultListens(f.Conf), "listen unix:"+sock+" ssl default_server proxy_protocol;")
		}},
		{"443 kept in SNI mode", true, func(f mainFile, _ string) string {
			return withListen(breakDefaultListens(f.Conf), "listen 443 ssl default_server;")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newApplyRig(t)
			b := bundleOf("server {\n}\n")
			b.SNI = tc.sni
			r.use(t, b)
			f := r.stored(t)
			broken := tc.mutate(f, r.m.paths.Listen+"/https.sock")
			if broken == f.Conf {
				t.Fatal("fixture did not change the file")
			}
			r.store(t, mainFile{Conf: broken, Base: f.Base})
			if err := r.m.UpgradeStored(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.checkMain(t, b, "")
		})
	}
}

func TestRollbackToBrokenVersionRestoresListens(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	b := bundleOf("server {\n}\n")
	r.use(t, b)
	f := r.stored(t)
	r.store(t, mainFile{Conf: breakDefaultListens(f.Conf), Base: f.Base})
	b = bundleOf("server {\n    listen 81;\n}\n")
	r.use(t, b)
	broken := r.m.CurrentVersion()
	files, err := r.m.versionFiles(ctx, broken)
	if err != nil {
		t.Fatal(err)
	}
	if httpsDefaultListen.Match(files[ConfFile]) {
		t.Fatal("fixture version still has the listens")
	}
	delete(files, ConfBaseFile)
	raw, err := encodeFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.m.st.Q.SetConfigVersionFiles(ctx, db.SetConfigVersionFilesParams{ID: broken, Files: raw, Hash: hashFiles(files)}); err != nil {
		t.Fatal(err)
	}
	if err := r.m.UpgradeStored(ctx); err != nil {
		t.Fatal(err)
	}
	r.checkMain(t, b, "")
	for _, sni := range []bool{true, false} {
		b.SNI = sni
		r.use(t, b)
		if _, err := r.m.RestoreConf(ctx, broken, Meta{Actor: "t"}, true); err != nil {
			t.Fatalf("dry run, sni %v: %v", sni, err)
		}
		if _, err := r.m.RestoreConf(ctx, broken, Meta{Actor: "t"}, false); err != nil {
			t.Fatalf("sni %v: %v", sni, err)
		}
		r.checkMain(t, b, "")
	}
}

func TestRestorePreviewUsesGivenSource(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	sni := bundleOf("server {\n}\n")
	sni.SNI = true
	r.use(t, sni)
	with := r.m.CurrentVersion()
	plain := bundleOf("server {\n    listen 81;\n}\n")
	r.use(t, plain)
	tun, err := r.m.Tuning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tun.KeepaliveTimeout = 33
	if _, err := r.m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	before := r.stored(t)
	dry, err := r.m.RestoreConf(WithPreview(ctx, func(context.Context) (Bundle, []byte, error) { return sni, nil, nil }), with, Meta{Actor: "t"}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+        listen unix:" + r.m.paths.Listen + "/https.sock ssl default_server proxy_protocol;", "-    keepalive_timeout 33;", "+    keepalive_timeout 65;"} {
		if !strings.Contains(dry.Diff, want) {
			t.Fatalf("preview lacks %q:\n%s", want, dry.Diff)
		}
	}
	if r.stored(t) != before {
		t.Fatal("preview changed the stored file")
	}
	if _, err := r.m.RestoreConf(WithPreview(ctx, func(context.Context) (Bundle, []byte, error) { return sni, nil, nil }), with, Meta{Actor: "t"}, false); err == nil {
		t.Fatal("a preview bundle was applied")
	}
	r.checkMain(t, plain, "")
}

func TestSNISwitchDropsHandTunedPortListen(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	b := bundleOf("server {\n}\n")
	r.use(t, b)
	c, err := r.m.Conf(ctx)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(c.Content, "listen 443 ssl default_server reuseport;", "listen 443 ssl default_server backlog=1024;", 1)
	if edited == c.Content {
		t.Fatal("fixture lacks the 443 listen")
	}
	if _, err := r.m.SetConf(ctx, edited, c.Base, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	b.SNI = true
	r.use(t, b)
	f := r.stored(t)
	if listens := httpsDefaultListen.FindAllString(f.Conf, -1); len(listens) != 1 || !strings.Contains(listens[0], "https.sock") {
		t.Fatalf("catch-all listens in SNI mode: %q", listens)
	}
	r.checkMain(t, b, "")
}

func TestAdoptedSettingsFollowLaterChanges(t *testing.T) {
	r := newApplyRig(t)
	ctx := t.Context()
	r.use(t, bundleOf("server {\n}\n"))
	with := r.m.CurrentVersion()
	if _, _, err := r.m.UpdateSettings(ctx, func(s *Settings) {
		s.Modules = slices.DeleteFunc(slices.Clone(s.Modules), func(m string) bool { return m == "brotli" })
	}, Meta{Actor: "t"}); err != nil {
		t.Fatal(err)
	}
	adopted, notes, err := r.m.AdoptVersion(ctx, with)
	if err != nil || len(notes) != 0 {
		t.Fatalf("adopt: %v %v", notes, err)
	}
	tun, err := r.m.Tuning(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tun.Compression.GzipLevel = 7
	tun.KeepaliveTimeout = 30
	if _, err := r.m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	if err := r.m.st.Tx(ctx, func(q *db.Queries) error { return r.m.SaveAdopted(adopted, q) }); err != nil {
		t.Fatal(err)
	}
	s, err := r.m.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.Modules, "brotli") || s.Tuning.Compression.GzipLevel != 7 || s.Tuning.KeepaliveTimeout != DefaultTuning().KeepaliveTimeout {
		t.Fatalf("saved %v %+v", s.Modules, s.Tuning)
	}
}

type mainMachine struct {
	r    *applyRig
	b    Bundle
	n    int
	hand string
	text string
	seen map[string]seenState
}

type seenState struct {
	s Settings
	b Bundle
}

func (m *mainMachine) remember(t checkT) {
	s, err := m.r.m.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.seen[m.r.m.CurrentVersion()] = seenState{s: s, b: m.b}
}

func (m *mainMachine) apply(t *rapid.T) {
	m.n++
	m.b.Files = map[string][]byte{"http.d/a.conf": fmt.Appendf(nil, "server {\n    listen %d;\n}\n", 8000+m.n)}
	m.r.use(t, m.b)
}

func (m *mainMachine) tune(t *rapid.T, fn func(*EdgeTuning)) {
	tun, err := m.r.m.Tuning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fn(&tun)
	if _, err := m.r.m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, false); errors.Is(err, ErrInvalid) {
		t.Skip(err.Error())
	} else if err != nil {
		t.Fatal(err)
	}
}

func (m *mainMachine) actions() map[string]func(*rapid.T) {
	return map[string]func(*rapid.T){
		"sni": func(t *rapid.T) {
			m.b.SNI = !m.b.SNI
			m.apply(t)
		},
		"http3Site": func(t *rapid.T) {
			tun, err := m.r.m.Tuning(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(m.b.QUIC) == 0 && !tun.QUIC {
				t.Skip("HTTP/3 is off on the web server")
			}
			if len(m.b.QUIC) == 0 {
				m.b.QUIC, m.b.HTTP3 = []string{"a"}, []string{"a"}
			} else {
				m.b.QUIC, m.b.HTTP3 = nil, nil
			}
			m.apply(t)
		},
		"ja4": func(t *rapid.T) {
			m.b.JA4 = !m.b.JA4
			m.apply(t)
		},
		"quic": func(t *rapid.T) {
			m.tune(t, func(tun *EdgeTuning) { tun.QUIC = !tun.QUIC })
		},
		"ipv6": func(t *rapid.T) {
			v := rapid.SampledFrom([]string{"", "on", "off"}).Draw(t, "ipv6")
			m.tune(t, func(tun *EdgeTuning) { tun.IPv6 = v })
		},
		"reuseport": func(t *rapid.T) {
			m.tune(t, func(tun *EdgeTuning) { tun.Reuseport = !tun.Reuseport })
		},
		"defaultServer": func(t *rapid.T) {
			v := rapid.SampledFrom([]string{DefaultReject, DefaultClose, DefaultStub}).Draw(t, "mode")
			m.tune(t, func(tun *EdgeTuning) { tun.DefaultServer = v })
		},
		"resolver": func(t *rapid.T) {
			var servers []string
			if rapid.Bool().Draw(t, "set") {
				servers = []string{"10.0.0.53"}
			}
			if _, err := m.r.m.SetResolver(t.Context(), servers, Meta{Actor: "t"}, false); err != nil {
				t.Fatal(err)
			}
		},
		"rollback": func(t *rapid.T) {
			rows, err := m.r.m.Versions(t.Context(), "", 50)
			if err != nil {
				t.Fatal(err)
			}
			last := slices.IndexFunc(rows, func(r db.ListConfigVersionsRow) bool { return r.ID == m.hand })
			if last < 1 {
				t.Skip("no older version with the hand edit")
			}
			id := rows[rapid.IntRange(1, last).Draw(t, "version")].ID
			if _, err := m.r.m.RestoreConf(t.Context(), id, Meta{Actor: "t"}, true); err != nil {
				t.Fatalf("dry run %s: %v", id, err)
			}
			if _, err := m.r.m.RestoreConf(t.Context(), id, Meta{Actor: "t"}, false); err != nil {
				t.Fatalf("restore %s: %v", id, err)
			}
			got, err := m.r.m.Settings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			was := m.seen[id]
			tun := got.tuning()
			tun.QUIC = was.s.tuning().QUIC
			got.setTuning(tun)
			have, err := m.r.m.renderConf(got, was.b)
			if err != nil {
				t.Fatal(err)
			}
			want, err := m.r.m.renderConf(was.s, was.b)
			if err != nil {
				t.Fatal(err)
			}
			if have != want {
				t.Fatalf("restore %s with sni %v did not bring its settings back:\n%s", id, m.b.SNI, DiffFiles(map[string][]byte{"edge.conf": []byte(want)}, map[string][]byte{"edge.conf": []byte(have)}))
			}
		},
		"restart": func(t *rapid.T) {
			before := m.r.stored(t)
			if err := m.r.m.UpgradeStored(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := m.r.stored(t); after != before {
				t.Fatalf("restart rewrote the file:\n%s\n---\n%s", before.Conf, after.Conf)
			}
		},
		"": func(t *rapid.T) {
			m.r.checkMain(t, m.b, m.text)
			m.remember(t)
		},
	}
}

func TestMainConfRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := newApplyRig(t)
		m := &mainMachine{r: r, b: bundleOf("server {\n}\n"), seen: map[string]seenState{}, text: handLine}
		if rapid.Bool().Draw(rt, "own default server") {
			m.text += ownDefaultServer
		}
		m.apply(rt)
		c, err := r.m.Conf(rt.Context())
		if err != nil {
			rt.Fatal(err)
		}
		if _, err := r.m.SetConf(rt.Context(), strings.Replace(c.Content, "http {\n", "http {\n"+m.text, 1), c.Base, Meta{Actor: "t"}, false, false); err != nil {
			rt.Fatal(err)
		}
		m.hand = r.m.CurrentVersion()
		m.remember(rt)
		rt.Repeat(m.actions())
	})
}

func TestCatchAllRepairKeepsMatchingListen(t *testing.T) {
	ref := "http {\n    server {\n        listen unix:/run/x/https.sock ssl default_server proxy_protocol;\n        server_name _;\n    }\n}\n"
	tuned := "listen unix:/run/x/https.sock ssl default_server proxy_protocol backlog=100;"
	for _, order := range [][]string{{tuned, "listen 443 ssl default_server;"}, {"listen 443 ssl default_server;", tuned}} {
		text := "http {\n    server {\n        " + strings.Join(order, "\n        ") + "\n        server_name _;\n    }\n}\n"
		want := "http {\n    server {\n        " + tuned + "\n        server_name _;\n    }\n}\n"
		if got := restoreCatchAllListens(text, ref); got != want {
			t.Fatalf("order %q:\n%s", order, got)
		}
	}
}
