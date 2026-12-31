package containers

import (
	"errors"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func (r *rig) create(f ContainerForm) string {
	r.t.Helper()
	_, j, err := r.s.submitCreate(r.t.Context(), r.runner, f, "")
	if err != nil {
		r.t.Fatal(err)
	}
	if j = r.wait(j); j.Status != jobs.StatusSucceeded {
		r.t.Fatalf("create: %s", j.Error)
	}
	return f.Name
}

func volumeAt(c *container.InspectResponse, target string) string {
	for _, m := range c.Mounts {
		if m.Destination == target {
			return m.Name
		}
	}
	return ""
}

func TestRecreateKeepsImageVolumes(t *testing.T) {
	r := newRig(t)
	r.docker.image("postgres:17", fakeImage{volumes: map[string]struct{}{"/var/lib/postgresql/data": {}}})
	r.create(ContainerForm{Runtime: "docker", Name: "db", Image: "postgres:17", Env: []CtrFormEnv{{Key: "A", Value: "1"}}})
	const target = "/var/lib/postgresql/data"
	want := volumeAt(r.docker.get("db"), target)
	if want == "" {
		t.Fatal("no anonymous volume")
	}
	for _, v := range []string{"2", "3", "4"} {
		f := r.form("db")
		f.Env[0].Value = v
		r.mustRecreate(f, "db")
		c := r.docker.get("db")
		if got := volumeAt(c, target); got != want {
			t.Fatalf("step %s: volume %s, want %s", v, got, want)
		}
		if !slices.Contains(c.Config.Env, "A="+v) {
			t.Fatalf("step %s: env %v", v, c.Config.Env)
		}
	}
}

func TestVolumeNamesStayAcrossUpdatesAndRecreates(t *testing.T) {
	r := newRig(t)
	old := r.docker.image("img:1", fakeImage{})
	anon := hexID("anon")
	r.docker.add(container.InspectResponse{
		Name: "app", Image: old.id, Config: &container.Config{Image: "img:1"},
		HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Target: "/data"}}},
		Mounts:     []container.MountPoint{{Type: mount.TypeVolume, Name: anon, Destination: "/data", RW: true}},
	})
	step := func(name string) {
		t.Helper()
		if got := volumeAt(r.docker.get("app"), "/data"); got != anon {
			t.Fatalf("%s: volume %q", name, got)
		}
	}
	update := func() {
		t.Helper()
		r.docker.mu.Lock()
		r.docker.pulled = &fakeImage{id: "sha256:" + hexID(t.Name()+string(rune(r.docker.seq))), digests: []string{"x@sha256:" + hexID("next")}}
		r.docker.seq++
		r.docker.mu.Unlock()
		if j := r.update("app"); j.Status != jobs.StatusSucceeded {
			t.Fatalf("update: %s", j.Error)
		}
	}
	update()
	step("update")
	r.mustRecreate(r.form("app"), "app")
	step("recreate")
	update()
	step("second update")
}

