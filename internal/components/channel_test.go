package components

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

var (
	sumA = strings.Repeat("a", 64)
	sumB = strings.Repeat("b", 64)
)

func ref(repoTag string) string { return repoTag + "@sha256:" + sumA }

var known = []Known{
	{Name: "postgres-18", Floor: ref("docker.io/library/postgres:18.7-alpine3.24"), Major: 18, Instance: true},
	{Name: "pgbouncer", Floor: ref("ghcr.io/cloudnative-pg/pgbouncer:1.26.1-202611121015-trixie"), Instance: true},
	{Name: "trivy", Floor: ref("ghcr.io/aquasecurity/trivy:0.76.2")},
	{Name: "restic", Floor: "0.19.1", Tool: true},
}

func newChannel(t *testing.T, fetch func() ([]byte, error)) *Service {
	t.Helper()
	st := storetest.Open(t)
	return New(Deps{
		Store: st, Known: known, Panel: "0.2.0",
		Channel: func(context.Context) (Source, error) {
			return Source{Base: "https://example.invalid", Channel: "stable"}, nil
		},
		Fetch: func(context.Context, Source) ([]byte, error) { return fetch() },
	})
}

func manifest(serial int64, entries ...Entry) []byte {
	raw, _ := json.Marshal(Manifest{Kind: ManifestKind, Serial: serial, Entries: entries})
	return raw
}

func img(name, repoTag string) Entry {
	tag := repoTag[strings.LastIndex(repoTag, ":")+1:]
	return Entry{Name: name, Version: strings.TrimPrefix(tag, "v"), Ref: ref(repoTag)}
}

func tool(name, version string, arches ...string) Entry {
	sums := map[string]string{}
	for _, a := range arches {
		sums[a] = sumB
	}
	return Entry{Name: name, Version: version, Tool: &ToolEntry{Version: version, SHA256: sums}}
}

func TestChannelEditSequence(t *testing.T) {
	var next []byte
	var fail error
	svc := newChannel(t, func() ([]byte, error) { return next, fail })
	t.Cleanup(func() { Use(nil) })
	Use(svc)
	ctx := t.Context()
	available := func() map[string]string {
		t.Helper()
		rows, err := svc.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			if r.Available != "" {
				out[r.Name] = r.Available
			}
		}
		return out
	}
	noDigest := img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0")
	noDigest.Ref = "ghcr.io/aquasecurity/trivy:0.77.0"
	wrongVersion := img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0")
	wrongVersion.Version = "0.78.0"
	tooNew := img("pgbouncer", "ghcr.io/cloudnative-pg/pgbouncer:1.26.2-202612010000-trixie")
	tooNew.MinPanel = "0.3.0"
	good := []Entry{
		img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0"),
		img("postgres-18", "docker.io/library/postgres:18.8-alpine3.25"),
		tool("restic", "0.19.2", "amd64", "arm64"),
	}
	bad := []Entry{
		img("postgres-18", "docker.io/library/postgres:19.1-alpine3.25"),
		img("pgbouncer", "ghcr.io/cloudnative-pg/pgbouncer:1.26.2-202612010000-bookworm"),
		img("trivy", "docker.io/evil/trivy:0.99.0"),
		img("tetragon", "quay.io/cilium/tetragon:v1.9.0"),
		tool("restic", "0.20.0", "amd64"),
		noDigest, wrongVersion, tooNew,
	}
	steps := []struct {
		name     string
		manifest []byte
		fail     error
		serial   int64
		err      string
		avail    map[string]string
		rejected int
	}{
		{"first check", manifest(2, append(slices.Clone(good), bad...)...), nil, 2, "", map[string]string{"trivy": "0.77.0", "restic": "0.19.2"}, len(bad)},
		{"replayed older manifest", manifest(1), nil, 2, "older than the accepted 2", map[string]string{"trivy": "0.77.0", "restic": "0.19.2"}, len(bad)},
		{"network down", nil, errors.New("timeout"), 2, "timeout", map[string]string{"trivy": "0.77.0", "restic": "0.19.2"}, len(bad)},
		{"wrong kind", []byte(`{"kind":"stable","serial":9}`), nil, 2, "kind", map[string]string{"trivy": "0.77.0", "restic": "0.19.2"}, len(bad)},
		{"same serial again", manifest(2, good[0]), nil, 2, "", map[string]string{"trivy": "0.77.0"}, 0},
		{"newer serial drops entries", manifest(3), nil, 3, "", map[string]string{}, 0},
	}
	for _, s := range steps {
		next, fail = s.manifest, s.fail
		st, err := svc.Check(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Serial != s.serial || !strings.Contains(st.Error, s.err) || (s.err == "") != (st.Error == "") || len(st.Rejected) != s.rejected {
			t.Fatalf("%s: serial %d error %q rejected %v", s.name, st.Serial, st.Error, st.Rejected)
		}
		if got := available(); !maps.Equal(got, s.avail) {
			t.Fatalf("%s: available %v, want %v", s.name, got, s.avail)
		}
		if Image("trivy", known[2].Floor) != known[2].Floor || ToolPin("restic", Tool{Version: "0.19.1"}).Version != "0.19.1" {
			t.Fatalf("%s: a checked component counts as applied", s.name)
		}
		if got := Image("postgres-18", known[0].Floor); got != ref("docker.io/library/postgres:18.8-alpine3.25") {
			t.Fatalf("%s: postgres-18 resolves to %s", s.name, got)
		}
		if got := Image("pgbouncer", known[1].Floor); got != known[1].Floor {
			t.Fatalf("%s: pgbouncer resolves to %s", s.name, got)
		}
	}
}

