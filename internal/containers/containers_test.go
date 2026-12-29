package containers

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/network"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func inspect() container.InspectResponse {
	port := network.MustParsePort("8080/tcp")
	return container.InspectResponse{
		ID:      "abc123",
		Name:    "/web",
		Created: "2026-10-20T10:00:00.5Z",
		Image:   "sha256:feed",
		State: &container.State{
			Status:    "running",
			StartedAt: "2026-10-22T10:00:00Z", FinishedAt: "0001-01-01T00:00:00Z",
			Health: &container.Health{Status: container.Unhealthy, FailingStreak: 3},
		},
		Config: &container.Config{
			Image:  "ghcr.io/acme/web:1.2",
			Labels: map[string]string{LabelProject: "shop", LabelService: "web", "ingrest.http.upstreams.shop_app.port": "8080"},
			Env:    []string{"TZ=UTC", "SECRET=x"},
		},
		HostConfig: &container.HostConfig{
			NetworkMode:   "bridge",
			RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
			Resources:     container.Resources{Memory: 512 << 20, NanoCPUs: 1_500_000_000},
		},
		NetworkSettings: &container.NetworkSettings{
			Ports: network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "18080"}}},
			Networks: map[string]*network.EndpointSettings{
				"shop_default": {IPAddress: netip.MustParseAddr("172.20.0.4"), Aliases: []string{"web"}},
			},
		},
	}
}

func TestSummary(t *testing.T) {
	s := NewService(nil, nil, Deps{})
	sites := []SiteInfo{
		{ID: "s1", Name: "shop", Domain: "shop.example.com", Discovery: []string{"shop_app"}},
		{ID: "s2", Name: "crm", Ports: loopback(18080)},
		{ID: "s3", Name: "other", Ports: loopback(9000)},
	}
	c := s.summary("docker", inspect(), sites)
	if c.Name != "web" || c.Image != "ghcr.io/acme/web:1.2" || c.State != "running" || c.Health != "unhealthy" || c.FailingStreak != 3 {
		t.Fatalf("summary %+v", c)
	}
	if c.Stack != "shop" || c.Service != "web" || c.System || c.StartedAt == nil || c.FinishedAt != nil || c.CreatedAt.IsZero() {
		t.Fatalf("labels and times %+v", c)
	}
	if c.MemoryLimit != 512<<20 || c.CPULimit != 1.5 || c.RestartPolicy != "unless-stopped" {
		t.Fatalf("limits %+v", c)
	}
	if len(c.Ports) != 1 || c.Ports[0] != (ContainerPortItem{Private: 8080, Public: 18080, IP: "127.0.0.1", Protocol: "tcp"}) {
		t.Fatalf("ports %+v", c.Ports)
	}
	stopped := inspect()
	stopped.NetworkSettings.Ports = nil
	stopped.Config.ExposedPorts = network.PortSet{network.MustParsePort("9000/tcp"): {}}
	stopped.HostConfig.PortBindings = network.PortMap{network.MustParsePort("8080/tcp"): {{HostPort: "18080"}}}
	if p := s.summary("docker", stopped, nil).Ports; len(p) != 2 || p[0].Public != 18080 || p[1] != (ContainerPortItem{Private: 9000, Protocol: "tcp"}) {
		t.Fatalf("stopped ports %+v", p)
	}
	if len(c.Networks) != 1 || c.Networks[0].IP != "172.20.0.4" {
		t.Fatalf("networks %+v", c.Networks)
	}
	if len(c.Sites) != 2 || c.Sites[0].Via != "discovery" || c.Sites[1].ID != "s2" || c.Sites[1].Via != "port" {
		t.Fatalf("sites %+v", c.Sites)
	}
}

