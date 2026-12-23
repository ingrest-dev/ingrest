package sites

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"

	"golang.org/x/crypto/bcrypt"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/edge"

	"github.com/miekg/dns"
)

func TestValidateExtras(t *testing.T) {
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	hash, _ := bcrypt.GenerateFromPassword([]byte("secret-pass"), bcrypt.MinCost)
	good := proxySite("app", "example.com", "www.example.com")
	good.Spec.Listen = []string{"::ffff:192.0.2.10"}
	good.Spec.Canonical = "WWW.example.com"
	good.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8", "192.0.2.1"}}
	good.Spec.AuthUsers = []AuthUser{{Name: "admin", Password: string(hash)}}
	good.Spec.Access = &Access{Rules: []AccessRule{{Action: "allow", Source: "10.8.0.0/24", Note: "vpn"}, {Action: "deny", Source: "all"}}, Auth: true, Satisfy: "any"}
	good.Spec.Security = []string{"nosniff", "csp"}
	good.Spec.Algorithms = []string{"zstd", "gzip"}
	good.Spec.Logs = &SiteLogs{File: "json", ErrorLevel: "warn"}
	good.Spec.Upstreams = append(good.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	good.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
	if err := v.site(&good); err != nil {
		t.Fatal(err)
	}
	if good.Spec.Listen[0] != "192.0.2.10" || good.Spec.Canonical != "www.example.com" || good.Spec.Locations[0].ScriptRoot != "/var/www/html/public" {
		t.Fatalf("not normalized: %+v", good.Spec)
	}

	mutate := func(f func(*Site)) Site {
		s := proxySite("app", "example.com", "*.example.com")
		f(&s)
		return s
	}
	bad := map[string]Site{
		"spec.listen[0]":              mutate(func(s *Site) { s.Spec.Listen = []string{"0.0.0.0"} }),
		"spec.listen":                 mutate(func(s *Site) { s.Spec.Listen = []string{"192.0.2.1"}; s.Spec.Private = "tailscale0" }),
		"spec.canonical":              mutate(func(s *Site) { s.Spec.Canonical = "*.example.com" }),
		"spec.real_ip.ranges":         mutate(func(s *Site) { s.Spec.RealIP = &RealIP{Source: "custom"} }),
		"spec.real_ip.ranges[0]":      mutate(func(s *Site) { s.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{"0.0.0.0/0"}} }),
		"spec.real_ip.header":         mutate(func(s *Site) { s.Spec.RealIP = &RealIP{Source: "cloudflare", Header: "X Bad"} }),
		"spec.access.rules[0].source": mutate(func(s *Site) { s.Spec.Access = &Access{Rules: []AccessRule{{Action: "allow", Source: "10.0.0.1/8"}}} }),
		"spec.access.rules[0].note": mutate(func(s *Site) {
			s.Spec.Access = &Access{Rules: []AccessRule{{Action: "allow", Source: "all", Note: "a\nb"}}}
		}),
		"spec.access.auth":            mutate(func(s *Site) { s.Spec.Access = &Access{Auth: true} }),
		"spec.auth_users[0].name":     mutate(func(s *Site) { s.Spec.AuthUsers = []AuthUser{{Name: "a:b", Password: string(hash)}} }),
		"spec.auth_users[0].password": mutate(func(s *Site) { s.Spec.AuthUsers = []AuthUser{{Name: "a", Password: "$2a$10$x\nroot:"}} }),
		"spec.security_headers[0]": mutate(func(s *Site) {
			s.Spec.Security = []string{"frame"}
			s.Spec.Headers = []Header{{Name: "x-frame-options", Value: "DENY"}}
		}),
		"spec.compression_algorithms[1]": mutate(func(s *Site) { s.Spec.Algorithms = []string{"gzip", "gzip"} }),
		"spec.custom":                    mutate(func(s *Site) { s.Spec.Custom = "server {" }),
		"spec.locations[0].script_root": mutate(func(s *Site) {
			s.Spec.Locations = []Location{{Path: "/", Action: "fastcgi", Upstream: "app", ScriptRoot: "/var/../etc"}}
		}),
		"spec.proxy.connect_timeout": mutate(func(s *Site) { s.Spec.Proxy.ConnectTimeout = 100 }),
		"spec.locations[0].path": mutate(func(s *Site) {
			s.Spec.Locations = []Location{{Path: `^/(?<shield>.*)$`, Match: "regex", Action: "proxy", Upstream: "app"}}
		}),
	}
	for field, s := range bad {
		err := v.site(&s)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestHashUsers(t *testing.T) {
	prev := []AuthUser{{Name: "keep", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}}
	users := []AuthUser{{Name: "keep"}, {Name: "new", Password: "long-enough"}}
	if err := hashUsers(users, prev); err != nil {
		t.Fatal(err)
	}
	if users[0].Password != prev[0].Password || !sha512CryptRe.MatchString(users[1].Password) || !isHash(users[1].Password) {
		t.Fatalf("%+v", users)
	}
	if err := hashUsers([]AuthUser{{Name: "x", Password: "short"}}, nil); err == nil {
		t.Fatal("short password accepted")
	}
	site := proxySite("app", "example.com")
	site.Spec.AuthUsers = users
	pub := site.Public("/srv/sites")
	if pub.Dir != "/srv/sites/app" || pub.Spec.AuthUsers[1].Password != "" || site.Spec.AuthUsers[1].Password == "" {
		t.Fatal("Public must clear hashes on a copy")
	}
}

func TestRenderExtras(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), IPv6: true, Modules: []string{"zstd", "brotli"}, Certs: func(string) (string, string, bool) { return "/c.pem", "/k.pem", true }}
	app := proxySite("app", "example.com", "www.example.com")
	app.Spec.TLS = &TLS{Certificate: "c"}
	app.Spec.Listen = []string{"192.0.2.10"}
	app.Spec.Canonical = "example.com"
	app.Spec.RealIP = &RealIP{Source: "cloudflare"}
	app.Spec.AuthUsers = []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}}
	app.Spec.Access = &Access{Rules: []AccessRule{{Action: "allow", Source: "10.8.0.0/24", Note: "vpn"}, {Action: "deny", Source: "all"}}}
	app.Spec.Security = []string{"csp", "nosniff"}
	app.Spec.Compression = true
	app.Spec.Algorithms = []string{"zstd"}
	app.Spec.Logs = &SiteLogs{File: "combined", ErrorLevel: "warn"}
	app.Spec.Proxy.ProxyTuning = ProxyTuning{ConnectTimeout: 5, ReadTimeout: 120, NoBuffering: true, Retry: true}
	app.Spec.Upstreams = append(app.Spec.Upstreams, Upstream{Name: "php", Keepalive: 4, Servers: []Server{{Address: "127.0.0.1:9000"}}})
	app.Spec.Locations = []Location{
		{Path: "/admin/", Match: "prefix", Action: "proxy", Upstream: "app", Access: &Access{Auth: true}, ProxyTuning: ProxyTuning{SendTimeout: 10, BufferSize: "16k"}},
		{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php", ScriptRoot: "/srv/app/public"},
	}
	b := r.Bundle([]Site{app})
	conf := string(b.Files["http.d/app.conf"])
	for _, want := range []string{
		"return 301 https://example.com$request_uri;",
		"listen 192.0.2.10:443 ssl;",
		"set_real_ip_from 173.245.48.0/20;",
		"real_ip_header CF-Connecting-IP;",
		"access_log /x/logs/access.log ingrest;\n    access_log /x/logs/sites/app.access.log combined;\n    error_log /x/logs/sites/app.error.log warn;",
		"if ($host != \"example.com\") {\n        set $ingrest_canonical 1;",
		"if ($ingrest_canonical) {\n        return 301 $scheme://example.com$request_uri;",
		"allow 10.8.0.0/24; # vpn\n    deny all;",
		"root /x/acme;\n        allow all;\n        auth_basic off;",
		"set $ingrest_csp \"default-src 'self'\";",
		"add_header X-Content-Type-Options \"$ingrest_sec_nosniff\" always;\n    add_header Content-Security-Policy \"$ingrest_csp\" always;",
		"zstd on;",
		"proxy_connect_timeout 5s;\n        proxy_read_timeout 120s;\n        proxy_send_timeout 120s;\n        proxy_buffering off;\n        proxy_next_upstream error timeout http_502 http_503 http_504;",
		"        allow all;\n        auth_basic \"app\";\n        auth_basic_user_file /x/conf/versions/@version@/auth/app.htpasswd;",
		"proxy_send_timeout 10s;\n        proxy_buffer_size 16k;\n        proxy_buffers 8 16k;",
		"fastcgi_pass app_php;\n        fastcgi_keep_conn on;",
		"fastcgi_param SCRIPT_FILENAME /srv/app/public$fastcgi_script_name;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(conf, "gzip on") || strings.Contains(conf, "brotli on") || t.Failed() {
		t.Fatal(conf)
	}
	if string(b.Files[AuthFile("app")]) != "admin:"+app.Spec.AuthUsers[0].Password+"\n" {
		t.Fatalf("htpasswd: %q", b.Files[AuthFile("app")])
	}
	if !strings.Contains(string(b.Files[MeshFile]), "listen 192.0.2.10:80 default_server;") {
		t.Fatal(string(b.Files[MeshFile]))
	}
	if red := string(edge.Redact(AuthFile("app"), b.Files[AuthFile("app")])); !strings.HasPrefix(red, "admin:<hidden ") || strings.Contains(red, "$2a$") {
		t.Fatal(red)
	}

	app.Spec.Custom = "server {\n    listen 8081;\n    root /tmp;\n}\n"
	conf = string(r.Bundle([]Site{app}).Files["http.d/app.conf"])
	if !strings.Contains(conf, "upstream app_app") || !strings.Contains(conf, "    listen 8081;") || strings.Contains(conf, "server_name") {
		t.Fatal(conf)
	}
}

