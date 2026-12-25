package apps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestExternalNames(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		body              string
		volumes, networks []string
	}{
		"own":               {"    volumes: [\"v:/x\"]\n    networks: [n]\nvolumes:\n  v: {}\nnetworks:\n  n: {}\n", nil, nil},
		"own full name":     {"    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    external: true\n    name: ingrest-app-shop_old\n", nil, nil},
		"no network":        {"    network_mode: none\n", nil, nil},
		"bridge":            {"    network_mode: bridge\n", nil, nil},
		"external by key":   {"    volumes: [\"pgdata:/x\"]\nvolumes:\n  pgdata:\n    external: true\n", []string{"pgdata"}, nil},
		"fixed name":        {"    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    name: pgdata\n", []string{"pgdata"}, nil},
		"app with a prefix": {"    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    name: ingrest-app-shop-two_data\n", []string{"ingrest-app-shop-two_data"}, nil},
		"volume host":       {"    volumes: [\"v:/x\"]\nvolumes:\n  v:\n    external: true\n    name: host\n", []string{"host"}, nil},
		"panel network key": {"    networks: [ingrest-network]\nnetworks:\n  ingrest-network:\n    external: true\n    name: proxy\n", nil, []string{"proxy"}},
		"loose name":        {"    networks: [n]\nnetworks:\n  n:\n    external: true\n    name: _my net\n", nil, []string{"_my net"}},
		"colon in the mode": {"    network_mode: a:b\n", nil, []string{"a:b"}},
		"default network":   {"networks:\n  default:\n    name: proxy\n    external: true\n", nil, []string{"proxy"}},
		"network mode":      {"    network_mode: proxy\n", nil, []string{"proxy"}},
		"both": {
			"    volumes: [\"a:/a\", \"b:/b\"]\n    networks: [n]\nvolumes:\n  a:\n    name: z\n  b:\n    name: c\nnetworks:\n  n:\n    name: proxy\n",
			[]string{"c", "z"},
			[]string{"proxy"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n"+c.body)
			p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := externalOf(p)
			if !slices.Equal(got.volumes, c.volumes) || !slices.Equal(got.networks, c.networks) {
				t.Fatalf("outside: %+v", got)
			}
			raw, err := p.MarshalYAML()
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := renderedProject(p.Name, raw)
			if err != nil {
				t.Fatal(err)
			}
			again := externalOf(rendered)
			if !slices.Equal(again.volumes, c.volumes) || !slices.Equal(again.networks, c.networks) {
				t.Fatalf("outside in the rendered file: %+v", again)
			}
			clean := len(c.volumes)+len(c.networks) == 0
			err = d.checkHostReach(p, code, code, file)
			if (err == nil) != clean {
				t.Fatalf("nothing allowed: %v", err)
			}
			for _, n := range slices.Concat(c.volumes, c.networks) {
				if !strings.Contains(err.Error(), n) {
					t.Fatalf("%s is not named in %q", n, err)
				}
			}
			d.spec.Run.ExtVolumes, d.spec.Run.ExtNetworks = c.volumes, c.networks
			if err := d.checkHostReach(p, code, code, file); err != nil {
				t.Fatalf("allowed: %v", err)
			}
			d.spec.Run.ExtVolumes, d.spec.Run.ExtNetworks = c.networks, c.volumes
			if err := d.checkHostReach(p, code, code, file); (err == nil) != clean {
				t.Fatalf("a volume name allowed a network or the other way round: %v", err)
			}
		})
	}
	d, code, file := loadPolicyProject(t, "services:\n  web:\n    image: nginx:1.29\n    networks: [pg]\nnetworks:\n  pg:\n    external: true\n    name: ingrest-pg-main\n")
	p, err := loadComposeAt(t.Context(), "shop", code, code, "compose.yml", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.spec.Run.Network = "ingrest-pg-main"
	if err := d.checkHostReach(p, code, code, file); err != nil {
		t.Fatalf("the network chosen for the app: %v", err)
	}
}

