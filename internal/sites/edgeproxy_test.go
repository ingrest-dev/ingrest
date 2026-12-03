package sites

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestEdgeProxyNeedFollowsSites(t *testing.T) {
	c := newScene(t)
	var got []bool
	c.svc.OnProxyNeed(func(_ context.Context, need bool) error {
		got = append(got, need)
		return nil
	})
	sock := filepath.Join(c.svc.edge.Paths().Upstreams, "app.sock")
	sudoUpdate := func(id string, fn func(*Site)) {
		t.Helper()
		if err := c.update(id, sudoOpts, fn); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want bool) {
		t.Helper()
		if len(got) == 0 || got[len(got)-1] != want {
			t.Fatalf("%s: proxy need %v, want %v", step, got, want)
		}
		if need, err := c.svc.EdgeProxyNeeded(c.ctx); err != nil || need != want {
			t.Fatalf("%s: stored sites give %v %v", step, need, err)
		}
	}
	a := c.create(backendSite("a"))
	check("site with a TCP upstream", false)
	c.mustUpdate(a, func(s *Site) { s.Spec.Upstreams[0].Discovery = true })
	check("discovery turned on", true)
	c.mustUpdate(a, func(s *Site) { s.Enabled = false })
	check("site disabled", false)
	c.mustUpdate(a, func(s *Site) { s.Enabled = true })
	check("site enabled again", true)
	c.mustUpdate(a, func(s *Site) { s.Spec.Upstreams[0].Discovery = false })
	check("discovery turned off", false)
	b := c.create(backendSite("b"))
	check("second site", false)
	c.mustUpdate(b, func(s *Site) { s.Spec.Upstreams[0].Servers = []Server{{Address: "unix:" + sock}} })
	check("unix socket upstream", true)
	c.mustUpdate(b, func(s *Site) { s.Spec.Upstreams[0].Servers = []Server{{Address: "127.0.0.1:9000"}} })
	check("back to TCP", false)
	c.fileEdit(b, func(conf string) string { return strings.ReplaceAll(conf, "127.0.0.1:9000", "unix:"+sock) })
	check("unix socket added by hand", true)
	c.fileEdit(b, func(conf string) string { return strings.ReplaceAll(conf, "unix:"+sock, "127.0.0.1:9000") })
	check("hand edit undone", false)
	grpc := "location /g {\n    grpc_pass grpc://unix:" + sock + ";\n}\n"
	sudoUpdate(b, func(s *Site) { s.Spec.Raw = grpc })
	check("socket in raw", true)
	c.mustUpdate(b, func(s *Site) { s.Enabled = false })
	check("raw site disabled", false)
	c.mustUpdate(b, func(s *Site) { s.Enabled = true })
	check("raw site enabled", true)
	sudoUpdate(b, func(s *Site) { s.Spec.Raw = "location /g {\n    proxy_pass http://unix:" + sock + ":/api;\n}\n" })
	check("proxy_pass to a socket in raw", true)
	sudoUpdate(b, func(s *Site) { s.Spec.Raw = "location /g {\n    return 204;\n}\n" })
	check("socket gone from raw", false)
	if _, err := c.svc.Delete(c.ctx, b, sudoOpts); err != nil {
		t.Fatal(err)
	}
	check("site deleted", false)
}