func TestRenderCache(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), Modules: []string{"brotli"}}
	app := proxySite("app", "example.com")
	app.Spec.Upstreams[0].Sticky = true
	app.Spec.Cache = &Cache{Micro: true, Stale: true, StatusHeader: true, BypassCookies: []string{"session"}, BypassHeaders: []string{"X-No-Cache", "authorization"}}
	app.Spec.Locations = []Location{{Path: "/api/", Action: "proxy", Upstream: "app", NoCache: true}}
	b := r.Bundle([]Site{app})
	conf := string(b.Files["http.d/app.conf"])
	lua := string(b.Files[edge.UpstreamsLua])
	if !b.Balancer || b.Discovery || !strings.Contains(lua, `["app_app"] = {`) || !strings.Contains(lua, `sticky = "ingrest_app_app",`) || !strings.Contains(lua, `{ "127.0.0.1:8080", 1, false },`) {
		t.Fatalf("%+v\n%s", b.Balancer, lua)
	}
	for _, want := range []string{
		"server 0.0.0.1:1;",
		`require("ingrest.balancer").run("app_app")`,
		"proxy_cache_path /x/cache/sites/app levels=1:2 keys_zone=ingrest_cache_app:10m max_size=1g inactive=1d use_temp_path=off;",
		"add_header X-Cache-Status \"$upstream_cache_status\" always;",
		"proxy_cache_valid 200 301 302 1s;",
		"proxy_cache_bypass $http_authorization $http_x_no_cache $cookie_session;",
		"proxy_cache_use_stale updating error timeout http_500 http_502 http_503 http_504;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(conf, "proxy_cache ingrest_cache_app;") != 1 || t.Failed() {
		t.Fatal(conf)
	}
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	bad := proxySite("app", "example.com")
	bad.Spec.Cache = &Cache{BypassCookies: []string{"a b"}}
	if err := v.site(&bad); err == nil {
		t.Fatal("bad cookie accepted")
	}
}

func TestCacheFile(t *testing.T) {
	if got := cacheFile("httpexample.com/"); len(got) != len("x/yy/")+32 {
		t.Fatal(got)
	}
}