func TestExternalSpec(t *testing.T) {
	t.Parallel()
	run := AppRun{Service: "web", Port: 80, ExtVolumes: []string{" b ", "a", "b"}, ExtNetworks: []string{"proxy", "_my net"}}
	if err := run.normalizeCompose(); err != nil {
		t.Fatal(err)
	}
	undecided := AppRun{Service: "web", Port: 80, ExtNetworks: []string{}}
	if err := undecided.normalizeCompose(); err != nil || undecided.ExtVolumes != nil || undecided.ExtNetworks == nil {
		t.Fatalf("%#v %#v %v", undecided.ExtVolumes, undecided.ExtNetworks, err)
	}
	if !slices.Equal(run.ExtVolumes, []string{"a", "b"}) || !slices.Equal(run.ExtNetworks, []string{"_my net", "proxy"}) {
		t.Fatalf("%v %v", run.ExtVolumes, run.ExtNetworks)
	}
	for _, bad := range []AppRun{
		{Service: "web", Port: 80, ExtVolumes: []string{"/etc"}},
		{Service: "web", Port: 80, ExtVolumes: []string{""}},
		{Service: "web", Port: 80, ExtVolumes: []string{"ingrest-*"}},
		{Service: "web", Port: 80, ExtNetworks: []string{"host"}},
		{Service: "web", Port: 80, ExtNetworks: []string{" "}},
		{Service: "web", Port: 80, ExtNetworks: []string{"a\nb"}},
	} {
		if err := bad.normalizeCompose(); err == nil {
			t.Fatalf("%v %v passed", bad.ExtVolumes, bad.ExtNetworks)
		}
	}
	run.Port = 80
	if err := run.normalizeKind(false); err != nil || run.ExtVolumes != nil || run.ExtNetworks != nil {
		t.Fatalf("container app: %v %v %v", run.ExtVolumes, run.ExtNetworks, err)
	}
}