func TestRestartLoop(t *testing.T) {
	s := NewService(nil, nil, Deps{})
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	for i := range 3 {
		now = now.Add(time.Duration(i) * time.Minute)
		s.noteDie("abc123")
	}
	c := s.summary("docker", inspect(), nil)
	if c.RecentDies != 3 || !c.RestartLoop {
		t.Fatalf("loop %+v", c)
	}
	now = now.Add(11 * time.Minute)
	if c := s.summary("docker", inspect(), nil); c.RecentDies != 0 || c.RestartLoop {
		t.Fatalf("window %+v", c)
	}
	ins := inspect()
	ins.HostConfig.RestartPolicy.Name = "no"
	for range 3 {
		s.noteDie("abc123")
	}
	if c := s.summary("docker", ins, nil); c.RestartLoop {
		t.Fatal("manual restarts are not a loop")
	}
	ins.State.Status = "restarting"
	if c := s.summary("docker", ins, nil); !c.RestartLoop {
		t.Fatal("restarting state is a loop")
	}
	s.forget("abc123")
	if s.recentDies("abc123") != 0 {
		t.Fatal("forget")
	}
}

func TestStatsItem(t *testing.T) {
	st := container.StatsResponse{
		CPUStats:    container.CPUStats{CPUUsage: container.CPUUsage{TotalUsage: 3_000_000_000}, SystemUsage: 20_000_000_000, OnlineCPUs: 4},
		MemoryStats: container.MemoryStats{Usage: 300 << 20, Limit: 1 << 40, Stats: map[string]uint64{"inactive_file": 100 << 20}},
		Networks:    map[string]container.NetworkStats{"eth0": {RxBytes: 10, TxBytes: 20}, "eth1": {RxBytes: 1, TxBytes: 2}},
		BlkioStats:  container.BlkioStats{IoServiceBytesRecursive: []container.BlkioStatEntry{{Op: "Read", Value: 5}, {Op: "write", Value: 7}}},
		PidsStats:   container.PidsStats{Current: 9},
	}
	item := toStatsItem("x", st, cpuSample{total: 2_000_000_000, system: 10_000_000_000}, 8<<30)
	if item.CPU != 40 || item.Memory != 200<<20 || item.MemoryLimit != 8<<30 || item.NetRx != 11 || item.NetTx != 22 || item.BlockRead != 5 || item.BlockWrite != 7 || item.Pids != 9 {
		t.Fatalf("stats %+v", item)
	}
	if first := toStatsItem("x", st, cpuSample{}, 0); first.CPU != 0 || first.MemoryLimit != 1<<40 {
		t.Fatalf("first sample %+v", first)
	}
}

