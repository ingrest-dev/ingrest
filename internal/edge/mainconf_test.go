package edge

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func confFixture(t *testing.T) (*Manager, *EdgeConf) {
	t.Helper()
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	c, err := m.Conf(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Drift) != 0 || len(c.Extra) != 0 {
		t.Fatalf("fresh file has drift %v extra %v", c.Drift, c.Extra)
	}
	return m, c
}

func setConf(t *testing.T, m *Manager, text string) *EdgeConf {
	t.Helper()
	if _, err := m.SetConf(t.Context(), text, "", Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	c, err := m.Conf(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfReadsSettingsBack(t *testing.T) {
	m, c := confFixture(t)
	text := strings.NewReplacer(
		"worker_processes auto;", "worker_processes 3;",
		"worker_connections 16384;", "worker_connections 70000;\n    multi_accept on;",
		"worker_rlimit_nofile 65536;", "worker_rlimit_nofile 140000;",
		"keepalive_timeout 65;", "keepalive_timeout 20s;",
		"server_tokens off;", "server_tokens on;",
		"ingrest_ssl:10m", "ingrest_ssl:64m",
	).Replace(c.Content)
	after := setConf(t, m, text)
	tun, err := m.Tuning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if tun.Workers != 3 || tun.Connections != 70000 || tun.RlimitNofile != 140000 || tun.KeepaliveTimeout != 20 || !tun.ServerTokens || !tun.MultiAccept || tun.SSLSessionCache != 64 {
		t.Fatalf("%+v", tun)
	}
	if len(after.Drift) != 0 {
		t.Fatalf("drift %v", after.Drift)
	}
	if !strings.Contains(after.Content, "keepalive_timeout 20s;") {
		t.Fatal("file was rewritten")
	}
}

func TestConfFormEditKeepsHandEdits(t *testing.T) {
	m, c := confFixture(t)
	text := strings.Replace(c.Content, "    ssl_session_timeout 1d;", "    # mine\n    client_header_timeout 7s;\n    ssl_session_timeout 2d;", 1)
	after := setConf(t, m, text)
	if len(after.Extra) != 1 || after.Extra[0].Text != "client_header_timeout 7s" {
		t.Fatalf("extra %v", after.Extra)
	}
	tun, _ := m.Tuning(t.Context())
	tun.Connections = 20000
	if _, err := m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	got, err := m.Conf(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# mine", "client_header_timeout 7s;", "ssl_session_timeout 2d;", "worker_connections 20000;"} {
		if !strings.Contains(got.Content, want) {
			t.Fatalf("missing %q", want)
		}
	}
}

func TestConfUnreadableValueStaysInFile(t *testing.T) {
	m, c := confFixture(t)
	text := strings.Replace(c.Content, "keepalive_timeout 65;", "keepalive_timeout 65 60;", 1)
	after := setConf(t, m, text)
	if !slices.Contains(after.Drift, "tuning.keepalive_timeout") {
		t.Fatalf("drift %v", after.Drift)
	}
	tun, _ := m.Tuning(t.Context())
	if tun.KeepaliveTimeout != 65 {
		t.Fatal(tun.KeepaliveTimeout)
	}
	tun.KeepaliveTimeout = 30
	_, err := m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, false)
	var ce *ConflictError
	if !errors.As(err, &ce) || !slices.Contains(ce.Fields, "tuning.keepalive_timeout") {
		t.Fatalf("got %v", err)
	}
	if _, err := m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, true); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Conf(t.Context())
	if !strings.Contains(got.Content, "keepalive_timeout 30;") || len(got.Drift) != 0 {
		t.Fatalf("drift %v", got.Drift)
	}
}

func TestConfGuardsPanelDirectives(t *testing.T) {
	m, c := confFixture(t)
	for _, tc := range []struct{ name, from, to string }{
		{"pid", "pid ", "#pid "},
		{"lua path", "lua_package_path", "#lua_package_path"},
		{"sites include", "include /", "#include /"},
	} {
		text := strings.ReplaceAll(c.Content, tc.from, tc.to)
		if _, err := m.SetConf(t.Context(), text, "", Meta{Actor: "t"}, false, false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	if _, err := m.SetConf(t.Context(), strings.Replace(c.Content, "error.log notice;", "error.log warn;", 1), "", Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
}

func TestConfAddedServerDoesNotShiftPanelBlocks(t *testing.T) {
	m, c := confFixture(t)
	text := strings.Replace(c.Content, "    ssl_session_timeout 1d;", "    server {\n        listen 8081;\n    }\n    ssl_session_timeout 1d;", 1)
	after := setConf(t, m, text)
	if len(after.Drift) != 0 {
		t.Fatalf("drift %v", after.Drift)
	}
	tun, _ := m.Tuning(t.Context())
	tun.Reuseport = true
	if _, err := m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Conf(t.Context())
	if !strings.Contains(got.Content, "listen 80 default_server reuseport;") || !strings.Contains(got.Content, "listen 8081;") {
		t.Fatal(got.Content)
	}
}

func TestConfModulesFollowTheFile(t *testing.T) {
	m, c := confFixture(t)
	after := setConf(t, m, strings.ReplaceAll(strings.ReplaceAll(c.Content, "load_module modules/ngx_http_zstd_filter_module.so;\n", ""), "load_module modules/ngx_http_zstd_static_module.so;\n", ""))
	s, _ := m.Settings(t.Context())
	if slices.Contains(s.Modules, "zstd") || len(after.Drift) != 0 {
		t.Fatalf("%v %v", s.Modules, after.Drift)
	}
}

func TestConfGuardSeesInsideRemovedBlocks(t *testing.T) {
	m, c := confFixture(t)
	i := strings.Index(c.Content, "stream {")
	if _, err := m.SetConf(t.Context(), c.Content[:i], "", Meta{Actor: "t"}, false, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stream removed: %v", err)
	}
	if _, err := m.SetConf(t.Context(), regexpOff(c.Content), "", Meta{Actor: "t"}, false, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("access log off: %v", err)
	}
}

func regexpOff(conf string) string {
	var out []string
	done := false
	for l := range strings.SplitSeq(conf, "\n") {
		if !done && strings.Contains(l, "access.log ingrest") {
			l, done = "    access_log off;", true
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

func TestConfStaleEditorIsRefused(t *testing.T) {
	m, c := confFixture(t)
	tun, _ := m.Tuning(t.Context())
	tun.Workers = 4
	if _, err := m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(c.Content, "ssl_session_timeout 1d;", "ssl_session_timeout 2d;", 1)
	if _, err := m.SetConf(t.Context(), text, c.Base, Meta{Actor: "t"}, false, false); !errors.Is(err, ErrStale) {
		t.Fatalf("got %v", err)
	}
}

func TestConfConflictStopsResolverChange(t *testing.T) {
	m, _ := confFixture(t)
	if _, err := m.SetResolver(t.Context(), []string{"1.1.1.1"}, Meta{Actor: "t"}, false); err != nil {
		t.Fatal(err)
	}
	c, err := m.Conf(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(c.Content, "resolver 1.1.1.1 valid=", "resolver 1.1.1.1 ipv4=on valid=", 1)
	if got := setConf(t, m, text); !slices.Contains(got.Drift, "resolver") {
		t.Fatalf("drift %v", got.Drift)
	}
	_, err = m.SetResolver(t.Context(), []string{"8.8.8.8"}, Meta{Actor: "t"}, false)
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("got %v", err)
	}
}

func TestReuseportSequence(t *testing.T) {
	ctx := t.Context()
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	listens := func(step string, want bool) {
		t.Helper()
		tun, err := m.Tuning(ctx)
		if err != nil {
			t.Fatal(err)
		}
		c, err := m.Conf(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if tun.Reuseport != want || strings.Contains(c.Content, "listen 443 ssl default_server reuseport;") != want {
			t.Fatalf("%s: reuseport %v, want %v\n%s", step, tun.Reuseport, want, c.Content)
		}
		if tun.Connections != DefaultTuning().Connections && tun.Connections < 20000 {
			t.Fatalf("%s: other tuning lost: %+v", step, tun)
		}
	}
	listens("fresh install", true)
	tun, _ := m.Tuning(ctx)
	tun.Reuseport, tun.Connections = false, 20000
	if _, err := m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	listens("turned off by the owner", false)
	tun.Connections = 30000
	if _, err := m.SetTuning(ctx, tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	listens("after another change", false)
	if _, err := m.SetResolver(ctx, []string{"1.1.1.1"}, Meta{}, false); err != nil {
		t.Fatal(err)
	}
	listens("after a settings change elsewhere", false)
}

func TestConfGuardKeepsLogTargets(t *testing.T) {
	m, c := confFixture(t)
	for _, tc := range []struct{ name, from, to string }{
		{"stream format", "ingrest_stream buffer=32k flush=1s;", "combined buffer=32k flush=1s;"},
		{"stream off", "access_log " + filepath.Join(m.Paths().Logs, "stream.log") + " ingrest_stream buffer=32k flush=1s;", "access_log off;"},
		{"shared format", "/access.log ingrest buffer=32k flush=1s;", "/access.log combined buffer=32k flush=1s;"},
	} {
		if !strings.Contains(c.Content, tc.from) {
			t.Fatalf("%s: fixture lacks %q", tc.name, tc.from)
		}
		if _, err := m.SetConf(t.Context(), strings.Replace(c.Content, tc.from, tc.to, 1), "", Meta{Actor: "t"}, false, false); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	after := setConf(t, m, strings.ReplaceAll(c.Content, " buffer=32k flush=1s;", " buffer=32k flush=5s;"))
	if tun, _ := m.Tuning(t.Context()); tun.LogBuffer != LogBuffer5s || len(after.Drift) != 0 {
		t.Fatalf("buffer edit by hand: %q %v", tun.LogBuffer, after.Drift)
	}
	tun, _ := m.Tuning(t.Context())
	tun.LogBuffer = LogBufferOff
	if _, err := m.SetTuning(t.Context(), tun, Meta{Actor: "t"}, false, false); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Conf(t.Context())
	if !strings.Contains(got.Content, "stream.log ingrest_stream;") {
		t.Fatal(got.Content)
	}
}