func hardened(r *rig) *container.InspectResponse {
	img := r.docker.image("app:1", fakeImage{cmd: []string{"serve"}, env: []string{"PATH=/bin"}})
	stop, retry := 30, 3
	pids := int64(100)
	binds := network.PortMap{
		network.MustParsePort("8080/tcp"): {{HostPort: "18080"}},
		network.MustParsePort("80/tcp"):   {{HostPort: ""}},
		network.MustParsePort("81/tcp"):   {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: ""}},
		network.MustParsePort("90/sctp"):  {{HostPort: "9090"}},
	}
	return r.docker.add(container.InspectResponse{
		Name: "app", Image: img.id,
		Config: &container.Config{
			Image: "app:1", User: "1000", WorkingDir: "/srv", Hostname: "custom", Env: []string{"PATH=/bin", "TOKEN=abc"}, Cmd: []string{"serve"},
			Entrypoint: []string{"/app/run"}, StopSignal: "SIGQUIT", StopTimeout: &stop, Tty: true,
			Healthcheck: &container.HealthConfig{Test: []string{"CMD", "true"}},
			Labels:      map[string]string{"team": "a"},
		},
		HostConfig: &container.HostConfig{
			CapDrop: []string{"ALL"}, CapAdd: []string{"CAP_NET_BIND_SERVICE"}, ReadonlyRootfs: true, Privileged: true, SecurityOpt: []string{"no-new-privileges"},
			Tmpfs: map[string]string{"/run": ""}, Sysctls: map[string]string{"net.core.somaxconn": "1024"}, DNS: []netip.Addr{netip.MustParseAddr("9.9.9.9")},
			ExtraHosts: []string{"a:1.2.3.4"}, Init: new(true), ShmSize: 1 << 20, GroupAdd: []string{"video"}, Runtime: "runc",
			PidMode: "host", IpcMode: "shareable", UTSMode: "host", UsernsMode: "host", NetworkMode: "appnet",
			RestartPolicy: container.RestartPolicy{Name: "on-failure", MaximumRetryCount: retry},
			LogConfig:     container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "1m"}},
			Binds:         []string{"/:/host:ro"}, PortBindings: binds,
			Mounts: []mount.Mount{{Type: mount.TypeTmpfs, Target: "/cache"}},
			Resources: container.Resources{
				CgroupParent: "x.slice", CPUQuota: 50000, CPUPeriod: 100000, CPUShares: 512, Memory: 64 << 20, MemorySwap: 128 << 20, PidsLimit: &pids,
				Devices: []container.DeviceMapping{{PathOnHost: "/dev/dri", PathInContainer: "/dev/dri", CgroupPermissions: "rwm"}},
				Ulimits: []*container.Ulimit{{Name: "nofile", Soft: 10, Hard: 10}},
			},
		},
		Mounts: []container.MountPoint{{Type: mount.TypeBind, Source: "/", Destination: "/host"}, {Type: mount.TypeTmpfs, Destination: "/cache", RW: true}},
		NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{
			"appnet": {Aliases: []string{"web"}, IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: netip.MustParseAddr("10.0.0.9")}},
			"extra":  {Aliases: []string{"other"}},
		}},
	})
}

func assertHardened(t *testing.T, step string, want, got *container.InspectResponse) {
	t.Helper()
	wc, gc := want.Config, got.Config
	check := func(field string, ok bool) {
		t.Helper()
		if !ok {
			t.Errorf("%s: %s changed", step, field)
		}
	}
	check("user", gc.User == wc.User)
	check("workdir", gc.WorkingDir == wc.WorkingDir)
	check("hostname", gc.Hostname == wc.Hostname)
	check("entrypoint", slices.Equal(gc.Entrypoint, wc.Entrypoint))
	check("stop signal", gc.StopSignal == wc.StopSignal)
	check("stop timeout", gc.StopTimeout != nil && *gc.StopTimeout == *wc.StopTimeout)
	check("tty", gc.Tty == wc.Tty)
	check("healthcheck", reflect.DeepEqual(gc.Healthcheck, wc.Healthcheck))
	check("label", gc.Labels["team"] == "a")
	wh, gh := *want.HostConfig, *got.HostConfig
	wh.Binds, gh.Binds = slices.Clone(wh.Binds), slices.Clone(gh.Binds)
	slices.Sort(wh.Binds)
	slices.Sort(gh.Binds)
	wh.Mounts, gh.Mounts = nil, nil
	if !reflect.DeepEqual(wh, gh) {
		t.Errorf("%s: host config\nwant %+v\ngot  %+v", step, wh, gh)
	}
	if !slices.ContainsFunc(got.HostConfig.Mounts, func(m mount.Mount) bool { return m.Type == mount.TypeTmpfs && m.Target == "/cache" }) {
		t.Errorf("%s: tmpfs mount lost: %+v", step, got.HostConfig.Mounts)
	}
	for _, name := range []string{"appnet", "extra"} {
		ep := got.NetworkSettings.Networks[name]
		if ep == nil {
			t.Fatalf("%s: network %s lost", step, name)
		}
		if !reflect.DeepEqual(ep.Aliases, want.NetworkSettings.Networks[name].Aliases) {
			t.Errorf("%s: aliases of %s: %v", step, name, ep.Aliases)
		}
	}
	if ep := got.NetworkSettings.Networks["appnet"]; ep.IPAMConfig == nil || ep.IPAMConfig.IPv4Address != netip.MustParseAddr("10.0.0.9") {
		t.Errorf("%s: static ip lost", step)
	}
}