func TestExternalSequence(t *testing.T) {
	r := newComposeRig(t)
	ctx := t.Context()
	files := map[string]string{"compose.yml": composeYAML, "conf/a": "1\n"}
	joined := map[string]string{"conf/a": "1\n", "compose.yml": strings.Replace(composeYAML, "      - ./data:/data\n", "      - ./data:/data\n      - pg:/pg\n    networks: [default, proxy]\n", 1) +
		"volumes:\n  pg:\n    external: true\n    name: ingrest-pg-main\nnetworks:\n  proxy:\n    external: true\n"}
	run := func() AppRun {
		t.Helper()
		sp, err := r.svc.spec(r.row(t))
		if err != nil {
			t.Fatal(err)
		}
		return sp.Run
	}
	edit := func(f func(*AppRun)) {
		t.Helper()
		sp, err := r.svc.spec(r.row(t))
		if err != nil {
			t.Fatal(err)
		}
		f(&sp.Run)
		if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(f func(*AppRun)) {
		t.Helper()
		a := r.row(t)
		sp, err := r.svc.spec(a)
		if err != nil {
			t.Fatal(err)
		}
		f(&sp.Run)
		raw, err := json.Marshal(sp)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.svc.deps.Store.Q.SetAppSpec(ctx, db.SetAppSpecParams{Spec: string(raw), UpdatedAt: nextStamp(a.UpdatedAt), ID: a.ID, Base: a.UpdatedAt}); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	keep := func(older bool) {
		t.Helper()
		if older {
			stored(func(a *AppRun) { a.ExtVolumes, a.ExtNetworks = nil, nil })
		}
		if err := r.svc.KeepExternal(ctx); err != nil {
			t.Fatal(err)
		}
		if got := run(); got.ExtVolumes == nil || got.ExtNetworks == nil {
			t.Fatalf("still undecided: %#v %#v", got.ExtVolumes, got.ExtNetworks)
		}
	}
	lists := func(step string, volumes, networks []string) {
		t.Helper()
		if got := run(); !slices.Equal(got.ExtVolumes, volumes) || !slices.Equal(got.ExtNetworks, networks) {
			t.Fatalf("%s: %v %v", step, got.ExtVolumes, got.ExtNetworks)
		}
	}
	deploy := func(step string, from db.AppRelease, ok bool) db.AppRelease {
		t.Helper()
		before := r.row(t).CurrentRelease
		rel, j := r.deployFrom(t, from.ID)
		if (j.Status == jobs.StatusSucceeded) != ok {
			t.Fatalf("%s: %s %s", step, j.Status, rel.Error)
		}
		if !ok && (r.row(t).CurrentRelease != before || !strings.Contains(rel.Error, "outside the app")) {
			t.Fatalf("%s: live %s, was %s: %s", step, r.row(t).CurrentRelease, before, rel.Error)
		}
		r.check(t, step)
		return rel
	}

	plain, foreign := r.seedCompose(t, "1-aaaa", files), r.seedCompose(t, "2-bbbb", joined)
	edit(func(a *AppRun) { a.Keep = 20 })
	keep(false)
	deploy("own files", plain, true)
	deploy("names nobody allowed", foreign, false)
	edit(func(a *AppRun) { a.ExtVolumes = []string{"ingrest-pg-main"} })
	deploy("only the volume allowed", foreign, false)
	edit(func(a *AppRun) { a.ExtNetworks = []string{"proxy"} })
	deploy("both allowed", foreign, true)

	edit(func(a *AppRun) { a.ExtVolumes, a.ExtNetworks = nil, nil })
	lists("a save from a controller without the lists", []string{"ingrest-pg-main"}, []string{"proxy"})
	keep(true)
	lists("the first start after the update", []string{"ingrest-pg-main"}, []string{"proxy"})
	deploy("a kept app deploys again", foreign, true)
	edit(func(a *AppRun) { a.ExtVolumes, a.ExtNetworks = []string{}, []string{} })
	keep(false)
	lists("the admin took the names back", nil, nil)
	deploy("after the names were taken back", foreign, false)

	own := r.seedCompose(t, "3-cccc", map[string]string{"conf/a": "1\n", "compose.yml": strings.Replace(composeYAML, "      - ./data:/data\n", "      - ./data:/data\n    networks: [ingrest-network, odd]\n", 1) +
		"networks:\n  odd:\n    external: true\n    name: team$$net\n---\nnetworks:\n  ingrest-network:\n    external: true\n    name: proxy-${MODE:?}\n"})
	edit(func(a *AppRun) { a.ExtNetworks = []string{"proxy-prod", "team$net"} })
	deploy("a repo network under the panel key", own, true)
	keep(true)
	lists("names as Docker knows them", nil, []string{"proxy-prod", "team$net"})
	deploy("the kept names deploy", own, true)
	m, _, err := readComposeMeta(cur(t, r, r.row(t)).Path)
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(m.Source, "compose.yml")
	if err := os.Rename(saved, saved+".gone"); err != nil {
		t.Fatal(err)
	}
	keep(true)
	lists("the source is gone, the other names stay", nil, []string{"team$net"})
	if err := os.Rename(saved+".gone", saved); err != nil {
		t.Fatal(err)
	}

	edit(func(a *AppRun) { a.ExtNetworks, a.Network = []string{}, "ingrest-pg-old" })
	deploy("with an app network", plain, true)
	keep(true)
	lists("the app network is not in the list", nil, nil)
	edit(func(a *AppRun) { a.Network = "ingrest-pg-new" })
	keep(true)
	lists("the former app network after a change", nil, nil)
	edit(func(a *AppRun) { a.Network = "" })
	keep(true)
	lists("the former app network after it was cleared", nil, nil)

	edit(func(a *AppRun) { a.HostAccess = true })
	keep(true)
	lists("own files under host access", nil, nil)
	deploy("with host access", foreign, true)
	keep(false)
	lists("host access allows nothing for later", nil, nil)
	keep(true)
	edit(func(a *AppRun) { a.HostAccess = false })
	lists("an older app keeps its names when host access goes", []string{"ingrest-pg-main"}, []string{"proxy"})
	deploy("the kept names without host access", foreign, true)
	sp, err := r.svc.spec(r.row(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"git@github.com:acme/other.git", "ssh://git@git.example.com:2222/acme/shop.git", "ssh://git@git.example.com:2223/acme/shop.git", "bob@git.example.com:shop.git", "alice@git.example.com:shop.git"} {
		sp.Source.URL, sp.Run.ExtVolumes, sp.Run.ExtNetworks = url, nil, nil
		if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
			t.Fatal(err)
		}
		lists("another repository starts with none: "+url, nil, nil)
		edit(func(a *AppRun) { a.ExtVolumes = []string{"ingrest-pg-main"} })
	}
	edit(func(a *AppRun) { a.ExtVolumes = []string{} })
	keep(false)
	lists("and stays without them", nil, nil)
	deploy("back to own files", plain, true)
	keep(true)
	lists("own files need no list", nil, nil)
}

func TestKeepExternalRetries(t *testing.T) {
	r := newComposeRig(t)
	ctx := t.Context()
	q := r.svc.deps.Store.Q
	other, err := r.svc.Create(ctx, AppInput{Name: "other", Spec: AppSpec{Source: AppSource{URL: "https://example.com/a/b.git", Auth: "none", Trigger: "manual"}, Build: AppBuild{Builder: BuilderCompose, Compose: "compose.yml"}, Run: AppRun{Service: "web", Port: 80}}})
	if err != nil {
		t.Fatal(err)
	}
	from := r.seedCompose(t, "1-aaaa", map[string]string{"conf/a": "1\n", "compose.yml": composeYAML + "networks:\n  default:\n    external: true\n    name: proxy\n"})
	sp, err := r.svc.spec(r.row(t))
	if err != nil {
		t.Fatal(err)
	}
	sp.Run.ExtNetworks = []string{"proxy"}
	if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
		t.Fatal(err)
	}
	if rel, j := r.deployFrom(t, from.ID); j.Status != jobs.StatusSucceeded {
		t.Fatalf("%s %s", j.Status, rel.Error)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := r.svc.deps.Store.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	networks := func(id string) []string {
		t.Helper()
		a, err := q.GetApp(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		sp, err := r.svc.spec(a)
		if err != nil {
			t.Fatal(err)
		}
		return sp.Run.ExtNetworks
	}
	live := r.row(t).CurrentRelease
	release := func(id string) {
		t.Helper()
		if err := q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: id, ID: r.app.ID}); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct{ fail, heal func() }{
		"no release": {func() { release("gone") }, func() { release(live) }},
		"no write": {
			func() {
				exec("CREATE TRIGGER refuse BEFORE UPDATE ON apps WHEN old.name = 'shop' BEGIN SELECT RAISE(ABORT, 'busy'); END")
			},
			func() { exec("DROP TRIGGER refuse") },
		},
	} {
		exec("UPDATE apps SET spec = json_remove(spec, '$.run.external_volumes', '$.run.external_networks')")
		c.fail()
		if err := r.svc.KeepExternal(ctx); err == nil || !strings.Contains(err.Error(), "app shop") {
			t.Fatalf("%s: %v", name, err)
		}
		if got := networks(r.app.ID); got != nil {
			t.Fatalf("%s: decided without its release: %v", name, got)
		}
		if name == "no release" {
			sp, err := r.svc.spec(r.row(t))
			if err != nil {
				t.Fatal(err)
			}
			sp.Run.Keep++
			if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
				t.Fatal(err)
			}
			if got := networks(r.app.ID); got != nil {
				t.Fatalf("a save decided for the admin: %v", got)
			}
			sp.Run.ExtVolumes = []string{"media"}
			if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
				t.Fatal(err)
			}
		}
		if got := networks(other.ID); got == nil {
			t.Fatalf("%s: one app held the others", name)
		}
		c.heal()
		if err := r.svc.KeepExternal(ctx); err != nil {
			t.Fatal(err)
		}
		if got := networks(r.app.ID); !slices.Equal(got, []string{"proxy"}) {
			t.Fatalf("%s: the next start: %v", name, got)
		}
	}
}

