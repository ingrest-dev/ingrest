package sites

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

const kitchenSink = `[
 {"name":"app","type":"proxy","enabled":true,"spec":{
  "domains":["app.test","www.app.test"],"canonical":"app.test",
  "upstreams":[{"name":"app","servers":[{"address":"127.0.0.1:8080","weight":2},{"address":"127.0.0.1:8081","backup":true}],"balance":"least_conn","keepalive":16},
   {"name":"sticky","servers":[{"address":"127.0.0.1:9000"}],"sticky":true,"health":{"path":"/health","interval":5}},
   {"name":"php","servers":[{"address":"127.0.0.1:9001"}]}],
  "proxy":{"upstream":"app"},
  "tls":{"certificate":"app","hsts":true,"http3":true},
  "headers":[{"name":"X-Frame-Options","value":"DENY"}],
  "security_headers":["nosniff","csp"],
  "compression":true,"max_body_size":"20m",
  "real_ip":{"source":"custom","ranges":["10.0.0.0/8"]},
  "access":{"rules":[{"action":"deny","source":"10.99.0.0/16"}],"auth":true},
  "auth_users":[{"name":"admin","password":"$6$rounds=5000$abcdefgh$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],
  "logs":{"file":"json","error_level":"warn"},
  "cache":{"ttl":60,"status_header":true,"bypass_cookies":["session"]},
  "browser_cache":{"html":"no-cache","assets":"30d","immutable":true},
  "raw":"location = /robots.txt { return 200 \"User-agent: *\\n\"; }\nlocation /static/ {\n    root /x/sites/app/assets;\n    expires 7d;\n}\nlocation = /old {\n    return 301 https://app.test/new;\n}\nlocation /raw/ {\n    return 200 raw-ok;\n}",
  "locations":[
   {"path":"/api/","action":"proxy","upstream":"sticky","cache":{"ttl":5,"status_header":true},"read_timeout":30},
   {"path":"/live/","action":"proxy","upstream":"app","no_cache":true,"no_buffering":true},
   {"path":"/ext/","action":"proxy","upstream":"app","https":true,"host":"ext.test","strip_prefix":true},
   {"path":"\\.php$","match":"regex","action":"fastcgi","upstream":"php"},
   {"path":"/admin/","action":"inherit","access":{"auth":true}}]}},
 {"name":"docs","type":"static","enabled":true,"spec":{"domains":["docs.test"],"root":"dist","static":{"spa":true},"maintenance":true}},
 {"name":"old","type":"redirect","enabled":true,"spec":{"domains":["old.test"],"redirect":{"url":"https://app.test","preserve_path":true}}},
 {"name":"pg","type":"stream","enabled":true,"spec":{"upstreams":[{"name":"db","servers":[{"address":"127.0.0.1:5432"}]}],"stream":{"port":15432,"upstream":"db"}}},
 {"name":"git","type":"stream","enabled":true,"spec":{"domains":["git.test"],"upstreams":[{"name":"b","servers":[{"address":"10.0.0.2:443"}]}],"stream":{"passthrough":true,"upstream":"b","proxy_protocol":true}}}
]`

func TestRenderedConfigsParse(t *testing.T) {
	var list []Site
	if err := json.Unmarshal([]byte(kitchenSink), &list); err != nil {
		t.Fatal(err)
	}
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	for i := range list {
		if err := v.site(&list[i]); err != nil {
			t.Fatalf("%s: %v", list[i].Name, err)
		}
	}
	r := Renderer{Paths: testPaths("/x"), IPv6: true, Modules: []string{"brotli", "zstd"}, Certs: func(string) (string, string, bool) { return "/c.pem", "/k.pem", true }}
	b := r.Bundle(list)
	n := 0
	for name, data := range b.Files {
		ctx := nginxconf.CtxHTTP
		switch {
		case strings.HasPrefix(name, "stream.d/"):
			ctx = nginxconf.CtxStream
		case !strings.HasSuffix(name, ".conf"):
			continue
		}
		n++
		f, err := nginxconf.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, data)
		}
		if f.String() != string(data) {
			t.Fatalf("%s: round trip", name)
		}
		if issues := nginxconf.Validate(f, ctx, nginxconf.Default()); len(issues) > 0 {
			t.Errorf("%s: %v\n%s", name, issues, data)
		}
	}
	if n < 5 {
		t.Fatalf("only %d config files rendered", n)
	}
}