func TestAuditDiffHidesPasswords(t *testing.T) {
	before := proxySite("app", "example.com")
	after := before
	after.Spec.AuthUsers = []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuv"}}
	raw, _ := json.Marshal(audit.Diff(before.Public(""), publicSite(&after)))
	if strings.Contains(string(raw), "$2a$") || !strings.Contains(string(raw), "admin") {
		t.Fatalf("diff %s", raw)
	}
}

func TestSHA512Crypt(t *testing.T) {
	for _, tc := range []struct{ pw, salt, want string }{
		{"Hello world!", "saltstring", "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"This is just a test", "toolongsaltstrin", "$6$toolongsaltstrin$lQ8jolhgVRVhY4b5pZKaysCLi0QBxGoNeKQzQ3glMhwllF7oGDZxUhx1yxdYcz/e1JSbq3y6JMxxl8audkUEm0"},
	} {
		if got := sha512CryptSalt([]byte(tc.pw), []byte(tc.salt)); got != tc.want {
			t.Errorf("%q: %s", tc.pw, got)
		}
	}
	if a, b := sha512Crypt("long-enough"), sha512Crypt("long-enough"); a == b || !sha512CryptRe.MatchString(a) {
		t.Fatalf("%s %s", a, b)
	}
}

func TestInheritRouteAndRaw(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	app := proxySite("app", "example.com")
	app.Spec.AuthUsers = []AuthUser{{Name: "admin", Password: "$2a$10$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234"}}
	app.Spec.Locations = []Location{{Path: "/admin/", Match: "prefix", Action: "inherit", Access: &Access{Auth: true}}}
	app.Spec.Raw = "location /raw/ {\n    return 204;\n}"
	if err := (validator{}).site(&app); err != nil {
		t.Fatal(err)
	}
	conf := string(r.Bundle([]Site{app}).Files["http.d/app.conf"])
	for _, want := range []string{
		"location ^~ /admin/ {\n        # field: spec.locations[0].access\n        auth_basic \"app\";",
		"auth_basic_user_file /x/conf/versions/@version@/auth/app.htpasswd;\n        # field: spec.locations[0]\n        location /admin/ {\n            # field: spec.locations[0]\n            set $ingrest_upstream app_app;\n            proxy_pass http://app_app;",
		"    # field: spec.raw\n    location /raw/ {\n        return 204;\n    }\n}",
		"    location / {\n        set $ingrest_upstream app_app;\n        proxy_pass http://app_app;",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}
	root := app
	root.Spec.Raw = "location / {\n    return 200 own;\n}"
	if err := (validator{}).site(&root); err != nil {
		t.Fatal(err)
	}
	conf = string(r.Bundle([]Site{root}).Files["http.d/app.conf"])
	if strings.Count(conf, "location / {") != 1 || !strings.Contains(conf, "return 200 own;") {
		t.Fatalf("raw root does not replace the generated one:\n%s", conf)
	}
	for raw, want := range map[string]string{
		"location /admin/ {\n    return 204;\n}":                      "also a route",
		"location = /.ingrest/pow {\n    return 204;\n}":              "/.ingrest/",
		"location /.well-known/acme-challenge/ {\n    return 204;\n}": "ACME",
	} {
		bad := app
		bad.Spec.Raw = raw
		if err := (validator{}).site(&bad); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: %v", raw, err)
		}
	}
}

func TestCheckAccess(t *testing.T) {
	root := filepath.Join(t.TempDir(), "public")
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "index.html"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(root), filepath.Dir(filepath.Dir(root))} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if p, reason, _ := checkAccess(root, 99999, []int{99999}); reason != "" {
		t.Fatalf("readable tree reported %s at %s", reason, p)
	}
	secret := filepath.Join(root, "a", "secret.txt")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, reason, _ := checkAccess(root, 99999, []int{99999}); reason != "read" || p != secret {
		t.Fatalf("got %s %s", reason, p)
	}
	if _, reason, _ := checkAccess(root, os.Getuid(), []int{os.Getgid()}); reason != "" {
		t.Fatalf("owner reported %s", reason)
	}
	if _, reason, _ := checkAccess(filepath.Join(root, "nope"), 99999, []int{99999}); reason != "missing" {
		t.Fatalf("missing root reported %q", reason)
	}
}

func TestStreamConflicts(t *testing.T) {
	web := Site{Name: "web", Type: TypeProxy, Spec: Spec{Domains: []string{"a.test"}, TLS: &TLS{HTTP3: true}}}
	sni := Site{Name: "vless", Type: TypeStream, Spec: Spec{Domains: []string{"a.test"}, Stream: &Stream{Passthrough: true, Port: 443, Protocol: "tcp"}}}
	if err := conflicts([]Site{web, sni}); err == nil || !strings.Contains(err.Error(), "passthrough") {
		t.Fatalf("sni over https domain: %v", err)
	}
	sni.Spec.Domains = []string{"www.example.com"}
	if err := conflicts([]Site{web, sni}); err != nil {
		t.Fatal(err)
	}
	udp := Site{Name: "hy", Type: TypeStream, Spec: Spec{Stream: &Stream{Port: 443, Protocol: "udp"}}}
	if err := conflicts([]Site{web, udp}); err == nil || !strings.Contains(err.Error(), "HTTP/3") {
		t.Fatalf("udp 443 with http3: %v", err)
	}
	web.Spec.TLS.HTTP3 = false
	if err := conflicts([]Site{web, udp}); err != nil {
		t.Fatal(err)
	}
}