func TestInstanceComponentsAcceptedAtCheck(t *testing.T) {
	built := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var next []byte
	channel := "stable"
	svc := newChannel(t, func() ([]byte, error) { return next, nil })
	svc.d.Built = built
	svc.d.Channel = func(context.Context) (Source, error) {
		return Source{Base: "https://example.invalid", Channel: channel}, nil
	}
	t.Cleanup(func() { Use(nil) })
	Use(svc)
	ctx := t.Context()
	floor := known[0].Floor
	pg188 := img("postgres-18", "docker.io/library/postgres:18.8-alpine3.25")
	pg188b := rebuild("postgres-18", "docker.io/library/postgres:18.8-alpine3.25", sumB)
	pg189 := img("postgres-18", "docker.io/library/postgres:18.9-alpine3.25")
	floorRebuild := rebuild("postgres-18", "docker.io/library/postgres:18.7-alpine3.24", sumB)
	steps := []struct {
		name     string
		manifest []byte
		channel  string
		reload   bool
		want     string
	}{
		{"floor rebuild published before the build", manifestAt(1, built.Add(-time.Hour), floorRebuild), "stable", false, floor},
		{"floor rebuild published after the build", manifestAt(2, built.Add(time.Hour), floorRebuild), "stable", false, floorRebuild.Ref},
		{"newer minor", manifestAt(3, built.Add(2*time.Hour), pg188), "stable", false, pg188.Ref},
		{"entry dropped from the channel", manifestAt(4, built.Add(3*time.Hour)), "stable", false, pg188.Ref},
		{"restart", manifestAt(4, built.Add(3*time.Hour)), "stable", true, pg188.Ref},
		{"older minor offered again", manifestAt(5, built.Add(4*time.Hour), floorRebuild), "stable", false, pg188.Ref},
		{"rebuild of the applied minor", manifestAt(6, built.Add(5*time.Hour), pg188b), "stable", false, pg188b.Ref},
		{"same rebuild published earlier on beta", manifestAt(1, built.Add(time.Hour), pg188), "beta", false, pg188b.Ref},
		{"next minor on beta", manifestAt(2, built.Add(6*time.Hour), pg189), "beta", false, pg189.Ref},
	}
	for _, s := range steps {
		next, channel = s.manifest, s.channel
		if _, err := svc.Check(ctx); err != nil {
			t.Fatal(err)
		}
		if s.reload {
			fresh := New(svc.d)
			if err := fresh.Load(ctx); err != nil {
				t.Fatal(err)
			}
			svc = fresh
			Use(svc)
		}
		if got := Image("postgres-18", floor); got != s.want {
			t.Fatalf("%s: postgres-18 resolves to %s, want %s", s.name, got, s.want)
		}
		if got := Image("trivy", known[2].Floor); got != known[2].Floor {
			t.Fatalf("%s: trivy moved to %s", s.name, got)
		}
		rows, err := svc.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Instance && r.Available != "" {
				t.Fatalf("%s: instance row %s still offers %s", s.name, r.Name, r.Available)
			}
		}
		st, err := svc.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Previous) != 0 || len(st.Bad) != 0 {
			t.Fatalf("%s: instance acceptance touched previous %v or bad %v", s.name, st.Previous, st.Bad)
		}
	}
}