func TestRecreateExternalKeepsConfiguration(t *testing.T) {
	r := newRig(t)
	want := hardened(r)
	f := r.form("app")
	if err := f.normalize(); err != nil {
		t.Fatalf("the derived form must pass validation: %v", err)
	}
	if len(f.Ports) != 3 {
		t.Fatalf("ports %+v", f.Ports)
	}
	for i := range 3 {
		step := "no-op recreate " + string(rune('1'+i))
		r.mustRecreate(r.form("app"), "app")
		assertHardened(t, step, want, r.docker.get("app"))
	}
	next := r.form("app")
	next.Env = append(next.Env, CtrFormEnv{Key: "MODE", Value: "x"})
	r.mustRecreate(next, "app")
	got := r.docker.get("app")
	assertHardened(t, "env edit", want, got)
	if !slices.Contains(got.Config.Env, "MODE=x") || !slices.Contains(got.Config.Env, "TOKEN=abc") {
		t.Fatalf("env %v", got.Config.Env)
	}
	next = r.form("app")
	next.Memory = "1g"
	r.mustRecreate(next, "app")
	if c := r.docker.get("app"); c.HostConfig.Memory != 1<<30 || c.HostConfig.PidsLimit == nil {
		t.Fatalf("limits %+v", c.HostConfig.Resources)
	}
}

func TestRecreateEditsAreApplied(t *testing.T) {
	r := newRig(t)
	r.docker.image("app:1", fakeImage{cmd: []string{"serve"}})
	r.create(ContainerForm{
		Runtime: "docker", Name: "app", Image: "app:1", Restart: "no",
		Ports:   []CtrFormPort{{HostPort: 8080, ContainerPort: 80}},
		Env:     []CtrFormEnv{{Key: "KEEP", Value: "1"}, {Key: "DROP", Value: "2"}},
		Volumes: []CtrFormMount{{Source: "data", Target: "/data"}, {Source: "old", Target: "/old"}},
	})
	steps := []struct {
		name   string
		edit   func(*ContainerForm)
		assert func(*container.InspectResponse) bool
	}{
		{"remove env", func(f *ContainerForm) { f.Env = f.Env[:1] }, func(c *container.InspectResponse) bool {
			return !slices.Contains(c.Config.Env, "DROP=2") && slices.Contains(c.Config.Env, "KEEP=1")
		}},
		{"change port", func(f *ContainerForm) { f.Ports[0].HostPort = 8081 }, func(c *container.InspectResponse) bool {
			b := c.HostConfig.PortBindings[network.MustParsePort("80/tcp")]
			return len(b) == 1 && b[0].HostPort == "8081"
		}},
		{"remove port", func(f *ContainerForm) { f.Ports = nil }, func(c *container.InspectResponse) bool {
			_, exposed := c.Config.ExposedPorts[network.MustParsePort("80/tcp")]
			return len(c.HostConfig.PortBindings) == 0 && !exposed
		}},
		{"remove volume", func(f *ContainerForm) { f.Volumes = f.Volumes[:1] }, func(c *container.InspectResponse) bool {
			return volumeAt(c, "/old") == "" && volumeAt(c, "/data") == "data"
		}},
		{"read only", func(f *ContainerForm) { f.Volumes[0].ReadOnly = true }, func(c *container.InspectResponse) bool {
			return slices.Equal(c.HostConfig.Binds, []string{"data:/data:ro"})
		}},
		{"command", func(f *ContainerForm) { f.Command = []string{"other"} }, func(c *container.InspectResponse) bool {
			return slices.Equal(c.Config.Cmd, []string{"other"})
		}},
		{"command back", func(f *ContainerForm) { f.Command = nil }, func(c *container.InspectResponse) bool {
			return slices.Equal(c.Config.Cmd, []string{"serve"})
		}},
		{"restart", func(f *ContainerForm) { f.Restart = "on-failure" }, func(c *container.InspectResponse) bool {
			return c.HostConfig.RestartPolicy.MaximumRetryCount == 5
		}},
		{"limits", func(f *ContainerForm) { f.CPUs, f.Memory, f.PIDs = 2, "128m", 50 }, func(c *container.InspectResponse) bool {
			return c.HostConfig.NanoCPUs == 2e9 && c.HostConfig.Memory == 128<<20 && *c.HostConfig.PidsLimit == 50
		}},
		{"limits off", func(f *ContainerForm) { f.CPUs, f.Memory, f.PIDs = 0, "", 0 }, func(c *container.InspectResponse) bool {
			return c.HostConfig.NanoCPUs == 0 && c.HostConfig.Memory == 0 && c.HostConfig.PidsLimit == nil
		}},
	}
	for _, s := range steps {
		f := r.form("app")
		s.edit(&f)
		r.mustRecreate(f, "app")
		c := r.docker.get("app")
		if !s.assert(c) {
			t.Fatalf("%s: %+v %+v", s.name, c.Config, c.HostConfig)
		}
		if !c.State.Running || len(r.docker.names()) != 1 {
			t.Fatalf("%s: state %+v names %v", s.name, c.State, r.docker.names())
		}
	}
}