func TestLivePeers(t *testing.T) {
	u := Upstream{Name: "app", Servers: []Server{{Address: "localhost:9002", Weight: 2}, {Address: "app.internal:80"}, {Address: "127.0.0.1:9009", Backup: true}}}
	counters := map[string]map[string]int64{
		"127.0.0.1:9002": {"req": 4, "2xx": 3, "5xx": 1, "fails": 1, "rt": 40, "rtn": 4, "active": -1, "down": 1},
	}
	got := livePeers(u, []string{"10.0.0.2:80"}, counters)
	if len(got) != 3 || got[0].Server != "10.0.0.2:80" || got[1].Server != "127.0.0.1:9002" || got[2].Server != "127.0.0.1:9009" || !got[2].Backup {
		t.Fatalf("%+v", got)
	}
	p := got[1]
	if p.Weight != 2 || p.Requests != 4 || p.ResponseTime != 10 || p.Active != 0 || p.State != "unavailable" || p.Responses["5xx"] != 1 || p.Fails != 1 {
		t.Fatalf("%+v", p)
	}
	if got := livePeers(u, nil, nil); len(got) != 3 || got[0].Server != "127.0.0.1:9002" || got[2].Server != "app.internal:80" {
		t.Fatalf("%+v", got)
	}
	if got := livePeers(u, nil, map[string]map[string]int64{"127.0.0.1:9009": {"unhealthy": 1, "down": 1}}); got[1].State != "unhealthy" {
		t.Fatalf("unhealthy: %+v", got)
	}
	u.Discovery = true
	if got := livePeers(u, []string{"10.0.0.2:80"}, map[string]map[string]int64{"10.0.0.9:80": {"req": 1}}); len(got) != 3 || got[0].Server != "10.0.0.2:80" {
		t.Fatalf("stale discovered peer shown: %+v", got)
	}
	if parseSize("1g") != 1<<30 || parseSize("512M") != 512<<20 || parseSize("100") != 100 {
		t.Fatal("parseSize")
	}
}

