package containers

import (
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/moby/moby/api/types/container"
)

func TestTailBuffer(t *testing.T) {
	b := &textx.TailWriter{Max: maxCommandOutput}
	_, _ = b.Write([]byte("start"))
	if b.Cut() || b.String() != "start" {
		t.Fatalf("short: %q", b.String())
	}
	_, _ = b.Write([]byte(strings.Repeat("x", maxCommandOutput) + "end"))
	if !b.Cut() || len(b.String()) != maxCommandOutput || !strings.HasSuffix(b.String(), "end") {
		t.Fatalf("long: %d %v", len(b.String()), b.Cut())
	}
}

func TestCommandLimit(t *testing.T) {
	if got := commandLimit(0).Seconds(); got != 30 {
		t.Fatalf("default %v", got)
	}
	if got := commandLimit(5).Seconds(); got != 5 {
		t.Fatalf("explicit %v", got)
	}
}

func TestSystemContainer(t *testing.T) {
	for labels, want := range map[string]bool{"true": true, "false": false, "": false} {
		ins := container.InspectResponse{Config: &container.Config{Labels: map[string]string{LabelSystem: labels}}}
		if systemContainer(ins) != want {
			t.Fatalf("label %q", labels)
		}
	}
	if systemContainer(container.InspectResponse{}) {
		t.Fatal("no config is not a system container")
	}
}

func TestCommandEnvTurnsPagersOff(t *testing.T) {
	for _, want := range []string{"PAGER=cat", "PSQL_PAGER=cat", "GIT_PAGER=cat"} {
		if !slices.Contains(commandEnv, want) {
			t.Fatalf("missing %s", want)
		}
	}
}

func TestSystemContainerAllowsExecOnly(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	pg := r.docker.add(container.InspectResponse{Name: "ingrest-pg-main", Config: &container.Config{Image: "postgres:17", Labels: map[string]string{LabelSystem: "true"}}})
	refused := func(step string) {
		t.Helper()
		if _, err := r.s.SetPolicy(ctx, pg.ID, "notify", FollowDigest); !errors.Is(err, ErrSystem) {
			t.Fatalf("%s: policy: %v", step, err)
		}
		if err := replaceable(*r.docker.get(pg.ID)); !errors.Is(err, ErrSystem) {
			t.Fatalf("%s: replace: %v", step, err)
		}
	}
	spec, err := r.s.Exec(ctx, pg.ID, "/bin/sh", "postgres")
	if err != nil || spec.Target != "ingrest-pg-main" || spec.Shell != "/bin/sh" || spec.User != "postgres" {
		t.Fatalf("exec: %+v %v", spec, err)
	}
	refused("after exec")
	if _, err := r.s.Command(ctx, pg.ID, "postgres", []string{"psql", "-c", "select 1"}, time.Second); errors.Is(err, ErrSystem) {
		t.Fatalf("command refused: %v", err)
	}
	if calls := r.docker.called("exec"); len(calls) != 1 || calls[0].id != pg.ID {
		t.Fatalf("command did not reach the container: %+v", calls)
	}
	refused("after command")
	r.docker.stop(pg)
	if _, err := r.s.Exec(ctx, pg.ID, "/bin/sh", ""); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stopped: %v", err)
	}
	refused("after stop")
}

func TestPrivilegedSystemContainerRefusesExec(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	bk := r.docker.add(container.InspectResponse{Name: "ingrest-buildkit", Config: &container.Config{Image: "moby/buildkit", Labels: map[string]string{LabelSystem: "true"}}, HostConfig: &container.HostConfig{Privileged: true}})
	edge := r.docker.add(container.InspectResponse{Name: "ingrest-edge", Config: &container.Config{Image: "ghcr.io/ingrest-dev/edge", Labels: map[string]string{LabelSystem: "true"}}})
	app := r.docker.add(container.InspectResponse{Name: "dind", Config: &container.Config{Image: "docker:dind"}, HostConfig: &container.HostConfig{Privileged: true}})
	check := func(step string) {
		t.Helper()
		if _, err := r.s.Exec(ctx, bk.ID, "/bin/sh", ""); !errors.Is(err, ErrNoExec) {
			t.Fatalf("%s: buildkit exec: %v", step, err)
		}
		if _, err := r.s.Command(ctx, bk.ID, "", []string{"id"}, time.Second); !errors.Is(err, ErrNoExec) {
			t.Fatalf("%s: buildkit command: %v", step, err)
		}
		if _, err := r.s.RunCommand(ctx, "", bk.ID, "", []string{"/bin/sh", "-c", "id"}, nil, io.Discard); !errors.Is(err, ErrNoExec) {
			t.Fatalf("%s: buildkit cron: %v", step, err)
		}
		for _, c := range r.docker.called("exec") {
			if c.id == bk.ID {
				t.Fatalf("%s: exec reached buildkit", step)
			}
		}
		if _, err := r.s.Exec(ctx, edge.ID, "/bin/sh", ""); err != nil {
			t.Fatalf("%s: edge exec: %v", step, err)
		}
		if _, err := r.s.Command(ctx, app.ID, "", []string{"id"}, time.Second); errors.Is(err, ErrNoExec) {
			t.Fatalf("%s: privileged user container: %v", step, err)
		}
	}
	check("running")
	if _, err := r.s.Command(ctx, edge.ID, "", []string{"id"}, time.Second); errors.Is(err, ErrNoExec) {
		t.Fatalf("edge command: %v", err)
	}
	reached := map[string]bool{}
	for _, c := range r.docker.called("exec") {
		reached[c.id] = true
	}
	if !reached[app.ID] || !reached[edge.ID] {
		t.Fatalf("exec did not reach allowed containers: %v", reached)
	}
	check("after edge command")
	r.docker.stop(bk)
	if _, err := r.s.Exec(ctx, bk.ID, "/bin/sh", ""); !errors.Is(err, ErrNoExec) {
		t.Fatalf("stopped buildkit: %v", err)
	}
}

