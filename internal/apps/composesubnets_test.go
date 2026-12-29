package apps

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func withSubnets(subnets ...string) string {
	out := "services:\n  web:\n    build: .\n    networks: [n]\n  api:\n    image: ghcr.io/acme/api:1\nnetworks:\n  n:\n    ipam:\n      config:\n"
	for _, s := range subnets {
		out += "        - subnet: " + s + "\n"
	}
	return out
}

func TestRepoComposeSubnets(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		body string
		ok   bool
	}{
		"private":        {withSubnets("172.30.0.0/16"), true},
		"lan":            {withSubnets("192.168.1.0/24"), true},
		"private v6":     {withSubnets("172.30.0.0/16", "fd00:1::/64"), true},
		"no ipam":        {"services:\n  web:\n    image: nginx:1.29\n", true},
		"bridge name":    {"services:\n  web:\n    image: nginx:1.29\nnetworks:\n  default:\n    driver_opts:\n      com.docker.network.bridge.name: shop0\n", true},
		"public":         {withSubnets("203.0.113.0/24"), false},
		"host bits":      {withSubnets("203.0.113.9/24"), false},
		"everything":     {withSubnets("0.0.0.0/0"), false},
		"public v6":      {withSubnets("172.30.0.0/16", "2001:db8::/64"), false},
		"range":          {withSubnets("172.30.0.0/16") + "          ip_range: 203.0.113.0/28\n", false},
		"default":        {"services:\n  web:\n    image: nginx:1.29\nnetworks:\n  default:\n    ipam:\n      config:\n        - subnet: 203.0.113.0/24\n", false},
		"wider than lan": {withSubnets("192.0.0.0/8"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, code, file := loadPolicyProject(t, c.body)
			p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := d.checkSubnets(p); (err == nil) != c.ok {
				t.Fatalf("app: %v", err)
			}
			if err := d.checkHostReach(p, code, code, file); err != nil {
				t.Fatalf("a stored release is checked for subnets: %v", err)
			}
			d.spec.Run.HostAccess = true
			if err := d.checkSubnets(p); err != nil {
				t.Fatalf("host access: %v", err)
			}
			d.preview = &PreviewInfo{Number: 7}
			if err := d.checkSubnets(p); (err == nil) != c.ok {
				t.Fatalf("preview: %v", err)
			}
		})
	}
}

func TestStoredReleaseWithAPublicSubnetKeepsRunning(t *testing.T) {
	t.Parallel()
	r := newComposeRig(t)
	public := r.seedCompose(t, "1-aaaaaaa", map[string]string{"compose.yml": withSubnets("203.0.113.0/24")})
	private := r.seedCompose(t, "2-bbbbbbb", map[string]string{"compose.yml": withSubnets("172.30.0.0/16")})
	live := func(step, subnet string) {
		t.Helper()
		r.compose.mu.Lock()
		up := string(r.compose.last["ingrest-app-shop"])
		r.compose.mu.Unlock()
		if !strings.Contains(up, subnet) {
			t.Fatalf("%s: the running project is not on %s:\n%s", step, subnet, up)
		}
	}
	deploy := func(step, from, subnet string) string {
		t.Helper()
		rel, j := r.deployFrom(t, from)
		if j.Status != jobs.StatusSucceeded {
			t.Fatalf("%s: %s", step, r.logs(t, j.ID))
		}
		live(step, subnet)
		return rel.ID
	}
	refused := func(step, body, subnet string) {
		t.Helper()
		app := r.row(t)
		work := t.TempDir()
		if err := os.MkdirAll(filepath.Join(work, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "src", "compose.yml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		rel, err := r.svc.NewRelease(t.Context(), r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t", Commit: "cccc"})
		if err != nil {
			t.Fatal(err)
		}
		r.runner.Register(jobs.Kind{Name: "test.build", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
			return nil, (&deployRun{s: r.svc, run: run, app: app, rel: rel, spec: r.app.Spec, workdir: work, log: run}).buildCompose(ctx)
		}})
		j, err := r.runner.Submit(t.Context(), jobs.Spec{Kind: "test.build"})
		if err != nil {
			t.Fatal(err)
		}
		if done := r.wait(t, j.ID); done.Status != jobs.StatusFailed || !strings.Contains(done.Error, subnet) || !strings.Contains(done.Error, "private range") {
			t.Fatalf("%s: %s %s", step, done.Status, done.Error)
		}
		if r.row(t).CurrentRelease != app.CurrentRelease {
			t.Fatalf("%s: a refused commit changed the live release", step)
		}
	}

	first := deploy("stored public subnet", public.ID, "203.0.113.0/24")
	refused("new commit with it", withSubnets("203.0.113.0/24"), "203.0.113.0/24")
	live("after the refused commit", "203.0.113.0/24")
	r.docker.stopAll()
	if err := r.svc.restoreLive(t.Context(), cur(t, r, r.row(t))); err != nil {
		t.Fatal(err)
	}
	live("restart", "203.0.113.0/24")
	deploy("private subnet", private.ID, "172.30.0.0/16")
	deploy("rollback", first, "203.0.113.0/24")
}