func TestRenderHealth(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	app := proxySite("app", "example.com")
	app.Spec.Upstreams[0].Health = &Health{Path: "/healthz", Interval: 10}
	st := Site{Name: "db", Type: TypeStream, Enabled: true, Spec: Spec{
		Upstreams: []Upstream{{Name: "pg", Servers: []Server{{Address: "127.0.0.1:5432"}}, Health: &Health{}}},
		Stream:    &Stream{Port: 15432, Protocol: "tcp", Upstream: "pg"},
	}}
	b := r.Bundle([]Site{app, st})
	lua := string(b.Files[edge.UpstreamsLua])
	for _, want := range []string{
		`health = { interval = 10, timeout = 2, fails = 2, passes = 2, path = "/healthz", host = "example.com" },`,
		"    stream = true,\n",
		`health = { interval = 5, timeout = 2, fails = 2, passes = 2 },`,
	} {
		if !strings.Contains(lua, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !b.Balancer || !strings.Contains(string(b.Files["http.d/app.conf"]), `require("ingrest.balancer").run("app_app")`) || t.Failed() {
		t.Fatal(lua)
	}
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	for _, h := range []Health{{Path: "healthz"}, {Path: "/a b"}, {Path: "/a\r\nX: 1"}, {Host: "a b"}, {Interval: 2, Timeout: 3}, {Fails: 11}} {
		bad := proxySite("app", "example.com")
		bad.Spec.Upstreams[0].Health = &h
		if err := v.site(&bad); err == nil {
			t.Errorf("accepted %+v", h)
		}
	}
	st.Spec.Upstreams[0].Health.Path = "/"
	if err := v.site(&st); err == nil {
		t.Error("stream path accepted")
	}
	dyn := proxySite("app", "example.com")
	dyn.Spec.Upstreams[0].Servers[0].Address = "app.internal:80"
	dyn.Spec.Upstreams[0].Health = &Health{}
	if err := v.site(&dyn); err == nil {
		t.Error("hostname accepted with health checks")
	}
}

func TestKnownUpstreams(t *testing.T) {
	app := proxySite("app", "example.com")
	app.Spec.Upstreams = append(app.Spec.Upstreams,
		Upstream{Name: "dns", Servers: []Server{{Address: "app.internal:80"}}},
		Upstream{Name: "disc", Discovery: true},
		Upstream{Name: "lh", Servers: []Server{{Address: "localhost:9000"}, {Address: "unix:/run/ingrest/upstreams/a.sock"}}},
	)
	off := proxySite("off", "off.example.com")
	off.Enabled = false
	got := string(knownUpstreams([]Site{app, off}))
	for _, want := range []string{
		`["app_app"] = { ["127.0.0.1:8080"] = true, },`,
		`["app_dns"] = true,`,
		`["app_disc"] = true,`,
		`["app_lh"] = { ["127.0.0.1:9000"] = true, ["unix:/run/ingrest/upstreams/a.sock"] = true, },`,
		"  sites = {\n    [\"app\"] = true,\n  },",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(got, "off") || t.Failed() {
		t.Fatal(got)
	}
}

func TestRenderEwma(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	app := proxySite("app", "example.com")
	app.Spec.Upstreams[0].Balance = "ewma"
	b := r.Bundle([]Site{app})
	conf := string(b.Files["http.d/app.conf"])
	if !b.Balancer || !strings.Contains(string(b.Files[edge.UpstreamsLua]), `balance = "ewma",`) || strings.Contains(conf, "ewma;") {
		t.Fatal(conf, string(b.Files[edge.UpstreamsLua]))
	}
	app.Spec.Upstreams[0].Servers = []Server{{Address: "backend.example.com:80"}}
	if err := (validator{}).site(&app); err == nil {
		t.Fatal("ewma accepted a hostname")
	}
}

func TestProxyWithoutMainUpstream(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	app := proxySite("app", "example.com")
	app.Spec.Upstreams = nil
	app.Spec.Proxy.Upstream = ""
	app.Spec.Raw = "location /hi {\n    return 200 hi;\n}"
	if err := (validator{}).site(&app); err != nil {
		t.Fatal(err)
	}
	conf := string(r.Bundle([]Site{app}).Files["http.d/app.conf"])
	if !strings.Contains(conf, "location / {\n        return 404;") || strings.Contains(conf, "proxy_pass") {
		t.Fatal(conf)
	}
	app.Spec.Locations = append(app.Spec.Locations, Location{Path: "/admin/", Action: "inherit"})
	if err := (validator{}).site(&app); err == nil {
		t.Fatal("inherit accepted without a main upstream")
	}
}

func TestSiteRoot(t *testing.T) {
	r := Renderer{Paths: testPaths("/x")}
	app := proxySite("app", "example.com")
	app.Spec.Root = "apps/web/dist/browser"
	if err := (validator{}).site(&app); err != nil {
		t.Fatal(err)
	}
	if roots := r.fileRoots(app); len(roots) != 1 || roots[0] != "/x/sites/app/apps/web/dist/browser" {
		t.Fatal(roots)
	}
	app.Spec.Raw = "location /media/ {\n    root /x/sites/app/media;\n}\nlocation /etc/ {\n    root /etc;\n}\nlocation /up/ {\n    root /x/sites/app/../other;\n}"
	if roots := r.fileRoots(app); !slices.Equal(roots, []string{"/x/sites/app/apps/web/dist/browser", "/x/sites/app/media"}) {
		t.Fatal(roots)
	}
	app.Spec.Raw = ""
	app.Spec.Root = "../etc"
	if err := (validator{}).site(&app); err == nil {
		t.Fatal("root outside the site directory accepted")
	}
}

func TestReviewFixes(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), Certs: func(id string) (string, string, bool) { return "/c.pem", "/k.pem", true }}
	in := proxySite("in", "in.example.com")
	in.Spec.Listen = []string{"fd00::10"}
	if conf := string(r.Bundle([]Site{in}).Files["http.d/in.conf"]); strings.Contains(conf, "server {") || !strings.Contains(conf, "not served") {
		t.Fatalf("listen filtered out must not serve on all addresses: %s", conf)
	}

	web := proxySite("web", "web.example.com")
	web.Spec.TLS = &TLS{Certificate: "c1"}
	web.Spec.RealIP = &RealIP{Ranges: []string{"10.0.0.0/8"}}
	sni := Site{Name: "sni", Type: TypeStream, Enabled: true, Spec: Spec{Domains: []string{"x.example.com"}, Stream: &Stream{Passthrough: true, Port: 443, Protocol: "tcp"}}}
	if err := conflicts([]Site{web, sni}); err == nil || !strings.Contains(err.Error(), "PROXY") {
		t.Fatalf("real_ip with sni: %v", err)
	}

	if isHash("$6$rounds=999999$abcdefgh$" + strings.Repeat("a", 86)) {
		t.Fatal("expensive sha512crypt accepted")
	}
	if !isHash("$6$rounds=5000$abcdefgh$" + strings.Repeat("a", 86)) {
		t.Fatal("default sha512crypt rejected")
	}

	if err := validRaw("raw", "set $a b#; } server { listen 8443; root /; }  server {", nginxconf.CtxServer); err == nil {
		t.Fatal("brace smuggling through an in-token #")
	}
	if err := validRaw("raw", "add_header X-A \"a}b\"; # }\nlocation /a { return 204; }", nginxconf.CtxServer); err != nil {
		t.Fatal(err)
	}

	for _, l := range []Location{{Path: "/.ingrest/pow", Match: "exact", Action: "proxy"}, {Path: "/r", Action: "static"}} {
		if err := validLocation("l", &l, func(string, string) error { return nil }); err == nil {
			t.Fatalf("accepted %+v", l)
		}
	}

	if got := luaQuote("a\"b\u200b"); got != `"a\034b\226\128\139"` {
		t.Fatal(got)
	}
	if stickyCookie(UpstreamName("a-b", "c")) == stickyCookie(UpstreamName("a", "b-c")) {
		t.Fatal("sticky cookie collision")
	}
}

func TestSiteDirsNoSymlinks(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	r := Renderer{Paths: edge.Paths{Sites: base}}
	site := Site{Name: "web", Type: TypeStatic, Spec: Spec{Root: "public"}}
	if err := os.MkdirAll(filepath.Join(base, "web"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "web", "public")); err != nil {
		t.Fatal(err)
	}
	if err := siteDirs(r, site); err == nil {
		t.Fatal("followed a symlink out of the sites root")
	}
	if fi, _ := os.Stat(filepath.Join(base, "web")); fi.Mode().Perm() != 0o750 {
		t.Fatalf("existing dir mode changed to %v", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(outside, "index.html")); err == nil {
		t.Fatal("wrote outside the sites root")
	}
}

func TestBrowserCacheAndZones(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), Zones: map[string]edge.EdgeCacheZone{"shared": {Name: "shared"}}}
	st := Site{Name: "my-docs", Type: TypeStatic, Enabled: true, Spec: Spec{Domains: []string{"docs.example.com"}, Static: &Static{}, Browser: &BrowserCache{HTML: "no-cache", Assets: "1y", Immutable: true}}}
	conf := string(r.Bundle([]Site{st}).Files["http.d/my-docs.conf"])
	for _, want := range []string{
		`map "$ingrest_static:$sent_http_content_type" $ingrest_exp_my_docs {`,
		`"~^1:text/html" epoch;`,
		`application/vnd\.ms-fontobject)" 1y;`,
		`(image/|video/|audio/)" off;`,
		`set $ingrest_static "";`,
		`expires $ingrest_exp_my_docs;`,
		`set $ingrest_static 1;`,
		`add_header Cache-Control "$ingrest_imm_my_docs" always;`,
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}

	app := proxySite("app", "app.example.com")
	app.Spec.Cache = &Cache{Zone: "shared"}
	conf = string(r.Bundle([]Site{app}).Files["http.d/app.conf"])
	if strings.Contains(conf, "proxy_cache_path") || !strings.Contains(conf, "proxy_cache ingrest_zone_shared;") {
		t.Fatal(conf)
	}
	v := validator{zones: []string{"shared"}}
	app.Spec.Cache.Zone = "nope"
	if err := v.site(&app); err == nil || !strings.Contains(err.Error(), "unknown cache zone") {
		t.Fatalf("unknown zone: %v", err)
	}
}