func TestImageComposeLabelsDoNotSteerUpdates(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	baked := map[string]string{LabelProject: "shop", LabelService: "db", LabelSpec: "{}", labelSwap: "x"}
	evil := r.docker.image("example.invalid/app:1", fakeImage{labels: baked})
	built := r.docker.image("shop-web:latest", fakeImage{labels: map[string]string{LabelProject: "shop", LabelService: "web"}})
	plain := r.docker.add(container.InspectResponse{Name: "web", Image: evil.id, Config: &container.Config{Image: "example.invalid/app:1", Labels: maps.Clone(baked)}})
	member := r.docker.add(container.InspectResponse{Name: "shop-web-1", Image: built.id, Config: &container.Config{Image: "shop-web:latest", Labels: map[string]string{LabelProject: "shop", LabelService: "web", labelConfigHash: "abc"}}})
	for _, c := range []struct {
		id, project string
	}{{plain.ID, ""}, {member.ID, "shop"}} {
		_, ins, err := r.s.find(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		if got := ins.Config.Labels[LabelProject]; got != c.project {
			t.Fatalf("%s: project %q, want %q", ins.Name, got, c.project)
		}
		if c.project == "" && (ins.Config.Labels[LabelSpec] != "" || ins.Config.Labels[labelSwap] != "") {
			t.Fatalf("%s keeps the image's panel labels: %v", ins.Name, ins.Config.Labels)
		}
	}
	list, err := r.s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if want := map[string]string{"web": "", "shop-web-1": "shop"}[c.Name]; c.Stack != want {
			t.Fatalf("%s listed in stack %q, want %q", c.Name, c.Stack, want)
		}
	}
}

func TestImageLabelsDoNotMakeASystemContainer(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	evil := r.docker.image("example.invalid/app:1", fakeImage{labels: map[string]string{LabelSystem: "true", LabelApp: "x"}})
	plain := r.docker.image("example.invalid/pg:1", fakeImage{})
	user := r.docker.add(container.InspectResponse{Name: "web", Image: evil.id, Config: &container.Config{Image: "example.invalid/app:1", Labels: map[string]string{LabelSystem: "true", LabelApp: "x"}}})
	sys := r.docker.add(container.InspectResponse{Name: "ingrest-pg-main", Image: plain.id, Config: &container.Config{Image: "example.invalid/pg:1", Labels: map[string]string{LabelSystem: "true"}}})
	if _, err := r.s.SetPolicy(ctx, user.ID, "notify", FollowDigest); errors.Is(err, ErrSystem) || errors.Is(err, ErrAppContainer) {
		t.Fatalf("labels from the image made a user container unmanageable: %v", err)
	}
	if _, err := r.s.Action(ctx, user.ID, "stop"); errors.Is(err, ErrSystem) {
		t.Fatalf("stop of a container with image labels: %v", err)
	}
	if _, err := r.s.SetPolicy(ctx, sys.ID, "notify", FollowDigest); !errors.Is(err, ErrSystem) {
		t.Fatalf("a panel system container lost its protection: %v", err)
	}
	if _, err := r.s.Action(ctx, sys.ID, "stop"); !errors.Is(err, ErrSystem) {
		t.Fatalf("stop of a system container: %v", err)
	}
	list, err := r.s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	system := map[string]bool{}
	for _, c := range list {
		system[c.Name] = c.System
	}
	if system["web"] || !system["ingrest-pg-main"] {
		t.Fatalf("list marks system containers %v", system)
	}
	var zero time.Duration
	cats, err := r.s.PrunePreview(ctx, PruneOptions{MinAge: &zero})
	if err != nil {
		t.Fatal(err)
	}
	var pruned []string
	for _, c := range cats {
		if c.Key == PruneContainers {
			for _, o := range c.Items {
				pruned = append(pruned, o.Name)
			}
		}
	}
	if !slices.Contains(pruned, "web") {
		t.Fatalf("a stopped user container with image labels is not offered for pruning: %v", pruned)
	}
	images, _, err := r.s.listImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range images {
		if im.ID == plain.id && !im.System {
			t.Fatal("the image of a system container lost its protection")
		}
	}
}