func TestRecreateDropsStaleSiteLabels(t *testing.T) {
	r := newRig(t, func(d *Deps) {
		d.Sites = func(ctx) ([]SiteInfo, error) {
			return []SiteInfo{{Name: "web", Domain: "a.example.com", Domains: []string{"a.example.com"}}}, nil
		}
	})
	r.docker.image("app:1", fakeImage{})
	r.create(ContainerForm{Runtime: "docker", Name: "web", Image: "app:1", Site: &CtrFormSite{Domain: "a.example.com", Port: 80}})
	label := siteLabel("web")
	if r.docker.get("web").Config.Labels[label] != "80" {
		t.Fatalf("labels %v", r.docker.get("web").Config.Labels)
	}
	f := r.form("web")
	f.Site = nil
	r.mustRecreate(f, "web")
	if _, ok := r.docker.get("web").Config.Labels[label]; ok {
		t.Fatal("label kept after the site was removed")
	}
	f = r.form("web")
	f.Site = &CtrFormSite{Domain: "a.example.com", Port: 80}
	r.mustRecreate(f, "web")
	f = r.form("web")
	f.Name = "renamed"
	f.Site.Domain = "b.example.com"
	r.mustRecreate(f, "web")
	labels := r.docker.get("renamed").Config.Labels
	if _, ok := labels[label]; ok || labels[siteLabel("renamed")] != "80" {
		t.Fatalf("labels after rename %v", labels)
	}
}

func TestDeriveReadsSiteOfExternalContainer(t *testing.T) {
	r := newRig(t, func(d *Deps) {
		d.Sites = func(ctx) ([]SiteInfo, error) { return []SiteInfo{{Name: "web", Domain: "a.example.com"}}, nil }
	})
	img := r.docker.image("app:1", fakeImage{})
	r.docker.add(container.InspectResponse{Name: "web", Image: img.id, Config: &container.Config{Image: "app:1", Labels: map[string]string{siteLabel("web"): "8080", "x": "y"}}})
	f := r.form("web")
	if f.Site == nil || f.Site.Domain != "a.example.com" || f.Site.Port != 8080 {
		t.Fatalf("site %+v", f.Site)
	}
	f.Site = nil
	r.mustRecreate(f, "web")
	labels := maps.Clone(r.docker.get("web").Config.Labels)
	if _, ok := labels[siteLabel("web")]; ok || labels["x"] != "y" {
		t.Fatalf("labels %v", labels)
	}
}

func TestRecreateUpdatesSiteAndRefusesClash(t *testing.T) {
	var servers []string
	r := newRig(t, func(d *Deps) {
		d.Sites = func(ctx) ([]SiteInfo, error) {
			return []SiteInfo{{ID: "s1", Name: "web", Domain: "a.example.com", Domains: []string{"a.example.com"}, Ports: loopback(8080)}, {ID: "s2", Name: "taken", Domain: "t.example.com", Domains: []string{"t.example.com"}}}, nil
		}
		d.Discovery = func(ctx) (string, error) { return "docker@edge", nil }
		d.EnsureSite = func(_ ctx, _, _, server, _ string) (string, error) {
			servers = append(servers, server)
			return "s1", nil
		}
	})
	r.docker.image("app:1", fakeImage{})
	r.create(ContainerForm{Runtime: "docker", Name: "web", Image: "app:1", Ports: []CtrFormPort{{HostIP: "127.0.0.1", HostPort: 8080, ContainerPort: 80}}, Site: &CtrFormSite{Domain: "a.example.com", Port: 80}})
	f := r.form("web")
	f.Ports[0].HostPort = 8081
	r.mustRecreate(f, "web")
	if !slices.Equal(servers, []string{"127.0.0.1:8080", "127.0.0.1:8081"}) {
		t.Fatalf("servers %v", servers)
	}
	clash := r.form("web")
	clash.Name, clash.Site.Domain = "taken", "b.example.com"
	if _, err := r.s.Plan(t.Context(), &clash, "web"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("plan: %v", err)
	}
}

