package sites

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const legacy = "SERVER_SOFTWARE legacy;"

func TestUpgradeServerSoftwareReplay(t *testing.T) {
	c := newScene(t)
	php := proxySite("app", "example.com")
	php.Spec.Upstreams = append(php.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	php.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
	id := c.create(php)
	const hand = "    # mine\n    gzip_vary on;\n"
	cfg := c.config(id)
	if _, err := c.svc.SetConf(c.ctx, id, strings.Replace(cfg.Content, "    server_name example.com;\n", "    server_name example.com;\n"+hand, 1), sudoOpts); err != nil {
		t.Fatal(err)
	}

	check := func(step string) {
		t.Helper()
		files, err := c.svc.loadFiles(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		f := files[id]
		for name, text := range map[string]string{"conf": f.Conf, "base": f.Base, "gen_from": f.GenFrom} {
			if strings.Contains(text, legacy) {
				t.Fatalf("%s: %s keeps the old value", step, name)
			}
		}
		cfg := c.config(id)
		if !strings.Contains(cfg.Content, hand) {
			t.Fatalf("%s: hand edit lost:\n%s", step, cfg.Content)
		}
		if !strings.Contains(cfg.Content, "fastcgi_param SERVER_SOFTWARE nginx;") {
			t.Fatalf("%s: no SERVER_SOFTWARE nginx:\n%s", step, cfg.Content)
		}
		if cfg.GeneratorUpdate || len(cfg.Drift) != 0 {
			t.Fatalf("%s: generator update %v drift %v", step, cfg.GeneratorUpdate, cfg.Drift)
		}
	}
	check("created")

	if _, err := c.svc.st.DB.ExecContext(c.ctx, `UPDATE site_files SET
		conf = replace(conf, 'SERVER_SOFTWARE nginx;', ?1),
		base = replace(base, 'SERVER_SOFTWARE nginx;', ?1)`, legacy); err != nil {
		t.Fatal(err)
	}
	if f, _ := c.svc.loadFiles(c.ctx); !strings.Contains(f[id].Conf, legacy) {
		t.Fatal("legacy fixture not stored")
	}
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("rebased")
	if err := c.svc.Rebase(c.ctx); err != nil {
		t.Fatal(err)
	}
	check("rebased twice")
	c.mustUpdate(id, func(s *Site) { s.Spec.Headers = []Header{{Name: "X-A", Value: "1"}} })
	check("updated")
}

func TestUpgradeServerSoftwareKeepsOwnValue(t *testing.T) {
	gen := "    fastcgi_param SERVER_SOFTWARE legacy;\n"
	for _, tc := range []struct{ name, conf, base, want string }{
		{"generated value", gen, gen, "    fastcgi_param SERVER_SOFTWARE nginx;\n"},
		{"own value", "    fastcgi_param SERVER_SOFTWARE Apache;\n", gen, "    fastcgi_param SERVER_SOFTWARE Apache;\n"},
		{"own nginx-like value", "    fastcgi_param SERVER_SOFTWARE nginx-1.29;\n", gen, "    fastcgi_param SERVER_SOFTWARE nginx-1.29;\n"},
		{"already upgraded", "    fastcgi_param SERVER_SOFTWARE Apache;\n", "    fastcgi_param SERVER_SOFTWARE nginx;\n", "    fastcgi_param SERVER_SOFTWARE Apache;\n"},
	} {
		got := upgradeFile(db.SiteFile{Conf: tc.conf, Base: tc.base, Gen: "gen-1", GenFrom: tc.base})
		if got.Conf != tc.want {
			t.Errorf("%s: conf %q, want %q", tc.name, got.Conf, tc.want)
		}
		if strings.Contains(got.Base, "legacy") || strings.Contains(got.GenFrom, "legacy") || got.Gen != "gen-1" {
			t.Errorf("%s: base or gen_from keeps the old value, gen %q", tc.name, got.Gen)
		}
	}
}