func TestLocationCaching(t *testing.T) {
	r := Renderer{Paths: testPaths("/x"), Zones: map[string]edge.EdgeCacheZone{"shared": {Name: "shared"}}}
	app := proxySite("app", "app.example.com")
	app.Spec.Locations = []Location{
		{Path: "/blog/", Action: "proxy", Upstream: "app", Cache: &Cache{TTL: 3600, StatusHeader: true}},
		{Path: "/news/", Action: "proxy", Upstream: "app", Cache: &Cache{Zone: "shared"}},
	}
	conf := string(r.Bundle([]Site{app}).Files["http.d/app.conf"])
	for _, want := range []string{
		"proxy_cache_path /x/cache/sites/app ",
		"proxy_cache ingrest_cache_app;",
		"proxy_cache_valid 200 301 302 3600s;",
		`add_header X-Cache-Status "$upstream_cache_status" always;`,
		"proxy_cache ingrest_zone_shared;",
	} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in\n%s", want, conf)
		}
	}
	if got := sharedZones(app); len(got) != 1 || got[0] != "shared" {
		t.Fatalf("zones %v", got)
	}
	if dirs := r.cacheDirs(app); len(dirs) != 2 {
		t.Fatalf("dirs %v", dirs)
	}

	v := validator{zones: []string{"shared"}}
	bad := []struct {
		l    Location
		want string
	}{
		{Location{Path: "/a/", Action: "fastcgi", Upstream: "app", Cache: &Cache{}}, "only proxied routes"},
		{Location{Path: "/a/", Action: "proxy", Upstream: "app", NoCache: true, Cache: &Cache{}}, "either skips"},
		{Location{Path: "/a/", Action: "proxy", Upstream: "app", Cache: &Cache{Size: "1g"}}, "disk limit"},
		{Location{Path: "/a/", Action: "proxy", Upstream: "app", Cache: &Cache{Zone: "nope"}}, "unknown cache zone"},
		{Location{Path: "/a/", Action: "static"}, "must be proxy, fastcgi or inherit"},
		{Location{Path: "/a/", Action: "fastcgi", Upstream: "app", HTTPS: true}, "proxy settings"},
		{Location{Path: "/a", Action: "proxy", Upstream: "app", StripPrefix: true}, "ending in /"},
		{Location{Path: "/a/", Match: "regex", Action: "proxy", Upstream: "app", StripPrefix: true}, "ending in /"},
		{Location{Path: "/a/", Action: "proxy", Upstream: "app", Host: "a b"}, "host name"},
		{Location{Path: "/a/", Action: "proxy", Upstream: "app", Access: &Access{Auth: true}}, "protected paths"},
	}
	for _, c := range bad {
		s := proxySite("app", "app.example.com")
		s.Spec.Locations = []Location{c.l}
		if err := v.site(&s); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%+v: %v", c.l, err)
		}
	}
}

func TestBrowserTermCap(t *testing.T) {
	for v, want := range map[string]string{"max": "1y", "1y": "1y", "12M": "12M", "52w": "52w", "365d": "365d", "no-cache": "no-cache"} {
		if got, ok := browserTerm(v); !ok || got != want {
			t.Fatalf("%s: %q %v", v, got, ok)
		}
	}
	for _, v := range []string{"2y", "13M", "53w", "366d", "99999y", "epoch"} {
		if _, ok := browserTerm(v); ok {
			t.Fatalf("%s accepted", v)
		}
	}
	s := proxySite("app", "app.example.com")
	s.Spec.Browser = &BrowserCache{Assets: "max"}
	if err := (validator{}).site(&s); err != nil || s.Spec.Browser.Assets != "1y" {
		t.Fatalf("max not migrated: %v %+v", err, s.Spec.Browser)
	}
}