func TestNetworkDriverSequence(t *testing.T) {
	r := newComposeRig(t)
	ctx := t.Context()
	lan := strings.Replace(composeYAML, "      - ./data:/data\n", "      - ./data:/data\n    networks: [default, lan]\n", 1) +
		"networks:\n  lan:\n    driver: macvlan\n    driver_opts:\n      parent: eth0\n"
	plain := r.seedCompose(t, "1-aaaa", map[string]string{"compose.yml": composeYAML, "conf/a": "1\n"})
	direct := r.seedCompose(t, "2-bbbb", map[string]string{"compose.yml": lan, "conf/a": "1\n"})
	for _, st := range []struct {
		name string
		host bool
		from db.AppRelease
		ok   bool
	}{
		{"own networks", false, plain, true},
		{"macvlan", false, direct, false},
		{"macvlan with host access", true, direct, true},
		{"host access taken back", false, direct, false},
		{"back to own networks", false, plain, true},
	} {
		sp, err := r.svc.spec(r.row(t))
		if err != nil {
			t.Fatal(err)
		}
		sp.Run.HostAccess, sp.Run.Keep = st.host, 20
		if _, err := r.svc.Update(ctx, r.app.ID, AppInput{Name: "shop", Spec: sp}); err != nil {
			t.Fatal(err)
		}
		before := r.row(t).CurrentRelease
		rel, j := r.deployFrom(t, st.from.ID)
		if (j.Status == jobs.StatusSucceeded) != st.ok {
			t.Fatalf("%s: %s %s", st.name, j.Status, rel.Error)
		}
		if !st.ok && (r.row(t).CurrentRelease != before || !strings.Contains(rel.Error, "network driver macvlan") || !strings.Contains(rel.Error, "host access")) {
			t.Fatalf("%s: live %s, was %s: %s", st.name, r.row(t).CurrentRelease, before, rel.Error)
		}
		r.check(t, st.name)
	}
}
