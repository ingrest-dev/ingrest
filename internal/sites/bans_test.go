package sites

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func dropBanLines(text string) string {
	for _, l := range edge.BanLines {
		text = strings.ReplaceAll(text, "    "+l+"\n", "")
	}
	return text
}

func TestBanScope(t *testing.T) {
	cf := BanScope(&RealIP{Source: "cloudflare"})
	if len(cf) != 32 || cf != BanScope(&RealIP{Source: "cloudflare", Header: "cf-connecting-ip"}) {
		t.Fatalf("the Cloudflare header must give one 128-bit scope: %q", cf)
	}
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"} {
		if got := BanScope(&RealIP{Source: "cloudflare", Header: h}); got != "" {
			t.Fatalf("%s passes through Cloudflare from visitors, scope %q", h, got)
		}
	}
	a := BanScope(&RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8", "192.0.2.1"}})
	for _, same := range [][]string{{"192.0.2.1", "10.0.0.0/8"}, {"192.0.2.1/32", "10.0.0.0/8"}, {"10.0.0.0/8", "192.0.2.1", "192.0.2.1/32"}} {
		if a != BanScope(&RealIP{Source: "custom", Ranges: same, Header: "x-forwarded-for"}) {
			t.Fatalf("%v must give the scope of the same trust", same)
		}
	}
	if BanScope(&RealIP{Source: "custom", Ranges: []string{"2001:DB8::/32"}}) != BanScope(&RealIP{Source: "custom", Ranges: []string{"2001:db8::/32"}}) {
		t.Fatal("address case must not split a scope")
	}
	if a == BanScope(&RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8"}}) || a == cf || BanScope(nil) != "" {
		t.Fatal("different ranges must give different scopes")
	}
	if a == BanScope(&RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8", "192.0.2.1"}, Header: "X-Real-IP"}) {
		t.Fatal("another header is another trust source")
	}
}

func TestBanGuardOnEveryServer(t *testing.T) {
	c := newScene(t)
	plain := c.create(proxySite("plain", "plain.example.com"))
	proxied := proxySite("landing", "landing.example.com")
	proxied.Spec.RealIP = &RealIP{Source: "cloudflare"}
	id := c.create(proxied)
	for _, sid := range []string{plain, id} {
		conf := c.file(sid).Conf
		i, j := strings.Index(conf, "set $shield "), strings.Index(conf, edge.BanLines[0])
		if i < 0 || j < i || !strings.Contains(conf, edge.BanLines[1]) {
			t.Fatalf("ban guard must follow set $shield:\n%s", conf)
		}
	}
	common := c.disk("00-ingrest")
	scope := BanScope(proxied.Spec.RealIP)
	if !strings.Contains(common, "map $ingrest_site "+edge.BanScopeVar+" {") || !strings.Contains(common, `"landing" `+scope+";") || strings.Contains(common, `"plain" `) {
		t.Fatalf("scope map:\n%s", common)
	}
}

func TestBanGuardUpgrade(t *testing.T) {
	c := newScene(t)
	site := proxySite("app", "example.com")
	site.Spec.TLS = &TLS{Certificate: testCert}
	site.Spec.RealIP = &RealIP{Source: "cloudflare"}
	id := c.create(site)
	c.hand(id, "    set $ingrest_site app;\n", "    set $ingrest_site app;\n"+handEdit)
	cur := c.file(id)
	old := db.UpsertSiteFileParams{SiteID: id, Conf: dropBanLines(cur.Conf), Base: dropBanLines(cur.Base), Gen: cur.Gen, GenFrom: cur.GenFrom}
	if strings.Contains(old.Conf+old.Base, edge.BanVar) {
		t.Fatal("ban lines not dropped")
	}
	up := upgradeFile(db.SiteFile{SiteID: id, Conf: old.Conf, Base: old.Base, Gen: old.Gen, GenFrom: old.GenFrom})
	if up.Conf != cur.Conf || up.Base != cur.Base {
		t.Fatalf("upgrade differs from the render:\n--- want\n%s\n--- got\n%s", cur.Base, up.Base)
	}
	if again := upgradeFile(db.SiteFile{SiteID: id, Conf: up.Conf, Base: up.Base, Gen: up.Gen}); again.Conf != up.Conf || again.Base != up.Base {
		t.Fatal("second upgrade changed the file")
	}
	if removed := upgradeFile(db.SiteFile{SiteID: id, Conf: old.Conf, Base: up.Base, Gen: up.Gen}); removed.Conf != old.Conf {
		t.Fatal("hand-removed ban guard came back")
	}
	toOld := func(s string) string { return strings.ReplaceAll(s, edge.BanLines[1], edge.OldBanLines[0]) }
	if !strings.Contains(toOld(cur.Conf), edge.OldBanLines[0]) {
		t.Fatal("old guard line not planted")
	}
	if got := upgradeFile(db.SiteFile{SiteID: id, Conf: toOld(cur.Conf), Base: toOld(cur.Base), Gen: cur.Gen}); got.Conf != cur.Conf || got.Base != cur.Base {
		t.Fatalf("a guard that closed the proxy connection must answer 403:\n%s", got.Conf)
	}
	custom := db.SiteFile{Conf: old.Conf, Base: "# field: spec.custom\n" + old.Base, Gen: old.Gen}
	if got := upgradeFile(custom); got.Conf != custom.Conf {
		t.Fatal("custom file changed")
	}
	if err := c.svc.st.Q.UpsertSiteFile(c.ctx, old); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"start", "second start"} {
		if err := c.svc.Rebase(c.ctx); err != nil {
			t.Fatal(err)
		}
		c.checkHand(id, "app")
		if got := c.file(id); got.Conf != cur.Conf || got.GenFrom != "" {
			t.Fatalf("%s:\n%s", step, got.Conf)
		}
	}
}
