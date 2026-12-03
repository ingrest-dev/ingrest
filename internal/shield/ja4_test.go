package shield

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestFingerprintServerLines(t *testing.T) {
	custom := site("s4", "raw")
	custom.Spec.Custom = "server {}"
	stream := site("s5", "tcp")
	stream.Type = sites.TypeStream
	off := site("s6", "gone")
	off.Enabled = false
	cfg := Config{
		Sites:        map[string]string{"s1": ModeOn, "s2": ModeLog},
		Rules:        []ShieldRule{{ID: "r-env", Name: "env", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/.env"}}}}},
		Fingerprints: true,
	}
	g := NewGuard(cfg, Env{})
	if !g.Fingerprints() {
		t.Fatal("toggle not reported")
	}
	for _, s := range []sites.Site{site("s1", "shop"), site("s2", "blog"), site("s3", "docs")} {
		lines := g.Server(s)
		if len(lines) < 2 || lines[0] != ja4Line || !strings.HasPrefix(lines[1], "set $shield ") {
			t.Fatalf("%s: fingerprint must be set before $shield: %q", s.Name, lines)
		}
	}
	for _, s := range []sites.Site{custom, stream, off} {
		if slices.Contains(g.Server(s), ja4Line) {
			t.Fatalf("%s: unguardable site got the fingerprint line", s.Name)
		}
	}
	cfg.Fingerprints = false
	g = NewGuard(cfg, Env{})
	for _, s := range []sites.Site{site("s1", "shop"), site("s3", "docs")} {
		if slices.Contains(g.Server(s), ja4Line) {
			t.Fatalf("%s: fingerprint line while off", s.Name)
		}
	}
}

func TestFingerprintToggleSequence(t *testing.T) {
	svc, fs := newService(t, site("s1", "shop"), site("s2", "blog"))
	ctx := t.Context()
	if _, err := svc.SetSiteMode(ctx, Options{}, "s1", ModeOn); err != nil {
		t.Fatal(err)
	}
	last := func() string { return fs.applied[len(fs.applied)-1] }
	step := func(name string, on bool) {
		t.Helper()
		if _, err := svc.SetFingerprints(ctx, Options{}, on); err != nil {
			t.Fatal(name, err)
		}
		st, err := svc.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Fingerprints != on {
			t.Fatalf("%s: state %v, want %v", name, st.Fingerprints, on)
		}
		if got := strings.Count(last(), ja4Line); got != map[bool]int{true: 2, false: 0}[on] {
			t.Fatalf("%s: %d fingerprint lines\n%s", name, got, last())
		}
	}
	step("on", true)
	if _, err := svc.SetSiteMode(ctx, Options{}, "s1", ModeOff); err != nil {
		t.Fatal(err)
	}
	if strings.Count(last(), ja4Line) != 2 {
		t.Fatalf("site mode change dropped the fingerprint\n%s", last())
	}
	step("off", false)
	step("on again", true)
	res, err := svc.SetFingerprints(ctx, Options{DryRun: true}, false)
	if err != nil || !res.Changed {
		t.Fatalf("dry run: %+v %v", res, err)
	}
	if st, _ := svc.State(ctx); !st.Fingerprints {
		t.Fatal("dry run persisted")
	}
}

func TestFingerprintScenarioHandEdits(t *testing.T) {
	c := newScene(t)
	shop, blog := c.site("shop"), c.site("blog")
	if _, err := c.sh.SetSiteMode(c.ctx, ui, shop, ModeOn); err != nil {
		t.Fatal(err)
	}
	c.hand(blog, "server_name blog.example.com;", "server_name blog.example.com;\n    client_body_timeout 30s;")
	mainConf := func() string {
		b, err := os.ReadFile(filepath.Join(c.conf, "current", edge.ConfFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	check := func(step string, on bool) {
		t.Helper()
		for _, name := range []string{"shop", "blog"} {
			d := c.disk(name)
			ja4 := strings.Index(d, ja4Line)
			if (ja4 >= 0) != on {
				t.Fatalf("%s: %s fingerprint line present %v, want %v\n%s", step, name, ja4 >= 0, on, d)
			}
			if on && ja4 > strings.Index(d, "set $shield ") {
				t.Fatalf("%s: %s sets $shield before the fingerprint\n%s", step, name, d)
			}
		}
		if !strings.Contains(c.disk("blog"), "client_body_timeout 30s;") {
			t.Fatalf("%s: hand edit lost", step)
		}
		if strings.Contains(mainConf(), "ssl_client_hello_by_lua_block") != on {
			t.Fatalf("%s: hook in the main file does not follow the toggle", step)
		}
		if c.conflict(shop) || c.conflict(blog) {
			t.Fatalf("%s: conflict", step)
		}
	}
	check("before", false)
	for i, on := range []bool{true, false, true} {
		if _, err := c.sh.SetFingerprints(c.ctx, ui, on); err != nil {
			t.Fatal(i, err)
		}
		check(fmt.Sprintf("toggle %d", i), on)
	}
	if _, err := c.sh.SetSiteMode(c.ctx, ui, shop, ModeOff); err != nil {
		t.Fatal(err)
	}
	check("shop shield off", true)
	if _, err := c.sh.SetSiteMode(c.ctx, ui, shop, ModeOn); err != nil {
		t.Fatal(err)
	}
	rule := ShieldRule{Name: "libraries", Action: ActionBlock, Conditions: []ShieldCondition{{Field: "tls", Op: "in", Values: []string{"openssl"}}}}
	if _, err := c.sh.CreateRule(c.ctx, ui, rule); err != nil {
		t.Fatal(err)
	}
	family := func(step string, want bool) {
		t.Helper()
		g := c.guardFile()
		if strings.Contains(g, "map $sh_ja4 $sh_tls {") != want || strings.Contains(g, `"~^(openssl)$" 1;`) != want {
			t.Fatalf("%s: family map present %v, want %v\n%s", step, !want, want, g)
		}
	}
	family("tls rule", true)
	check("tls rule", true)
	if _, err := c.sh.SetFingerprints(c.ctx, ui, false); err != nil {
		t.Fatal(err)
	}
	family("off with tls rule", false)
	check("off with tls rule", false)
	if _, err := c.sh.SetFingerprints(c.ctx, ui, true); err != nil {
		t.Fatal(err)
	}
	family("on with tls rule", true)
	check("on with tls rule", true)
}