func frame(stream byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

func TestDemux(t *testing.T) {
	var raw bytes.Buffer
	raw.Write(frame(1, "2026-10-23T10:00:00.123456789Z hello\n2026-10-23T10:00:01Z par"))
	raw.Write(frame(1, "tial\n"))
	raw.Write(frame(2, "2026-10-23T10:00:02Z boom\r\n"))
	raw.Write(frame(1, "no timestamp"))
	var got []ContainerLogLine
	if err := demux(&raw, false, func(l ContainerLogLine) { got = append(got, l) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0].Text != "hello" || got[0].Time.Nanosecond() != 123456789 || got[1].Text != "partial" || got[2].Stream != "stderr" || got[2].Text != "boom" || got[3].Text != "no timestamp" || !got[3].Time.IsZero() {
		t.Fatalf("lines %+v", got)
	}
	got = nil
	if err := demux(strings.NewReader("2026-10-23T10:00:00Z tty line\n"), true, func(l ContainerLogLine) { got = append(got, l) }); err != nil || len(got) != 1 || got[0].Stream != "stdout" {
		t.Fatalf("tty %v %+v", err, got)
	}
}

func TestDocker(t *testing.T) {
	sock := os.Getenv("INGREST_TEST_RUNTIME_SOCKET")
	image := os.Getenv("INGREST_TEST_IMAGE")
	if sock == "" || image == "" {
		t.Skip("INGREST_TEST_RUNTIME_SOCKET and INGREST_TEST_IMAGE are not set")
	}
	ctx := t.Context()
	d := engine.NewDiscovery([]string{sock})
	defer d.Close()
	rt, err := d.Runtime(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	name := "ingrest-test-" + time.Now().Format("150405")
	id, err := rt.CreateContainer(ctx, engine.ContainerSpec{Name: name, Image: image, Cmd: []string{"sh", "-c", "echo out; echo err >&2; sleep 300"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.RemoveContainer(context.Background(), id) }()
	s := NewService(d, events.NewBroker(), Deps{})
	if _, err := s.Action(ctx, id, "start"); err != nil {
		t.Fatal(err)
	}
	testExec(t, s, id)
	list, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range list {
		if c.ID == id {
			found = c.State == "running"
		}
	}
	if !found {
		t.Fatalf("container not running in list")
	}
	time.Sleep(time.Second)
	text, _, err := s.Logs(ctx, id, time.Time{}, time.Time{}, "")
	if err != nil || !strings.Contains(string(text), "stdout out") || !strings.Contains(string(text), "stderr err") {
		t.Fatalf("logs %v %q", err, text)
	}
	lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	var lines []ContainerLogLine
	_ = s.FollowLogs(lctx, id, time.Time{}, func(b []ContainerLogLine) error { lines = append(lines, b...); return nil })
	cancel()
	if len(lines) != 2 {
		t.Fatalf("follow %+v", lines)
	}
	sctx, scancel := context.WithTimeout(ctx, 6*time.Second)
	var stats []ContainerStatsItem
	for items := range s.SubscribeStats(sctx) {
		stats = items
	}
	scancel()
	if len(stats) == 0 {
		t.Fatal("no stats")
	}
	env, err := s.Env(ctx, id)
	if err != nil || env["PATH"] == "" {
		t.Fatalf("env %v %v", err, env)
	}
	ins, err := s.Inspect(ctx, id)
	if err != nil || !strings.Contains(ins["Config"].(map[string]any)["Env"].([]any)[0].(string), "••••") {
		t.Fatalf("inspect %v", err)
	}
	for _, a := range []string{"pause", "unpause", "restart", "stop"} {
		c, err := s.Action(ctx, id, a)
		if err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		t.Logf("%s -> %s", a, c.State)
	}
	if _, err := s.Remove(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after remove: %v", err)
	}
}

func TestNormalizeImage(t *testing.T) {
	for in, want := range map[string]string{
		"nginx":                 "docker.io/library/nginx:latest",
		"nginx:1.29":            "docker.io/library/nginx:1.29",
		" ghcr.io/acme/app:v1 ": "ghcr.io/acme/app:v1",
		"registry.lan:5000/x/y": "registry.lan:5000/x/y:latest",
		"nginx@sha256:" + strings.Repeat("a", 64): "docker.io/library/nginx@sha256:" + strings.Repeat("a", 64),
	} {
		if got, err := NormalizeImage(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "foo//bar", "a b", "app:-tag"} {
		if _, err := NormalizeImage(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestIPAMConfig(t *testing.T) {
	old := hostNetworks
	hostNetworks = func() []netip.Prefix {
		return []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("10.8.0.0/24"), netip.MustParsePrefix("2001:db8::/64")}
	}
	t.Cleanup(func() { hostNetworks = old })
	for _, subnet := range []string{"172.30.0.0/16", "192.168.2.0/24", "10.9.0.0/16", "fd00:1::/64"} {
		if _, err := ipamConfig(subnet, ""); err != nil {
			t.Errorf("%s: %v", subnet, err)
		}
	}
	if c, err := ipamConfig("172.30.0.0/16", "172.30.0.1"); err != nil || c.Gateway.String() != "172.30.0.1" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, tc := range [][2]string{
		{"172.30.0.5/16", ""},
		{"nope", ""},
		{"172.30.0.0/16", "10.0.0.1"},
		{"0.0.0.0/1", ""},
		{"128.0.0.0/1", ""},
		{"203.0.113.0/24", ""},
		{"10.0.0.0/7", ""},
		{"2001:db8::/64", ""},
		{"192.168.1.128/25", ""},
		{"192.168.0.0/16", ""},
		{"10.8.0.0/16", ""},
		{"10.8.0.64/26", ""},
	} {
		if _, err := ipamConfig(tc[0], tc[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v: %v", tc, err)
		}
	}
}

func TestPullProgress(t *testing.T) {
	var lines []string
	var pcts []int
	now := time.Unix(0, 0)
	p := &pullProgress{
		logf:     func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) },
		progress: func(n int) { pcts = append(pcts, n) },
		layers:   map[string]*layerState{},
		now:      func() time.Time { return now },
	}
	msg := func(id, status string, cur, total int64) jsonstream.Message {
		m := jsonstream.Message{ID: id, Status: status}
		if total > 0 {
			m.Progress = &jsonstream.Progress{Current: cur, Total: total}
		}
		return m
	}
	p.handle(msg("1.29", "Pulling from library/nginx", 0, 0))
	p.handle(msg("aaaaaaaaaaaa", "Already exists", 0, 0))
	p.handle(msg("bbbbbbbbbbbb", "Pulling fs layer", 0, 0))
	p.handle(msg("bbbbbbbbbbbb", "Downloading", 50, 100))
	p.handle(msg("bbbbbbbbbbbb", "Downloading", 60, 100))
	now = now.Add(2 * time.Second)
	p.handle(msg("bbbbbbbbbbbb", "Downloading", 80, 100))
	p.handle(msg("bbbbbbbbbbbb", "Download complete", 0, 0))
	p.handle(msg("", "Digest: sha256:abc", 0, 0))
	want := []string{
		"1.29: Pulling from library/nginx", "aaaaaaaaaaaa: Already exists", "bbbbbbbbbbbb: Pulling fs layer",
		"bbbbbbbbbbbb: Downloading 50/100", "bbbbbbbbbbbb: Downloading 80/100", "bbbbbbbbbbbb: Download complete 100/100", "Digest: sha256:abc",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines %q", lines)
	}
	if !slices.Equal(pcts, []int{49, 59, 79, 99}) {
		t.Fatalf("progress %v", pcts)
	}
}

func TestRuntimeObjects(t *testing.T) {
	sock := os.Getenv("INGREST_TEST_RUNTIME_SOCKET")
	image := os.Getenv("INGREST_TEST_PULL_IMAGE")
	if sock == "" || image == "" {
		t.Skip("INGREST_TEST_RUNTIME_SOCKET and INGREST_TEST_PULL_IMAGE are not set")
	}
	ctx := t.Context()
	d := engine.NewDiscovery([]string{sock})
	defer d.Close()
	rt, err := d.Runtime(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	kind := string(rt.Kind())
	s := NewService(d, events.NewBroker(), Deps{})
	st := storetest.Open(t)
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobPull, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p PullParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return s.Pull(ctx, run, p)
	}})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	p := PullParams{Image: image, Runtime: kind}
	if err := s.CheckPull(ctx, &p); err != nil {
		t.Fatal(err)
	}
	j, err := runner.Submit(ctx, jobs.Spec{Kind: JobPull, Target: p.Image, Params: p})
	if err != nil {
		t.Fatal(err)
	}
	for !j.Done() {
		time.Sleep(200 * time.Millisecond)
		if j, err = runner.Get(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
	}
	logs, _ := runner.Logs(ctx, j.ID, 0, 1000)
	for _, l := range logs {
		t.Log(l.Line)
	}
	if j.Status != jobs.StatusSucceeded || j.Progress != 100 {
		t.Fatalf("pull %s %s", j.Status, j.Error)
	}
	imgs, err := s.ListImages(ctx)
	if err != nil || !slices.ContainsFunc(imgs, func(i ImageItem) bool { return slices.Contains(i.Tags, image) || slices.Contains(i.Tags, p.Image) }) {
		t.Fatalf("images %v %+v", err, imgs)
	}

	name := "ingrest-test-" + time.Now().Format("150405")
	n, err := s.CreateNetwork(ctx, NetworkSpec{Runtime: kind, Name: name, Subnet: "172.31.250.0/24", Gateway: "172.31.250.1"})
	if err != nil || len(n.Subnets) != 1 || n.Subnets[0].Gateway != "172.31.250.1" {
		t.Fatalf("network %+v %v", n, err)
	}
	v, err := s.CreateVolume(ctx, kind, name)
	if err != nil || v.Name != name {
		t.Fatalf("volume %+v %v", v, err)
	}
	if _, err := s.CreateVolume(ctx, kind, name); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate volume %v", err)
	}
	zero := time.Duration(0)
	plan, err := s.PrunePreview(ctx, PruneOptions{MinAge: &zero})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, c := range plan {
		for _, o := range c.Items {
			if o.Name == name {
				found[c.Key] = true
			}
		}
	}
	if !found[PruneNetworks] || !found[PruneVolumes] {
		t.Fatalf("prune preview %+v", plan)
	}
	nets, _ := s.ListNetworks(ctx)
	for _, n := range nets {
		if n.System && n.Name != "bridge" && n.Name != "host" && n.Name != "none" {
			t.Logf("system network %s", n.Name)
		}
	}
	if _, err := s.RemoveNetwork(ctx, kind, "bridge"); !errors.Is(err, ErrProtected) && !errors.Is(err, ErrNotFound) {
		t.Fatalf("bridge removal %v", err)
	}
	if _, err := s.RemoveNetwork(ctx, kind, name); err != nil {
		t.Fatal(err)
	}
	vols, err := s.ListVolumes(ctx)
	if err != nil || !slices.ContainsFunc(vols, func(v VolumeItem) bool { return v.Name == name }) {
		t.Fatalf("volumes %v", err)
	}
	if _, err := s.RemoveVolume(ctx, kind, name); err != nil {
		t.Fatal(err)
	}
	du, err := s.DiskUsage(ctx)
	if err != nil || len(du) != 1 || du[0].FsTotal == 0 || du[0].Images == 0 {
		t.Fatalf("disk usage %+v %v", du, err)
	}
	t.Logf("disk %+v", du[0])
}

func testExec(t *testing.T, s *Service, id string) {
	t.Helper()
	ctx := t.Context()
	sh, err := s.Shells(ctx, id)
	if err != nil || sh.Default == "" {
		t.Fatalf("shells = %+v %v", sh, err)
	}
	spec, err := s.Exec(ctx, id, "", "")
	if err != nil {
		t.Fatal(err)
	}
	proc, err := spec.Open(ctx, 90, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proc.Close() }()
	if _, err := proc.Write([]byte("stty size; echo mark-$((1+1)); exit 3\n")); err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(proc)
	if !strings.Contains(string(out), "20 90") || !strings.Contains(string(out), "mark-2") {
		t.Fatalf("exec output = %q", out)
	}
	code, err := proc.Wait(ctx)
	if err != nil || code != 3 {
		t.Fatalf("exit = %d %v", code, err)
	}
	if _, err := s.Exec(ctx, id, "relative", ""); err == nil {
		t.Fatal("relative shell accepted")
	}
}

func TestFormNormalize(t *testing.T) {
	f := ContainerForm{
		Runtime: "docker", Image: " ghcr.io/org/my_app:1.2 ",
		Ports:   []CtrFormPort{{ContainerPort: 8080}, {}, {HostIP: "127.0.0.1", HostPort: 9000, ContainerPort: 9000, Protocol: "udp"}},
		Env:     []CtrFormEnv{{Key: "TZ", Value: "UTC"}, {}, {Key: "TOKEN", Value: "s3cret", Secret: true}},
		Volumes: []CtrFormMount{{Source: "data", Target: "/data"}, {Target: ""}, {Target: "/cache"}, {Source: "/srv/conf", Target: "/etc/app", ReadOnly: true}},
		Memory:  "512M", Site: &CtrFormSite{Domain: "App.Example.com"},
	}
	if err := f.normalize(); err != nil {
		t.Fatal(err)
	}
	if f.Name != "my_app" || f.Restart != "unless-stopped" || len(f.Ports) != 2 || f.Ports[0].Protocol != "tcp" || len(f.Env) != 2 || len(f.Volumes) != 3 {
		t.Fatalf("normalized = %+v", f)
	}
	if f.Site.Domain != "app.example.com" || f.Site.Port != 8080 || f.Memory != "512m" {
		t.Fatalf("site/memory = %+v %s", f.Site, f.Memory)
	}
	args := ContainerForm{Runtime: "docker", Image: "nginx", Command: []string{"run", "--tag", ""}}
	if err := args.normalize(); err != nil || !slices.Equal(args.Command, []string{"run", "--tag", ""}) {
		t.Fatalf("command %q %v", args.Command, err)
	}
	blank := ContainerForm{Runtime: "docker", Image: "nginx", Command: []string{""}}
	if err := blank.normalize(); err != nil || blank.Command != nil {
		t.Fatalf("blank command %q %v", blank.Command, err)
	}
	both := ContainerForm{Runtime: "docker", Image: "nginx", Ports: []CtrFormPort{{HostIP: "0.0.0.0", HostPort: 80, ContainerPort: 80}, {HostIP: "::", HostPort: 80, ContainerPort: 80}}}
	if err := both.normalize(); err != nil {
		t.Fatalf("v4 and v6 on one port: %v", err)
	}
	compose := f.Compose(true)
	for _, want := range []string{"services:\n  my_app:", "image: ghcr.io/org/my_app:1.2", "127.0.0.1:9000:9000/udp", "expose:", "TOKEN: ${TOKEN}", "/srv/conf:/etc/app:ro", "memory: 512m", "ingrest.http.upstreams.my-app_app.port: \"8080\"", "data:\n    external: true"} {
		if !strings.Contains(compose, want) {
			t.Fatalf("compose lacks %q:\n%s", want, compose)
		}
	}
	opts, err := createOptions(f, imageRef(f.Image), map[string]string{"TOKEN": "s3cret"}, map[string]string{LabelSpec: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.Name != "my_app" || !slices.Contains(opts.Config.Env, "TOKEN=s3cret") || opts.HostConfig.Memory != 512<<20 || len(opts.HostConfig.Binds) != 2 || len(opts.Config.Volumes) != 1 {
		t.Fatalf("options = %+v %+v", opts.Config, opts.HostConfig)
	}
	if b := opts.HostConfig.PortBindings[network.MustParsePort("9000/udp")]; len(b) != 1 || b[0].HostPort != "9000" || b[0].HostIP.String() != "127.0.0.1" {
		t.Fatalf("bindings = %+v", opts.HostConfig.PortBindings)
	}
	if _, ok := opts.Config.ExposedPorts[network.MustParsePort("8080/tcp")]; !ok {
		t.Fatalf("exposed = %+v", opts.Config.ExposedPorts)
	}

	bad := []ContainerForm{
		{Runtime: "docker", Image: "nginx", Name: "-bad"},
		{Runtime: "docker", Image: "nginx", Ports: []CtrFormPort{{HostPort: 80, ContainerPort: 80}, {HostPort: 80, ContainerPort: 81}}},
		{Runtime: "docker", Image: "nginx", Ports: []CtrFormPort{{HostIP: "nope", HostPort: 80, ContainerPort: 80}}},
		{Runtime: "docker", Image: "nginx", Env: []CtrFormEnv{{Key: "1BAD"}}},
		{Runtime: "docker", Image: "nginx", Env: []CtrFormEnv{{Key: "A"}, {Key: "A"}}},
		{Runtime: "docker", Image: "nginx", Volumes: []CtrFormMount{{Source: "x", Target: "relative"}}},
		{Runtime: "docker", Image: "nginx", Volumes: []CtrFormMount{{Source: "../etc", Target: "/x"}}},
		{Runtime: "docker", Image: "nginx", Memory: "1m"},
		{Runtime: "docker", Image: "nginx", Site: &CtrFormSite{Domain: "example.com"}},
		{Runtime: "docker", Image: "nginx", Network: "host", Ports: []CtrFormPort{{ContainerPort: 80}}},
		{Runtime: "docker", Image: "Bad Image"},
		{Runtime: "docker", Image: "nginx", Ports: []CtrFormPort{{HostPort: 80, ContainerPort: 80}, {HostIP: "0.0.0.0", HostPort: 80, ContainerPort: 81}}},
		{Runtime: "docker", Image: "nginx", Ports: []CtrFormPort{{HostIP: "::", HostPort: 80, ContainerPort: 80}, {HostPort: 80, ContainerPort: 81}}},
	}
	for i, f := range bad {
		if err := f.normalize(); err == nil {
			t.Errorf("case %d accepted: %+v", i, f)
		}
	}
}

func TestFormHelpers(t *testing.T) {
	cases := map[string]string{"nginx:1.29": "nginx", "ghcr.io/org/Web.App:1": "Web.App", "localhost:5000/x/y@sha256:" + strings.Repeat("a", 64): "y"}
	for in, want := range cases {
		if got := DefaultName(in); got != want {
			t.Errorf("DefaultName(%q) = %q", in, got)
		}
	}
	if SiteName("My_App.v2") != "my-app-v2" {
		t.Errorf("SiteName = %q", SiteName("My_App.v2"))
	}
	f := ContainerForm{Runtime: "docker", Image: "nginx", Name: "x", Command: []string{"run", "--tag", ""}, Ports: []CtrFormPort{{HostIP: "::1", HostPort: 80, ContainerPort: 80}}, Env: []CtrFormEnv{{Key: "A", Value: "p$ss"}}}
	if err := f.normalize(); err != nil {
		t.Fatal(err)
	}
	compose := f.Compose(false)
	for _, want := range []string{"[::1]:80:80", "p$$ss"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose lacks %q:\n%s", want, compose)
		}
	}
	if imageRef("docker.io/library/nginx") != "nginx:latest" || imageRef("nginx:1.29") != "nginx:1.29" {
		t.Errorf("imageRef = %q %q", imageRef("docker.io/library/nginx"), imageRef("nginx:1.29"))
	}
	if n, err := parseMemory("1g"); err != nil || n != 1<<30 {
		t.Errorf("parseMemory = %d %v", n, err)
	}
}

func TestRuntimeCreate(t *testing.T) {
	sock := os.Getenv("INGREST_TEST_RUNTIME_SOCKET")
	image := os.Getenv("INGREST_TEST_IMAGE")
	if sock == "" || image == "" {
		t.Skip("INGREST_TEST_RUNTIME_SOCKET and INGREST_TEST_IMAGE are not set")
	}
	ctx := t.Context()
	d := engine.NewDiscovery([]string{sock})
	defer d.Close()
	rt, err := d.Runtime(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t)
	box, err := secrets.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(d, events.NewBroker(), Deps{Store: st, Box: box})
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobCreate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p CreateParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return s.RunCreate(ctx, run, p)
	}})
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	run := func(f ContainerForm, replace string) jobs.Job {
		t.Helper()
		if _, err := s.Plan(ctx, &f, replace); err != nil {
			t.Fatal(err)
		}
		params, err := s.Save(ctx, f, replace)
		if err != nil {
			t.Fatal(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobCreate, Target: f.Name, Params: params})
		if err != nil {
			t.Fatal(err)
		}
		for !j.Done() {
			time.Sleep(200 * time.Millisecond)
			if j, err = runner.Get(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
		}
		logs, _ := runner.Logs(ctx, j.ID, 0, 1000)
		for _, l := range logs {
			t.Log(l.Line)
		}
		return *j
	}
	name := "ingrest-create-" + time.Now().Format("150405")
	defer func() {
		if _, ins, err := s.find(context.Background(), name); err == nil {
			_, _ = s.Remove(context.Background(), ins.ID, true)
		}
	}()
	form := ContainerForm{
		Runtime: string(rt.Kind()), Name: name, Image: image, Restart: "no",
		Command: []string{"sh", "-c", "cat /data/token 2>/dev/null; echo $TOKEN > /data/token; exec sleep 300"},
		Env:     []CtrFormEnv{{Key: "TOKEN", Value: "abc", Secret: true}, {Key: "MODE", Value: "one"}},
		Volumes: []CtrFormMount{{Target: "/data"}},
		Memory:  "64m",
	}
	if j := run(form, ""); j.Status != jobs.StatusSucceeded {
		t.Fatalf("create %s %s", j.Status, j.Error)
	}
	got, err := s.Form(ctx, name)
	if err != nil || !got.Managed || got.Form.Env[0].Value != "" || got.Form.Env[1].Value != "one" {
		t.Fatalf("form = %+v %v", got, err)
	}
	env, err := s.Env(ctx, name)
	if err != nil || env["TOKEN"] != "abc" {
		t.Fatalf("env = %v %v", env, err)
	}
	_, before, _ := s.find(ctx, name)

	next := got.Form
	next.Env[1].Value = "two"
	if j := run(next, name); j.Status != jobs.StatusSucceeded {
		t.Fatalf("recreate %s %s", j.Status, j.Error)
	}
	_, after, err := s.find(ctx, name)
	if err != nil || after.ID == before.ID || after.State == nil || !after.State.Running {
		t.Fatalf("recreated = %v %+v", err, after.State)
	}
	env, _ = s.Env(ctx, name)
	if env["TOKEN"] != "abc" || env["MODE"] != "two" {
		t.Fatalf("env after recreate = %v", env)
	}
	if len(after.Mounts) != 1 || len(before.Mounts) != 1 || after.Mounts[0].Name != before.Mounts[0].Name {
		t.Fatalf("anonymous volume not carried: %+v -> %+v", before.Mounts, after.Mounts)
	}

	broken := next
	broken.Command = []string{"sh", "-c", "exit 4"}
	if j := run(broken, name); j.Status != jobs.StatusFailed {
		t.Fatalf("broken recreate %s", j.Status)
	}
	_, restored, err := s.find(ctx, name)
	if err != nil || restored.ID != after.ID || restored.State == nil || !restored.State.Running {
		t.Fatalf("rollback = %v %+v", err, restored.State)
	}
	if kept, err := s.Form(ctx, name); err != nil || slices.Contains(kept.Form.Command, "exit 4") || kept.Form.Env[1].Value != "two" {
		t.Fatalf("spec after rollback = %+v %v", kept, err)
	}
	list, _ := s.List(ctx)
	for _, c := range list {
		if strings.HasPrefix(c.Name, name+"-ingrest-old") || (c.Name != name && strings.HasPrefix(c.Name, name)) {
			t.Fatalf("leftover container %s", c.Name)
		}
	}
}

func TestReleaseImagesSurvivePrune(t *testing.T) {
	for tag, want := range map[string]bool{
		"ingrest-app/shop:3-abc":           true,
		"docker.io/ingrest-app/shop:3-abc": true,
		"ingrest-apple/shop:1":             false,
		"nginx:1.29":                       false,
	} {
		if got := releaseImage(tag); got != want {
			t.Errorf("%s: %v", tag, got)
		}
	}
}