func TestPlaceholderHidesServerPaths(t *testing.T) {
	cases := []Site{
		{Name: "web", Type: TypeStatic, Spec: Spec{Domains: []string{"a.test"}, Root: "public"}},
		{Name: "bare", Type: TypeStatic, Spec: Spec{Domains: []string{"<b>.test"}}},
		{Name: "nodomain", Type: TypeStatic, Spec: Spec{Root: "deep/www"}},
	}
	for _, site := range cases {
		base := t.TempDir()
		r := Renderer{Paths: edge.Paths{Sites: base}}
		if err := siteDirs(r, site); err != nil {
			t.Fatalf("%s: %v", site.Name, err)
		}
		index := filepath.Join(r.root(site, ""), "index.html")
		b, err := os.ReadFile(index)
		if err != nil {
			t.Fatalf("%s: %v", site.Name, err)
		}
		page := string(b)
		for _, leak := range []string{base, site.Name + "/", "/srv", "Put the site files"} {
			if strings.Contains(page, leak) {
				t.Fatalf("%s: placeholder reveals %q: %s", site.Name, leak, page)
			}
		}
		if strings.Contains(page, "<b>") {
			t.Fatalf("%s: domain not escaped: %s", site.Name, page)
		}
		if err := os.WriteFile(index, []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := siteDirs(r, site); err != nil {
			t.Fatalf("%s: second run: %v", site.Name, err)
		}
		if b, _ := os.ReadFile(index); string(b) != "mine" {
			t.Fatalf("%s: own index overwritten", site.Name)
		}
	}
}

func TestPasswordMatches(t *testing.T) {
	sha := sha512Crypt("long-enough")
	bc, err := bcrypt.GenerateFromPassword([]byte("long-enough"), 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		hash, pw string
		want     bool
	}{
		{sha, "long-enough", true},
		{sha, "long-enougH", false},
		{string(bc), "long-enough", true},
		{string(bc), "other-pass", false},
		{"long-enough", "long-enough", false},
		{"$6$rounds=6000$abc$def", "x", false},
		{"", "", false},
	} {
		if got := PasswordMatches(c.hash, c.pw); got != c.want {
			t.Fatalf("%q %q: %v", c.hash, c.pw, got)
		}
	}
}

func TestRequestHeaders(t *testing.T) {
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	mutate := func(hs ...RequestHeader) Site {
		s := proxySite("app", "example.com")
		s.Spec.Request = hs
		return s
	}
	for name, s := range map[string]Site{
		"spec.request_headers[0].kind": mutate(RequestHeader{Kind: "city"}),
		"spec.request_headers[1].kind": mutate(RequestHeader{Kind: "asn"}, RequestHeader{Kind: "asn"}),
		"spec.request_headers[0].name": mutate(RequestHeader{Kind: "asn", Name: "X Bad"}),
		"spec.request_headers[1].name": mutate(RequestHeader{Kind: "asn", Name: "X-Geo"}, RequestHeader{Kind: "country", Name: "x-geo"}),
	} {
		if err := v.site(&s); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	reserved := mutate(RequestHeader{Kind: "request_id", Name: "X-Forwarded-For"})
	if err := v.site(&reserved); err == nil {
		t.Error("reserved header accepted")
	}
	good := mutate(RequestHeader{Kind: "asn_org"}, RequestHeader{Kind: "request_id", Name: "x-request-id"}, RequestHeader{Kind: "country", Name: "X-Geo"})
	good.Spec.Upstreams = append(good.Spec.Upstreams, Upstream{Name: "php", Servers: []Server{{Address: "127.0.0.1:9000"}}})
	good.Spec.Locations = []Location{{Path: `\.php$`, Match: "regex", Action: "fastcgi", Upstream: "php"}}
	if err := v.site(&good); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(good.Spec.Request, []RequestHeader{{Kind: "request_id"}, {Kind: "country", Name: "X-Geo"}, {Kind: "asn_org"}}) {
		t.Fatalf("not normalized: %v", good.Spec.Request)
	}

	plain := Renderer{Paths: testPaths("/x")}.Bundle([]Site{good})
	conf := string(plain.Files["http.d/app.conf"])
	if !strings.Contains(conf, "proxy_set_header X-Request-Id $request_id;") || strings.Contains(conf, "X-Geo") || strings.Contains(conf, "geoip2") {
		t.Fatalf("without GeoIP:\n%s", conf)
	}
	geo := Renderer{Paths: testPaths("/x"), Geo: GeoFiles{Country: "/geo/c.mmdb", ASN: "/geo/a.mmdb"}}.Bundle([]Site{good})
	conf, common := string(geo.Files["http.d/app.conf"]), string(geo.Files[commonFile])
	for _, want := range []string{
		"proxy_set_header X-Geo $ingrest_country;",
		"proxy_set_header X-ASN-Org $ingrest_asn_org;",
		"fastcgi_param HTTP_X_REQUEST_ID $request_id if_not_empty;",
		"fastcgi_param HTTP_X_GEO $ingrest_country if_not_empty;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("no %q in\n%s", want, conf)
		}
	}
	for _, want := range []string{
		"geoip2 /geo/c.mmdb {\n    auto_reload 1h;\n    $ingrest_country country iso_code;\n}",
		"$ingrest_asn_org autonomous_system_organization;",
		"map $ingrest_site $ingrest_request_id {\n    default $request_id;\n}",
	} {
		if !strings.Contains(common, want) {
			t.Errorf("no %q in\n%s", want, common)
		}
	}

	good.Spec.RealIP = &RealIP{Source: "cloudflare"}
	trusted := Renderer{Paths: testPaths("/x")}.Bundle([]Site{good})
	conf, common = string(trusted.Files["http.d/app.conf"]), string(trusted.Files[commonFile])
	for _, want := range []string{
		"geo $realip_remote_addr $ingrest_ridt_app {\n    default 0;\n    173.245.48.0/20 1;",
		"map \"$ingrest_ridt_app:$http_x_request_id\" $ingrest_rid_app {\n    default $request_id;\n    \"~^1:([0-9A-Za-z._:-]{1,128})$\" $1;\n}",
		"proxy_set_header X-Request-Id $ingrest_rid_app;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("no %q in\n%s", want, conf)
		}
	}
	if !strings.Contains(common, `"app" $ingrest_rid_app;`) {
		t.Errorf("log map:\n%s", common)
	}
	good.Spec.Custom = "server { listen 80; }"
	custom := Renderer{Paths: testPaths("/x")}.Bundle([]Site{good})
	if strings.Contains(string(custom.Files[commonFile]), "$ingrest_rid_app") {
		t.Error("custom site in the log map")
	}
}

func TestZonedAddressesNeverReachTheConfig(t *testing.T) {
	v := validator{upstreamsDir: "/run/ingrest/upstreams"}
	inject := "fe80::1%1;set_by_lua_block $x {os.execute('id') return ''}set $y y"
	for name, f := range map[string]func(*Site){
		"real_ip range":   func(s *Site) { s.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{inject}} },
		"plain zone":      func(s *Site) { s.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{"fe80::1%eth0"}} },
		"access source":   func(s *Site) { s.Spec.Access = &Access{Rules: []AccessRule{{Action: "allow", Source: inject}}} },
		"upstream server": func(s *Site) { s.Spec.Upstreams[0].Servers[0].Address = "[" + inject + "]:80" },
	} {
		s := proxySite("app", "example.com")
		f(&s)
		var fe *fielderr.Error
		if err := v.site(&s); !errors.As(err, &fe) {
			t.Errorf("%s: a zoned address passed: %v", name, err)
		}
	}
	ok := proxySite("app", "example.com")
	ok.Spec.RealIP = &RealIP{Source: "custom", Ranges: []string{"10.0.0.0/8", "2001:db8::1", "192.0.2.7"}}
	if err := v.site(&ok); err != nil {
		t.Fatalf("plain addresses refused: %v", err)
	}
}