func TestAppliedComponentsResolve(t *testing.T) {
	next := manifest(4, img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0"), img("trivy", "ghcr.io/aquasecurity/trivy:0.78.0"))
	svc := newChannel(t, func() ([]byte, error) { return next, nil })
	t.Cleanup(func() { Use(nil) })
	ctx := t.Context()
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := svc.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.Applied = map[string]Entry{
		"trivy":  img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0"),
		"restic": tool("restic", "0.19.2", "amd64", "arm64"),
		"evil":   img("evil", "docker.io/evil/x:1.0"),
	}
	newerPanel := img("pgbouncer", "ghcr.io/cloudnative-pg/pgbouncer:1.26.2-202611201015-trixie")
	newerPanel.MinPanel = "0.3.0"
	st.Applied["pgbouncer"] = newerPanel
	if err := svc.save(ctx, st); err != nil {
		t.Fatal(err)
	}
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	Use(svc)
	if got := Image("trivy", known[2].Floor); got != ref("ghcr.io/aquasecurity/trivy:0.77.0") {
		t.Fatalf("trivy %s", got)
	}
	if got := ToolPin("restic", Tool{Version: "0.19.1", SHA256: map[string]string{"amd64": sumA}}); got.Version != "0.19.2" || got.SHA256["arm64"] != sumB {
		t.Fatalf("restic %+v", got)
	}
	if got := Image("pgbouncer", known[1].Floor); got != known[1].Floor {
		t.Fatalf("an entry for a newer panel stayed in use after a panel rollback: %s", got)
	}
	st.Entries = append(st.Entries, newerPanel)
	if c, _, ok := svc.candidate(known[1], st, Entry{Ref: known[1].Floor}, false, true); ok {
		t.Fatalf("an entry for a newer panel offered after a panel rollback: %+v", c)
	}
	rows, err := svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Name == "trivy" && (r.Current != "0.77.0" || r.Available != "0.78.0") {
			t.Fatalf("trivy row %+v", r)
		}
		if r.Name == "restic" && (r.Current != "0.19.2" || r.Available != "") {
			t.Fatalf("restic row %+v", r)
		}
	}
}

func TestCheckWithoutChannelKeyRecordsNoError(t *testing.T) {
	svc := newChannel(t, func() ([]byte, error) { t.Fatal("fetched without a channel"); return nil, nil })
	svc.d.Channel = func(context.Context) (Source, error) { return Source{}, ErrNotConfigured }
	stale := &State{Entries: []Entry{}, Error: "components manifest: offline"}
	if err := svc.save(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		st, err := svc.Check(t.Context())
		if err != nil || st.Error != "" || st.CheckedAt != nil {
			t.Fatalf("check without a key: %+v %v", st, err)
		}
		if err := svc.Task().Run(t.Context(), false); err != nil {
			t.Fatalf("task without a key: %v", err)
		}
	}
}

func manifestAt(serial int64, at time.Time, entries ...Entry) []byte {
	raw, _ := json.Marshal(Manifest{Kind: ManifestKind, Serial: serial, PublishedAt: at, Entries: entries})
	return raw
}

func rebuild(name, repoTag, sum string) Entry {
	e := img(name, repoTag)
	e.Ref = repoTag + "@sha256:" + sum
	return e
}