func TestSpecAndParamsHoldNoEnvValues(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("app:1", fakeImage{})
	r.docker.add(container.InspectResponse{Name: "app", Image: img.id, Config: &container.Config{Image: "app:1", Env: []string{"DB_PASSWORD=hunter2"}}})
	check := func(step string) {
		t.Helper()
		for _, q := range []string{"SELECT coalesce(group_concat(params), '') FROM jobs", "SELECT coalesce(group_concat(spec), '') FROM container_specs"} {
			var text string
			if err := r.st.DB.QueryRowContext(t.Context(), q).Scan(&text); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(text, "hunter2") {
				t.Fatalf("%s: plaintext in %q: %s", step, q, text)
			}
		}
	}
	r.mustRecreate(r.form("app"), "app")
	check("first")
	f := r.form("app")
	if len(f.Env) != 1 || f.Env[0].Value != "hunter2" {
		t.Fatalf("form must still show the value: %+v", f.Env)
	}
	r.mustRecreate(f, "app")
	check("second")
	if c := r.docker.get("app"); !slices.Contains(c.Config.Env, "DB_PASSWORD=hunter2") {
		t.Fatalf("env %v", c.Config.Env)
	}
}

func TestCrossRuntimeRecreateAndNameClash(t *testing.T) {
	r := newRig(t)
	other := newFakeDocker(t)
	r.eng.set(fakeRuntime{name: "docker", cli: r.docker.cli}, fakeRuntime{name: "docker@rl1", cli: other.cli})
	img := r.docker.image("app:1", fakeImage{})
	other.image("app:1", fakeImage{id: img.id})
	c := r.docker.add(container.InspectResponse{Name: "app", Image: img.id, Config: &container.Config{Image: "app:1"}})
	r.docker.add(container.InspectResponse{Name: "other", Image: img.id, Config: &container.Config{Image: "app:1"}})
	moved := ContainerForm{Runtime: "docker@rl1", Name: "app", Image: "app:1"}
	var fe *fielderr.Error
	if _, err := r.s.Plan(t.Context(), &moved, c.ID); !errorsAs(err, &fe) || fe.Field != "runtime" {
		t.Fatalf("plan: %v", err)
	}
	clash := ContainerForm{Runtime: "docker", Name: "other", Image: "app:1"}
	if _, err := r.s.Plan(t.Context(), &clash, c.ID); !errorsIs(err, ErrNameTaken) || !errorsIs(err, ErrInvalid) {
		t.Fatalf("plan: %v", err)
	}
}

func TestPlanWarnsAboutDependents(t *testing.T) {
	r := newRig(t)
	img := r.docker.image("app:1", fakeImage{})
	c := r.docker.add(container.InspectResponse{Name: "app", Image: img.id, Config: &container.Config{Image: "app:1"}})
	r.docker.add(container.InspectResponse{Name: "sidecar", Image: img.id, HostConfig: &container.HostConfig{NetworkMode: container.NetworkMode("container:" + c.ID)}})
	r.docker.add(container.InspectResponse{Name: "vols", Image: img.id, HostConfig: &container.HostConfig{VolumesFrom: []string{"app:ro"}}})
	r.docker.add(container.InspectResponse{Name: "free", Image: img.id})
	f := r.form("app")
	plan, err := r.s.Plan(t.Context(), &f, "app")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.Warnings, "\n")
	if !strings.Contains(joined, "sidecar") || !strings.Contains(joined, "vols") || strings.Contains(joined, "free") {
		t.Fatalf("warnings %q", joined)
	}
}

func TestSiteCreateRefusesAnUnknownWebServerRuntime(t *testing.T) {
	var ensured int
	r := newRig(t, func(d *Deps) {
		d.Sites = func(ctx) ([]SiteInfo, error) { return nil, nil }
		d.Discovery = func(ctx) (string, error) { return "", errors.New("edge state unreadable") }
		d.EnsureSite = func(_ ctx, _, _, _, _ string) (string, error) {
			ensured++
			return "s1", nil
		}
	})
	r.docker.image("app:1", fakeImage{})
	f := ContainerForm{Runtime: "docker", Name: "web", Image: "app:1", Ports: []CtrFormPort{{HostIP: "127.0.0.1", HostPort: 8080, ContainerPort: 80}}, Site: &CtrFormSite{Domain: "a.example.com", Port: 80}}
	_, j, err := r.s.submitCreate(t.Context(), r.runner, f, "")
	if err == nil {
		j = r.wait(j)
		err = errors.New(j.Error)
		if j.Status == jobs.StatusSucceeded {
			err = nil
		}
	}
	if err == nil || !strings.Contains(err.Error(), "edge state unreadable") || ensured != 0 {
		t.Fatalf("a site was linked without knowing where the web server runs: %v, ensured %d", err, ensured)
	}
}