func TestSiteFiles(t *testing.T) {
	svc := newService(t)
	ctx := t.Context()
	opts := Options{Actor: "test"}
	res, err := svc.Create(ctx, proxySite("app", "example.com"), opts)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Site.ID
	disk := func() string {
		b, err := os.ReadFile(filepath.Join(svc.edge.Paths().Conf, "current", "http.d", "app.conf"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if strings.Contains(disk(), "# field:") {
		t.Fatal("markers on disk")
	}

	cfg, _ := svc.Config(ctx, id)
	edited := strings.Replace(cfg.Content, "    server_name example.com;\n", "    server_name example.com;\n    # mine\n    gzip_vary on;\n", 1)
	if _, err := svc.SetConf(ctx, id, edited, opts); !errors.Is(err, ErrSudoRequired) {
		t.Fatalf("conf without sudo: %v", err)
	}
	sudo := Options{Actor: "test", Sudo: true}
	if _, err := svc.SetConf(ctx, id, "server {", sudo); err == nil {
		t.Fatal("broken conf accepted")
	}
	if _, err := svc.SetConf(ctx, id, edited, sudo); err != nil {
		t.Fatal(err)
	}

	site, _ := svc.Get(ctx, id)
	site.Spec.Headers = []Header{{Name: "X-A", Value: "1"}}
	if _, err := svc.Update(ctx, id, *site, opts); err != nil {
		t.Fatal(err)
	}
	if d := disk(); !strings.Contains(d, "# mine\n    gzip_vary on;") || !strings.Contains(d, `add_header X-A "1" always;`) {
		t.Fatalf("hand edit lost or header missing:\n%s", d)
	}

	cfg, _ = svc.Config(ctx, id)
	mine := strings.Replace(cfg.Content, `add_header X-A "1" always;`, `add_header X-A "mine";`, 1)
	if _, err := svc.SetConf(ctx, id, mine, sudo); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = svc.Config(ctx, id); !slices.Equal(cfg.Drift, []string{"spec.headers"}) {
		t.Fatalf("drift %v", cfg.Drift)
	}
	site, _ = svc.Get(ctx, id)
	site.Spec.Headers = []Header{{Name: "X-A", Value: "2"}}
	var ce *ConflictError
	_, err = svc.Update(ctx, id, *site, opts)
	if !errors.As(err, &ce) || !slices.Equal(ce.Fields, []string{"spec.headers"}) {
		t.Fatalf("conflict: %v", err)
	}
	if ae := apiErr(err, "", site.Name); strings.Contains(ae.Error(), "force=true") {
		t.Fatalf("the 409 of an op without force points to it: %v", ae)
	}
	if ae := apiErr(forceHint(err), "", site.Name); !strings.Contains(ae.Error(), "force=true") {
		t.Fatalf("the 409 of an op with force does not say how to go on: %v", ae)
	}
	if _, err := saveSite(ctx, svc, site, *site, opts); err == nil || !strings.Contains(err.Error(), "force=true") {
		t.Fatalf("the 409 of updateSite and patchSite does not say how to go on: %v", err)
	}
	if ae := apiErr(forceHint(&ConflictError{Site: site.Name, Fields: []string{"limit_req zone=sh_x"}, guard: true}), "", site.Name); strings.Contains(ae.Error(), "force=true") {
		t.Fatalf("force cannot fix a dangling guard zone: %v", ae)
	}
	if _, err := svc.Update(ctx, id, *site, Options{Actor: "test", Force: true}); err != nil {
		t.Fatal(err)
	}
	if d := disk(); !strings.Contains(d, `add_header X-A "2" always;`) || !strings.Contains(d, "gzip_vary on;") {
		t.Fatalf("force:\n%s", d)
	}

	if _, err := svc.st.DB.ExecContext(ctx, `UPDATE site_files SET gen = 'old', base = replace(base, 'X-Forwarded-Host', 'X-Old-Host')`); err != nil {
		t.Fatal(err)
	}
	if err := svc.Rebase(ctx); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = svc.Config(ctx, id); !cfg.GeneratorUpdate || !strings.Contains(cfg.Content, "X-Forwarded-Host") {
		t.Fatalf("generator update: %+v", cfg)
	}
	f, _ := svc.loadFiles(ctx)
	if f[id].GenFrom == "" || !strings.Contains(f[id].GenFrom, "X-Old-Host") {
		t.Fatal("old render not kept")
	}
	if _, err := svc.ApplyGenerator(ctx, id, opts); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = svc.Config(ctx, id); cfg.GeneratorUpdate {
		t.Fatal("generator update still pending")
	}
}