func TestUpstreamsCannotRepublishThePanel(t *testing.T) {
	host := netip.MustParseAddr("192.0.2.5")
	v := validator{
		upstreamsDir: "/run/ingrest/upstreams",
		panelPorts:   []int{24817, 35960},
		local:        func(a netip.Addr) bool { return a == host },
		resolve: func(name string) ([]netip.Addr, error) {
			switch name {
			case "localhost", "loop.example.net":
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			case "meta.example.net":
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			case "gone.example.net":
				return nil, errors.New("no such host")
			}
			return []netip.Addr{netip.MustParseAddr("203.0.113.7")}, nil
		},
	}
	for _, addr := range []string{"127.0.0.1:24817", "[::1]:24817", "0.0.0.0:35960", "192.0.2.5:24817", "[::ffff:127.0.0.1]:24817", "localhost:24817", "loop.example.net:35960", "169.254.169.254:80", "[fe80::1]:80", "meta.example.net:80", "gone.example.net:24817", "127.1:24817", "2130706433:24817", "0x7f000001:24817", "169.254.43518:80"} {
		if err := v.address("a", addr); err == nil {
			t.Errorf("%s accepted", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:3000", "192.0.2.5:8080", "203.0.113.9:24817", "app.example.net:24817", "localhost:8080", "gone.example.net:8080"} {
		if err := v.address("a", addr); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestPanelGuardKnowsTheExternalAddress(t *testing.T) {
	svc := newService(t)
	ext := ""
	svc.SetExternal(func() string { return ext })
	svc.SetPanelPorts(func() []int { return []int{24817} })
	ctx, opts := t.Context(), Options{Actor: "test"}
	res, err := svc.Create(ctx, proxySite("app", "app.example.com"), opts)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Site.ID
	for i, st := range []struct {
		ext, target string
		refused     bool
	}{
		{"", "9.9.9.9:24817", false},
		{"9.9.9.9", "9.9.9.9:24817", false},
		{"9.9.9.9", "[::ffff:9.9.9.9]:24817", true},
		{"9.9.9.9", "9.9.9.9:8080", false},
		{"9.9.9.9", "9.9.9.9:24817", true},
		{"9.9.9.9", "8.8.8.8:24817", false},
		{"9.9.9.9", "127.0.0.1:24817", true},
		{"9.9.9.9", "127.0.0.1:3000", false},
		{"8.8.8.8", "9.9.9.9:24817", false},
		{"8.8.8.8", "8.8.8.8:24817", true},
		{"2620:fe::fe", "[2620:fe::fe]:24817", true},
		{"", "8.8.8.8:24817", false},
	} {
		ext = st.ext
		cur, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		before := cur.Spec.Upstreams[0].Servers[0].Address
		cur.Spec.Upstreams[0].Servers[0].Address = st.target
		_, err = svc.Update(ctx, id, *cur, opts)
		if fe, ok := errors.AsType[*fielderr.Error](err); st.refused != ok || !st.refused && err != nil || ok && !strings.Contains(fe.Msg, "is the panel") {
			t.Fatalf("step %d, external %q, target %s: %v", i, st.ext, st.target, err)
		}
		want := st.target
		if st.refused {
			want = before
		}
		if cur, err = svc.Get(ctx, id); err != nil || cur.Spec.Upstreams[0].Servers[0].Address != want {
			t.Fatalf("step %d: stored %+v, want %s: %v", i, cur, want, err)
		}
	}

	ext = "8.8.8.8"
	if _, err := svc.Create(ctx, proxySite("blog", "blog.example.com"), opts); err != nil {
		t.Fatalf("a new site next to one that points at the panel: %v", err)
	}
	if err := svc.Rebase(ctx); err != nil {
		t.Fatalf("rebase with a site that points at the panel: %v", err)
	}
	if cur, err := svc.Get(ctx, id); err != nil || !cur.Enabled || cur.Spec.Upstreams[0].Servers[0].Address != "8.8.8.8:24817" {
		t.Fatalf("an existing site changed on its own: %+v, %v", cur, err)
	}
}

func TestASiteOlderThanTheExternalAddressStaysEditable(t *testing.T) {
	c := newScene(t)
	ext := ""
	c.svc.SetExternal(func() string { return ext })
	c.svc.SetPanelPorts(func() []int { return []int{24817} })
	const target = "9.9.9.9:24817"
	site := backendSite("a")
	site.Spec.Upstreams[0].Servers[0].Address = target
	id := c.create(site)
	old, err := c.svc.Get(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.svc.Update(c.ctx, id, *old, sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	stays := func(step string, enabled bool) {
		t.Helper()
		cur, err := c.svc.Get(c.ctx, id)
		if err != nil || cur.Enabled != enabled || cur.Spec.Upstreams[0].Servers[0].Address != target {
			t.Fatalf("%s: %+v, %v", step, cur, err)
		}
	}

	ext = "9.9.9.9"
	c.mustUpdate(id, func(s *Site) { s.Enabled = false })
	stays("switch off", false)
	c.mustUpdate(id, func(s *Site) { s.Enabled = true })
	stays("switch on", true)
	c.mustUpdate(id, func(s *Site) { s.Spec.MaxBodySize = "50m" })
	stays("another field", true)
	c.fileEdit(id, func(f string) string {
		return strings.Replace(f, "client_max_body_size 50m;", "client_max_body_size 77m;", 1)
	})
	stays("hand edit", true)
	if got := c.spec(id).MaxBodySize; got != "77m" {
		t.Fatalf("a hand edit was not read: %q", got)
	}
	back, err := c.svc.Rollback(c.ctx, res.Version, sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	stays("rollback", true)
	if got := c.spec(id).MaxBodySize; got == "77m" {
		t.Fatalf("rollback kept the current settings: %+v", back)
	}

	c.mustUpdate(id, func(s *Site) { s.Spec.Upstreams[0].Servers[0].Address = "127.0.0.1:3000" })
	cur, err := c.svc.Get(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	cur.Spec.Upstreams[0].Servers[0].Address = target
	if _, err := c.svc.Update(c.ctx, id, *cur, sudoOpts); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the panel address was taken back: %v", err)
	}
}

func TestPanelGuardLooksUpThroughTheEdgeResolver(t *testing.T) {
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if q := r.Question[0]; q.Qtype == dns.TypeA && q.Name == "panel.ingrest-test.invalid." {
			m.Answer = append(m.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IPv4(127, 0, 0, 1)})
		} else if q.Qtype == dns.TypeA {
			m.Rcode = dns.RcodeNameError
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	addrs, err := lookup(t.Context(), []string{pc.LocalAddr().String()}, "panel.ingrest-test.invalid")
	if err != nil || !slices.Contains(addrs, netip.MustParseAddr("127.0.0.1")) {
		t.Fatalf("edge resolver answer missed: %v %v", addrs, err)
	}
	if _, err := lookup(t.Context(), []string{pc.LocalAddr().String()}, "gone.ingrest-test.invalid"); err == nil {
		t.Fatal("a name no resolver knows resolved")
	}
}
