package nginxconf

import (
	"slices"
	"testing"
)

func TestReadPaths(t *testing.T) {
	src := `server {
    root /srv/sites/a/public;
    set $ingrest_site a;
    location /files/ { alias /srv/sites/a/storage/app/public/; }
    location /dyn/ { root /srv/sites/a/$host; }
    location /var/ { root $site_root; }
    location /rel/ { root html; }
    location / { try_files $uri /index.html; auth_basic_user_file /srv/sites/a/.htpasswd; }
    location /lua { content_by_lua_block { local f = io.open("/srv/sites/a/secret") } }
    include /opt/ingrest/edge/conf/x.conf;
    ssl_certificate /srv/sites/b/cert.pem;
}`
	f, err := ParseString(src)
	if err != nil {
		t.Fatal(err)
	}
	got := ReadPaths(f, "/srv/sites/")
	want := []ReadPath{
		{Directive: "root", Path: "/srv/sites/a/public", Dir: true},
		{Directive: "alias", Path: "/srv/sites/a/storage/app/public/", Dir: true},
		{Directive: "root", Path: "/srv/sites/a/", Dir: true, Dynamic: true},
		{Directive: "root", Dir: true, Dynamic: true},
		{Directive: "auth_basic_user_file", Path: "/srv/sites/a/.htpasswd"},
		{Directive: "ssl_certificate", Path: "/srv/sites/b/cert.pem"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