func TestRebuildsAndChannelSwitch(t *testing.T) {
	built := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var next []byte
	channel, files := "stable", []string{}
	svc := newChannel(t, func() ([]byte, error) { return next, nil })
	svc.d.Built = built
	svc.d.Channel = func(context.Context) (Source, error) {
		return Source{Base: "https://example.invalid", Channel: channel}, nil
	}
	svc.d.Fetch = func(_ context.Context, src Source) ([]byte, error) {
		files = append(files, FileFor(src.Channel))
		return next, nil
	}
	t.Cleanup(func() { Use(nil) })
	Use(svc)
	ctx := t.Context()
	floor := known[2].Floor
	sumC := strings.Repeat("c", 64)
	b := rebuild("trivy", "ghcr.io/aquasecurity/trivy:0.76.2", sumB)
	c := rebuild("trivy", "ghcr.io/aquasecurity/trivy:0.76.2", sumC)
	row := func() Status {
		t.Helper()
		rows, err := svc.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Name == "trivy" {
				return r
			}
		}
		t.Fatal("no trivy row")
		return Status{}
	}
	apply := func(e Entry) {
		t.Helper()
		st, err := svc.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range st.Entries {
			if x.Ref == e.Ref {
				e = x
			}
		}
		st.Applied = map[string]Entry{"trivy": e}
		if err := svc.save(ctx, st); err != nil {
			t.Fatal(err)
		}
		if err := svc.Load(ctx); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		name     string
		manifest []byte
		channel  string
		apply    *Entry
		avail    string
		rebuild  bool
		image    string
	}{
		{"rebuild published before this build", manifestAt(10, built.Add(-time.Hour), b), "stable", nil, "", false, floor},
		{"rebuild published after this build", manifestAt(11, built.Add(time.Hour), b), "stable", nil, "0.76.2", true, floor},
		{"rebuild installed", nil, "stable", &b, "", false, b.Ref},
		{"same digest in a newer manifest", manifestAt(12, built.Add(2*time.Hour), b), "stable", nil, "", false, b.Ref},
		{"another rebuild in a newer manifest", manifestAt(13, built.Add(3*time.Hour), c), "stable", nil, "0.76.2", true, b.Ref},
		{"switch to beta resets the serial", manifestAt(5, built.Add(4*time.Hour), c), "beta", nil, "0.76.2", true, b.Ref},
		{"newer version on beta", manifestAt(6, built.Add(5*time.Hour), img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0")), "beta", nil, "0.77.0", false, b.Ref},
	}
	for _, s := range steps {
		channel = s.channel
		if s.manifest != nil {
			next = s.manifest
			st, err := svc.Check(ctx)
			if err != nil || st.Error != "" || st.Channel != s.channel {
				t.Fatalf("%s: check %+v %v", s.name, st, err)
			}
		}
		if s.apply != nil {
			apply(*s.apply)
		}
		if r := row(); r.Available != s.avail || r.Rebuild != s.rebuild {
			t.Fatalf("%s: row %+v", s.name, r)
		}
		if got := Image("trivy", floor); got != s.image {
			t.Fatalf("%s: image %s", s.name, got)
		}
	}
	if !slices.Equal(files[len(files)-2:], []string{BetaFile, BetaFile}) || files[0] != File {
		t.Fatalf("fetched files %v", files)
	}
	st, err := svc.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := st.Applied["trivy"]
	stale := built.Add(-time.Minute)
	old.Published = &stale
	st.Applied["trivy"] = old
	if err := svc.save(ctx, st); err != nil {
		t.Fatal(err)
	}
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if got := Image("trivy", floor); got != floor {
		t.Fatalf("a rebuild older than this build is used: %s", got)
	}

	if err := svc.mutate(ctx, func(st *State) error { st.Applied = map[string]Entry{}; return nil }); err != nil {
		t.Fatal(err)
	}
	next = manifestAt(7, built.Add(-2*time.Hour), c)
	channel = "stable"
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	svc.d.Built = built.Add(-3 * time.Hour)
	if _, _, err := svc.Update(ctx, "trivy", func(string, ...any) {}); err != nil || Image("trivy", floor) != c.Ref {
		t.Fatalf("install of a rebuild: %v %s", err, Image("trivy", floor))
	}
	svc.d.Built = built
	if err := svc.Load(ctx); err != nil || Image("trivy", floor) != c.Ref {
		t.Fatalf("a panel built after an installed rebuild with the same floor drops it: %v %s", err, Image("trivy", floor))
	}
	if err := svc.mutate(ctx, func(st *State) error {
		st.Floors["trivy"] = FloorMark{Ref: c.Ref, Floor: "ghcr.io/aquasecurity/trivy:0.76.1@sha256:" + sumA}
		return nil
	}); err != nil || Image("trivy", floor) != floor {
		t.Fatalf("a rebuild that beat another floor stays over a newer build: %v %s", err, Image("trivy", floor))
	}
}

func TestInstallEditSequence(t *testing.T) {
	built := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var next []byte
	svc := newChannel(t, func() ([]byte, error) { return next, nil })
	svc.d.Built = built
	t.Cleanup(func() { Use(nil) })
	Use(svc)
	ctx := t.Context()
	floor := known[2].Floor
	var verifyErr, activateErr error
	var onVerify, onActivate func()
	failNext := false
	var activations, dropped []string
	used, stall := true, false
	svc.d.DropImage = func(_ context.Context, ref string) (bool, error) {
		dropped = append(dropped, ref)
		return true, nil
	}
	svc.Register("trivy", Applier{
		Used: func(context.Context) bool { return used },
		Verify: func(ctx context.Context, _ Entry, _ Logf) error {
			if stall {
				<-ctx.Done()
				return Reject(ctx.Err())
			}
			if onVerify != nil {
				onVerify()
			}
			return verifyErr
		},
		Activate: func(context.Context, Logf) error {
			if onActivate != nil {
				onActivate()
			}
			if failNext {
				failNext = false
				activations = append(activations, Image("trivy", floor))
				return errors.New("unhealthy")
			}
			activations = append(activations, Image("trivy", floor))
			return activateErr
		},
	})
	logf := func(string, ...any) {}
	drops := func(step string, want ...string) {
		t.Helper()
		st, err := svc.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		keep := []string{Image("trivy", floor), svc.previousRef(known[2], st.Previous)}
		for _, d := range dropped {
			if slices.Contains(keep, d) {
				t.Fatalf("%s: removed %s still needed (%v)", step, d, keep)
			}
		}
		if !slices.Equal(dropped, want) {
			t.Fatalf("%s: removed %v, want %v", step, dropped, want)
		}
		dropped = nil
	}
	row := func(name string) Status {
		t.Helper()
		rows, err := svc.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Name == name {
				return r
			}
		}
		t.Fatalf("no row %s", name)
		return Status{}
	}
	auto := func() []string {
		t.Helper()
		cs, err := svc.Candidates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range cs {
			out = append(out, c.Name+" "+c.Next)
		}
		return out
	}
	t77, t78 := ref("ghcr.io/aquasecurity/trivy:0.77.0"), ref("ghcr.io/aquasecurity/trivy:0.78.0")
	next = manifestAt(1, built.Add(time.Hour), img("trivy", "ghcr.io/aquasecurity/trivy:0.77.0"), tool("restic", "0.19.2", "amd64", "arm64"), img("postgres-18", "docker.io/library/postgres:18.8-alpine3.24"))
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := auto(); !slices.Equal(got, []string{"trivy 0.77.0", "restic 0.19.2"}) {
		t.Fatalf("candidates %v", got)
	}

	cctx, cancel := context.WithCancel(ctx)
	onVerify, verifyErr = cancel, context.Canceled
	if _, _, err := svc.Update(cctx, "trivy", logf); err == nil || Image("trivy", floor) != floor {
		t.Fatalf("canceled check: %v %s", err, Image("trivy", floor))
	}
	if r := row("trivy"); r.Held || !slices.Contains(auto(), "trivy 0.77.0") {
		t.Fatalf("a canceled check holds the version: %+v %v", r, auto())
	}
	drops("canceled check", t77)
	onVerify = nil

	verifyErr = errors.New("pull: 429 Too Many Requests")
	if _, _, err := svc.Update(ctx, "trivy", logf); err == nil || Image("trivy", floor) != floor || len(activations) != 0 {
		t.Fatalf("pull failure: %v %s %v", err, Image("trivy", floor), activations)
	}
	if r := row("trivy"); r.Held || !slices.Contains(auto(), "trivy 0.77.0") {
		t.Fatalf("a pull failure holds the version: %+v %v", r, auto())
	}
	drops("pull failure", t77)

	verifyTimeout, stall = 20*time.Millisecond, true
	if _, _, err := svc.Update(ctx, "trivy", logf); err == nil || Image("trivy", floor) != floor || len(activations) != 0 {
		t.Fatalf("stalled check: %v %s %v", err, Image("trivy", floor), activations)
	}
	verifyTimeout, stall = 30*time.Minute, false
	if r := row("trivy"); r.Held || !slices.Contains(auto(), "trivy 0.77.0") {
		t.Fatalf("a stalled check holds the version: %+v %v", r, auto())
	}
	drops("stalled check", t77)

	verifyErr = Reject(errors.New("scan failed"))
	if _, _, err := svc.Update(ctx, "trivy", logf); err == nil || Image("trivy", floor) != floor || len(activations) != 0 {
		t.Fatalf("failed check: %v %s %v", err, Image("trivy", floor), activations)
	}
	if r := row("trivy"); !r.Held || r.Available != "0.77.0" || r.Previous != "" || slices.Contains(auto(), "trivy 0.77.0") {
		t.Fatalf("after a failed check: %+v %v", r, auto())
	}
	drops("failed check", t77)

	verifyErr = nil
	from, to, err := svc.Update(ctx, "trivy", logf)
	if err != nil || from != "0.76.2 · aaaaaaaa" || to != "0.77.0 · aaaaaaaa" || Image("trivy", floor) != t77 || !slices.Equal(activations, []string{t77}) {
		t.Fatalf("retry by hand: %s→%s %v %s %v", from, to, err, Image("trivy", floor), activations)
	}
	if r := row("trivy"); r.Held || r.Available != "" || r.Previous != "0.76.2" || r.Current != "0.77.0" {
		t.Fatalf("after the update: %+v", r)
	}
	drops("update")
	if _, err := svc.Check(ctx); err != nil || Image("trivy", floor) != t77 {
		t.Fatalf("a check drops the installed version: %v %s", err, Image("trivy", floor))
	}

	next = manifestAt(2, built.Add(2*time.Hour), img("trivy", "ghcr.io/aquasecurity/trivy:0.78.0"), tool("restic", "0.19.2", "amd64", "arm64"))
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	hist := &recorder{}
	svc.d.History = hist
	var died string
	crash := func() {
		raw, err := svc.d.Store.Q.GetSetting(ctx, stateKey)
		if err != nil {
			t.Fatal(err)
		}
		died = raw
	}
	onActivate = crash
	if _, _, err := svc.update(ctx, updateReq{Name: "trivy", JobID: "job-1", Actor: "admin"}, logf); err != nil {
		t.Fatal(err)
	}
	onActivate = nil
	if err := svc.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: stateKey, Value: died, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Load(ctx); err != nil || Image("trivy", floor) != t78 {
		t.Fatalf("setup: the switch is not saved before Activate: %v %s", err, Image("trivy", floor))
	}
	if err := svc.Recover(ctx); err != nil || Image("trivy", floor) != t77 {
		t.Fatalf("a switch cut by a crash stays: %v %s", err, Image("trivy", floor))
	}
	if r := row("trivy"); r.Held || r.Previous != "0.76.2" || r.Current != "0.77.0" || !slices.Contains(auto(), "trivy 0.78.0") {
		t.Fatalf("after recovery: %+v %v", r, auto())
	}
	if len(hist.rows) != 1 || hist.rows[0].Result != updlog.ResultFail || hist.rows[0].JobID != "job-1" || hist.rows[0].Actor != "admin" {
		t.Fatalf("history %+v", hist.rows)
	}
	if st, _ := svc.State(ctx); len(st.Pending) != 0 || st.Floors["trivy"].Ref != t77 {
		t.Fatalf("pending %+v, floor mark %+v", st.Pending, st.Floors["trivy"])
	}
	if err := svc.Recover(ctx); err != nil || len(hist.rows) != 1 {
		t.Fatalf("a second recovery: %v %+v", err, hist.rows)
	}
	svc.d.History = nil
	dropped = nil

	epoch := "1:100"
	svc.d.EngineEpoch = func() string { return epoch }
	onActivate = func() { epoch = "2:200" }
	activateErr, activations = errors.New("connection refused"), nil
	if _, _, err := svc.Update(ctx, "trivy", logf); err == nil || Image("trivy", floor) != t77 {
		t.Fatalf("activation through a Docker restart: %v %s", err, Image("trivy", floor))
	}
	if r := row("trivy"); r.Held || !slices.Contains(auto(), "trivy 0.78.0") {
		t.Fatalf("a Docker restart blames the version: %+v %v", r, auto())
	}
	drops("activation through a Docker restart", t78)
	onActivate, svc.d.EngineEpoch = nil, nil

	activateErr = errors.New("unhealthy")
	activations = nil
	if _, _, err := svc.Update(ctx, "trivy", logf); err == nil || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("failed activation: %v", err)
	}
	if Image("trivy", floor) != t77 || !slices.Equal(activations, []string{t78, t77}) {
		t.Fatalf("not restored: %s %v", Image("trivy", floor), activations)
	}
	if r := row("trivy"); !r.Held || r.Available != "0.78.0" || r.Previous != "0.76.2" {
		t.Fatalf("after a failed activation: %+v", r)
	}
	drops("failed activation", t78)

	activateErr, activations = nil, nil
	if _, to, err := svc.Rollback(ctx, "trivy", logf); err != nil || to != "0.76.2 · aaaaaaaa" || Image("trivy", floor) != floor || !slices.Equal(activations, []string{floor}) {
		t.Fatalf("rollback: %s %v %s %v", to, err, Image("trivy", floor), activations)
	}
	if err := svc.CanRollback(ctx, "trivy"); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("second rollback: %v", err)
	}
	if got := auto(); slices.Contains(got, "trivy 0.78.0") || slices.Contains(got, "trivy 0.77.0") {
		t.Fatalf("automatic updates take a failed or rolled back version: %v", got)
	}
	drops("rollback", t77)
	if _, _, err := svc.update(ctx, updateReq{Name: "trivy", Auto: true}, logf); !errors.Is(err, ErrNoUpdate) || Image("trivy", floor) != floor {
		t.Fatalf("an automatic job installs a held version: %v %s", err, Image("trivy", floor))
	}

	used, verifyErr = false, errors.New("must not run")
	if _, to, err := svc.Update(ctx, "trivy", logf); err != nil || to != "0.78.0 · aaaaaaaa" || Image("trivy", floor) != t78 {
		t.Fatalf("unused component: %s %v %s", to, err, Image("trivy", floor))
	}
	drops("unused component")
	used, verifyErr, activations = true, nil, nil
	next = manifestAt(3, built.Add(3*time.Hour), rebuild("trivy", "ghcr.io/aquasecurity/trivy:0.78.0", sumB), tool("restic", "0.19.2", "amd64", "arm64"))
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t78b := "ghcr.io/aquasecurity/trivy:0.78.0@sha256:" + sumB
	if _, _, err := svc.Update(ctx, "trivy", logf); err != nil || Image("trivy", floor) != t78b {
		t.Fatalf("rebuild: %v %s", err, Image("trivy", floor))
	}
	drops("rebuild drops the version two back", floor)
	if _, _, err := svc.Rollback(ctx, "trivy", logf); err != nil || Image("trivy", floor) != t78 {
		t.Fatalf("rollback of the rebuild: %v %s", err, Image("trivy", floor))
	}
	drops("rollback of the rebuild", t78b)
	if got := auto(); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "trivy ") }) {
		t.Fatalf("the rolled back rebuild is offered again: %v", got)
	}

	sumC := strings.Repeat("c", 64)
	t78c := "ghcr.io/aquasecurity/trivy:0.78.0@sha256:" + sumC
	next = manifestAt(4, built.Add(4*time.Hour), rebuild("trivy", "ghcr.io/aquasecurity/trivy:0.78.0", sumC), tool("restic", "0.19.2", "amd64", "arm64"))
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := auto(); !slices.Contains(got, "trivy 0.78.0") {
		t.Fatalf("a fixed rebuild of a held version is not offered: %v", got)
	}
	if _, _, err := svc.update(ctx, updateReq{Name: "trivy", Auto: true}, logf); err != nil || Image("trivy", floor) != t78c {
		t.Fatalf("automatic install of the fixed rebuild: %v %s", err, Image("trivy", floor))
	}
	drops("fixed rebuild")
	if _, _, err := svc.Rollback(ctx, "trivy", logf); err != nil || Image("trivy", floor) != t78 {
		t.Fatalf("rollback of the fixed rebuild: %v %s", err, Image("trivy", floor))
	}
	drops("rollback of the fixed rebuild", t78c)

	t79 := ref("ghcr.io/aquasecurity/trivy:0.79.0")
	next = manifestAt(5, built.Add(5*time.Hour), img("trivy", "ghcr.io/aquasecurity/trivy:0.79.0"), tool("restic", "0.19.2", "amd64", "arm64"))
	if _, err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := auto(); !slices.Contains(got, "trivy 0.79.0") {
		t.Fatalf("the next release after held ones is not offered: %v", got)
	}
	if _, _, err := svc.update(ctx, updateReq{Name: "trivy", Auto: true, Want: t78c}, logf); !errors.Is(err, ErrNoUpdate) || Image("trivy", floor) != t78 {
		t.Fatalf("a job approved for a version gone from the channel installs another one: %v %s", err, Image("trivy", floor))
	}
	want, err := svc.CanUpdate(ctx, "trivy")
	if err != nil || want != t79 {
		t.Fatalf("approved %q %v", want, err)
	}
	if _, _, err := svc.update(ctx, updateReq{Name: "trivy", Auto: true, Want: want}, logf); err != nil || Image("trivy", floor) != t79 {
		t.Fatalf("automatic install of the next release: %v %s", err, Image("trivy", floor))
	}
	if r := row("trivy"); r.Held || r.Available != "" || r.Current != "0.79.0" || r.Previous != "0.78.0" {
		t.Fatalf("after the next release: %+v", r)
	}
	drops("next release")
	failNext, activations = true, nil
	if _, _, err := svc.Rollback(ctx, "trivy", logf); err == nil || Image("trivy", floor) != t79 || !slices.Equal(activations, []string{t78, t79}) {
		t.Fatalf("a failed rollback keeps the current version running: %v %s %v", err, Image("trivy", floor), activations)
	}
	if r := row("trivy"); r.Current != "0.79.0" || r.Previous != "0.78.0" {
		t.Fatalf("after a failed rollback: %+v", r)
	}
	if st, _ := svc.State(ctx); slices.Contains(st.Bad["trivy"], t79) {
		t.Fatalf("a failed rollback holds back the version it kept: %v", st.Bad["trivy"])
	}
	drops("failed rollback")
	if _, _, err := svc.Rollback(ctx, "trivy", logf); err != nil || Image("trivy", floor) != t78 {
		t.Fatalf("rollback of the next release: %v %s", err, Image("trivy", floor))
	}
	drops("rollback of the next release", t79)

	svc.d.EngineEpoch = func() string { return "" }
	svc.Register("restic", Applier{Verify: func(context.Context, Entry, Logf) error { return Reject(errors.New("bad binary")) }})
	if _, _, err := svc.Update(ctx, "restic", logf); err == nil {
		t.Fatal("a rejected tool binary installs")
	}
	if st, _ := svc.State(ctx); !slices.Contains(st.Bad["restic"], "0.19.2") {
		t.Fatalf("a rejected tool binary is not held back without Docker: %v", st.Bad)
	}
	svc.d.EngineEpoch = nil
	svc.Register("restic", Applier{})
	if _, _, err := svc.Update(ctx, "restic", logf); err != nil || ToolPin("restic", Tool{Version: "0.19.1"}).Version != "0.19.2" {
		t.Fatalf("tool: %v", err)
	}
	if _, _, err := svc.Update(ctx, "postgres-18", logf); !errors.Is(err, ErrInstance) {
		t.Fatalf("instance component: %v", err)
	}
	if _, _, err := svc.Update(ctx, "evil", logf); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown: %v", err)
	}

	again := New(svc.d)
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
	Use(again)
	if Image("trivy", floor) != ref("ghcr.io/aquasecurity/trivy:0.78.0") || ToolPin("restic", Tool{Version: "0.19.1"}).Version != "0.19.2" {
		t.Fatal("state lost across a restart")
	}
	if r := row("restic"); r.Previous != "0.19.1" {
		t.Fatalf("restic previous after restart: %+v", r)
	}
}

func TestValidateMinPanel(t *testing.T) {
	e := tool("restic", "0.19.2", Arches...)
	e.MinPanel = "0.3.0"
	cases := []struct {
		panel string
		ok    bool
	}{
		{"0.3.0", true},
		{"0.3.0-dev.12.gabc", true},
		{"0.3.0-beta.1", true},
		{"0.2.9", false},
		{"0.2.9-dev.4.gabc", false},
		{"dev", true},
		{"", true},
	}
	for _, c := range cases {
		if err := Validate(known[3], e, c.panel); (err == nil) != c.ok {
			t.Errorf("panel %q: %v", c.panel, err)
		}
	}
}

type recorder struct{ rows []updlog.UpdateEntry }

func (r *recorder) Record(_ context.Context, e updlog.UpdateEntry) { r.rows = append(r.rows, e) }
