package sites

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (c *confScene) setQUIC(on bool) error {
	c.t.Helper()
	tun, err := c.svc.edge.Tuning(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	tun.QUIC = on
	_, err = c.svc.edge.SetTuning(c.ctx, tun, edge.Meta{Actor: "test"}, false, false)
	return err
}

func (c *confScene) quicState(step string, wantAllowed bool, wantSites ...string) {
	c.t.Helper()
	tun, err := c.svc.edge.Tuning(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if tun.QUIC != wantAllowed {
		c.t.Fatalf("%s: quic setting %v, want %v", step, tun.QUIC, wantAllowed)
	}
	got, err := c.svc.HTTP3Sites(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if !slices.Equal(got, wantSites) {
		c.t.Fatalf("%s: sites with HTTP/3 %v, want %v", step, got, wantSites)
	}
	b, _, err := c.svc.Source(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if !slices.Equal(b.QUIC, wantSites) {
		c.t.Fatalf("%s: bundle QUIC %v, want %v", step, b.QUIC, wantSites)
	}
	for name, data := range b.Files {
		if !strings.HasPrefix(name, "http.d/") {
			continue
		}
		site := strings.TrimSuffix(strings.TrimPrefix(name, "http.d/"), ".conf")
		on := slices.Contains(wantSites, site)
		for _, line := range []string{"443 quic", "http3 on;", "Alt-Svc"} {
			if strings.Contains(string(data), line) != on {
				c.t.Fatalf("%s: %s has %q = %v, want %v:\n%s", step, name, line, !on, on, data)
			}
		}
	}
	conf, err := c.svc.edge.Conf(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if strings.Contains(conf.Content, "quic") != (len(wantSites) > 0) {
		c.t.Fatalf("%s: main conf QUIC listen must follow the HTTP/3 sites %v:\n%s", step, wantSites, conf.Content)
	}
}

func TestQUICSettingSequence(t *testing.T) {
	c := newScene(t)
	if err := c.setQUIC(false); err != nil {
		t.Fatal(err)
	}
	c.quicState("default off", false)

	site := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"web.example.com"}, TLS: &TLS{Certificate: testCert, HTTP3: true}}}
	if _, err := c.svc.Create(c.ctx, site, sudoOpts); fieldOf(err) != "spec.tls.http3" {
		t.Fatalf("HTTP/3 with QUIC off: %v", err)
	}
	site.Spec.TLS.HTTP3 = false
	id := c.create(site)
	c.quicState("site without HTTP/3", false)
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.TLS.HTTP3 = true }); fieldOf(err) != "spec.tls.http3" {
		t.Fatalf("turn HTTP/3 on with QUIC off: %v", err)
	}
	c.quicState("refused HTTP/3", false)

	if err := c.setQUIC(true); err != nil {
		t.Fatal(err)
	}
	c.quicState("QUIC allowed, no site uses it", true)
	c.mustUpdate(id, func(s *Site) { s.Spec.TLS.HTTP3 = true })
	c.quicState("HTTP/3 on", true, "web")

	if err := c.setQUIC(false); !errors.Is(err, edge.ErrInvalid) || !strings.Contains(err.Error(), "web") {
		t.Fatalf("QUIC off while a site uses HTTP/3: %v", err)
	}
	c.quicState("refused QUIC off", true, "web")

	c.mustUpdate(id, func(s *Site) { s.Enabled = false })
	c.quicState("site disabled", true)
	if err := c.setQUIC(false); !errors.Is(err, edge.ErrInvalid) || !strings.Contains(err.Error(), "web") {
		t.Fatalf("QUIC off while a disabled site keeps HTTP/3: %v", err)
	}
	c.quicState("refused QUIC off for a disabled site", true)
	c.mustUpdate(id, func(s *Site) { s.Enabled = true })
	c.quicState("site enabled again", true, "web")

	c.mustUpdate(id, func(s *Site) { s.Spec.TLS.HTTP3 = false })
	c.quicState("HTTP/3 off", true)
	if err := c.setQUIC(false); err != nil {
		t.Fatal(err)
	}
	c.quicState("QUIC off", false)
}

func TestQUICAllowedForOldInstalls(t *testing.T) {
	c := newScene(t)
	site := Site{Name: "old", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"old.example.com"}, TLS: &TLS{Certificate: testCert, HTTP3: true}}}
	c.create(site)
	raw, err := c.svc.st.Q.GetSetting(c.ctx, "edge.settings")
	if err != nil || !strings.Contains(raw, `"quic":true`) {
		t.Fatalf("fixture: %v %s", err, raw)
	}
	old := strings.Replace(raw, `"quic":true`, `"quic":false`, 1)
	if err := c.svc.st.Q.SetSetting(c.ctx, db.SetSettingParams{Key: "edge.settings", Value: old}); err != nil {
		t.Fatal(err)
	}
	tun, _ := c.svc.edge.Tuning(c.ctx)
	if tun.QUIC {
		t.Fatal("fixture: the old settings must not allow QUIC")
	}
	for range 2 {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		c.quicState("after start", true, "old")
	}
}

func fieldOf(err error) string {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestQUICOffDuringASiteChange(t *testing.T) {
	c := newScene(t)
	if err := c.setQUIC(true); err != nil {
		t.Fatal(err)
	}
	site := Site{Name: "web", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"web.example.com"}, TLS: &TLS{Certificate: testCert}}}
	id := c.create(site)
	c.quicState("created", true)
	race := false
	c.svc.SetGuard(func(context.Context) (Guard, error) {
		if race {
			race = false
			if err := c.setQUIC(false); err != nil {
				t.Fatalf("QUIC off before the site is saved: %v", err)
			}
		}
		return nil, nil
	})
	race = true
	versions := func() int {
		var n int
		if err := c.svc.st.DB.QueryRowContext(c.ctx, `SELECT count(*) FROM config_versions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var before, current int
	c.svc.SetGuard(func(context.Context) (Guard, error) {
		if race {
			race = false
			if err := c.setQUIC(false); err != nil {
				t.Fatalf("QUIC off before the site is saved: %v", err)
			}
			before = versions()
		}
		return nil, nil
	})
	if err := c.update(id, plainOpts, func(s *Site) { s.Spec.TLS.HTTP3 = true }); fieldOf(err) != "spec.tls.http3" {
		t.Fatalf("HTTP/3 applied after QUIC went off: %v", err)
	}
	if current = versions(); current != before {
		t.Fatalf("a refused change recorded %d versions", current-before)
	}
	c.quicState("QUIC went off mid change", false)
	if cur, err := c.svc.Get(c.ctx, id); err != nil || cur.Spec.TLS.HTTP3 {
		t.Fatalf("site kept HTTP/3: %+v %v", cur, err)
	}
	if err := c.setQUIC(true); err != nil {
		t.Fatal(err)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.TLS.HTTP3 = true })
	c.quicState("HTTP/3 on", true, "web")
}
