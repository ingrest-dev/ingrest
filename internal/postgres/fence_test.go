package postgres

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func writeControl(t *testing.T, dir string, state uint32, lsn uint64) {
	t.Helper()
	head := make([]byte, 64)
	binary.LittleEndian.PutUint32(head[16:20], state)
	binary.LittleEndian.PutUint64(head[32:40], lsn)
	if err := os.MkdirAll(filepath.Join(dir, "global"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "global", "pg_control"), head, 0o600); err != nil {
		t.Fatal(err)
	}
}

func driftCodes(b *drift.Board) map[string]string {
	out := map[string]string{}
	for _, it := range b.List() {
		out[it.Key] = it.Code
	}
	return out
}

func TestFenceLifecycle(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	board := drift.New()
	r.svc.deps.Drift = board
	dir := r.docker.volume(ContainerName("x"), "pg1")
	writeControl(t, dir, controlShutOff, 0x1_0000_0028)
	box := r.docker.boxes[ContainerName("x")]

	f, err := r.svc.Fence(ctx, "pg1", "failover to b / y")
	if err != nil {
		t.Fatal(err)
	}
	if !f.Clean || f.LSN != "1/28" || f.Reason != "failover to b / y" || box.running {
		t.Fatalf("fence %+v, running %v", f, box.running)
	}
	steps := []struct {
		name string
		run  func() error
	}{
		{"start", func() error { return r.svc.RunAction(ctx, nopLog{}, ActionParams{ID: "pg1", Action: "start"}) }},
		{"restart", func() error { return r.svc.RunAction(ctx, nopLog{}, ActionParams{ID: "pg1", Action: "restart"}) }},
		{"repair", func() error { return r.svc.RunAction(ctx, nopLog{}, ActionParams{ID: "pg1", Action: actionRepair}) }},
		{"upgrade", func() error { return r.svc.RunUpgrade(ctx, nopLog{}, "pg1") }},
		{"endpoint", func() error { return r.svc.RunEndpoint(ctx, nopLog{}, "pg1") }},
	}
	for _, s := range steps {
		if err := s.run(); !errors.Is(err, ErrFenced) {
			t.Fatalf("%s on a fenced instance: %v", s.name, err)
		}
		if box.running {
			t.Fatalf("%s started the fenced instance", s.name)
		}
	}
	if err := r.svc.RunAction(ctx, nopLog{}, ActionParams{ID: "pg1", Action: "stop"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if v, err := r.svc.Get(ctx, "pg1"); err != nil || v.Fenced == nil || v.Fenced.LSN != "1/28" {
		t.Fatalf("view %+v %v", v, err)
	}

	box.running = true
	if err := r.svc.checkDrift(ctx); err != nil {
		t.Fatal(err)
	}
	if box.running || driftCodes(board)["pg.pg1"] != "pg_fenced_running" {
		t.Fatalf("drift on a fenced instance found running: running %v, %v", box.running, driftCodes(board))
	}
	if err := r.svc.checkDrift(ctx); err != nil {
		t.Fatal(err)
	}
	if box.running || driftCodes(board)["pg.pg1"] != "pg_fenced" {
		t.Fatalf("drift on a stopped fenced instance: running %v, %v", box.running, driftCodes(board))
	}

	again, err := r.svc.Fence(ctx, "pg1", "other")
	if err != nil || !again.At.Equal(f.At) || again.Reason != f.Reason {
		t.Fatalf("second fence %+v %v", again, err)
	}

	if err := r.svc.Unfence(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.startable(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.svc.Get(ctx, "pg1"); v.Fenced != nil || v.UnfencedAt == nil {
		t.Fatalf("after unfence %+v", v)
	}
	if box.running {
		t.Fatal("unfence started the instance")
	}

	writeControl(t, dir, 6, 0x2_0000_0000)
	box.running = true
	f, err = r.svc.Fence(ctx, "pg1", "again")
	if err != nil || f.Clean || f.LSN != "" {
		t.Fatalf("unclean fence %+v %v", f, err)
	}
	if v, _ := r.svc.Get(ctx, "pg1"); v.UnfencedAt != nil {
		t.Fatal("a new fence kept the unfence mark")
	}
}

func TestFenceDuringStart(t *testing.T) {
	steps := map[string]func(t *testing.T, r *swapRig) error{
		"start": func(t *testing.T, r *swapRig) error {
			r.docker.boxes[ContainerName("x")].running = false
			return r.svc.RunAction(t.Context(), nopLog{}, ActionParams{ID: "pg1", Action: "start"})
		},
		"repair": func(t *testing.T, r *swapRig) error {
			delete(r.docker.boxes, ContainerName("x"))
			return r.svc.RunAction(t.Context(), nopLog{}, ActionParams{ID: "pg1", Action: actionRepair})
		},
	}
	for name, run := range steps {
		t.Run(name, func(t *testing.T) {
			r := newSwapRig(t, 17)
			r.docker.onStart = func(string) {
				if err := r.svc.saveFence(t.Context(), "pg1", PgFence{At: time.Now(), Reason: "failover"}); err != nil {
					t.Error(err)
				}
			}
			if err := run(t, r); !errors.Is(err, ErrFenced) {
				t.Fatalf("fence landed during the start: %v", err)
			}
			if b := r.docker.boxes[ContainerName("x")]; b == nil || b.running {
				t.Fatalf("fenced instance left running: %+v", b)
			}
			if ids, err := r.svc.stoppedIDs(t.Context()); err != nil || !slices.Contains(ids, "pg1") {
				t.Fatal("fenced instance not marked stopped")
			}
		})
	}
}

func TestFenceWhileWaitingForStart(t *testing.T) {
	r := newSwapRig(t, 17)
	box := r.docker.boxes[ContainerName("x")]
	box.running = false
	started := false
	r.docker.onStart = func(string) { started = true }
	r.docker.onInspect = func(b *fakeBox) {
		if !started || b != box {
			return
		}
		if err := r.svc.saveFence(t.Context(), "pg1", PgFence{At: time.Now(), Reason: "failover"}); err != nil {
			t.Error(err)
		}
		b.running, started = false, false
	}
	if err := r.svc.RunAction(t.Context(), nopLog{}, ActionParams{ID: "pg1", Action: "start"}); !errors.Is(err, ErrFenced) {
		t.Fatalf("fence landed while waiting: %v", err)
	}
	if box.running {
		t.Fatal("recovery started the fenced instance again")
	}
}

func TestPreparePromote(t *testing.T) {
	r := newStandbyRig(t)
	ctx := t.Context()
	var fe *fielderr.Error
	if _, err := r.svc.PreparePromote(ctx, r.id, PgPromoteInput{PrimaryStopped: true}); !errors.As(err, &fe) || fe.Field != "state" {
		t.Fatalf("unseeded standby: %v", err)
	}
	if err := r.svc.SeedStandby(ctx, r.id, r.grant(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunStandbySeed(ctx, nopLog{}, r.id); err != nil {
		t.Fatal(err)
	}
	for in, field := range map[PgPromoteInput]string{
		{}:                                      "primary_stopped",
		{WaitLSN: "0/zz"}:                       "wait_lsn",
		{WaitLSN: "1/28; DROP TABLE x"}:         "wait_lsn",
		{WaitLSN: "123456789/0"}:                "wait_lsn",
		{WaitLSN: "1/28", PrimaryStopped: true}: "",
		{WaitLSN: "1/28"}:                       "",
		{PrimaryStopped: true}:                  "",
	} {
		p, err := r.svc.PreparePromote(ctx, r.id, in)
		if field == "" {
			if err != nil || p.ID != r.id || p.WaitLSN != in.WaitLSN {
				t.Fatalf("%+v: %+v %v", in, p, err)
			}
			continue
		}
		if !errors.As(err, &fe) || fe.Field != field {
			t.Fatalf("%+v: %v", in, err)
		}
	}
	if _, err := r.svc.PreparePromote(ctx, "pg1", PgPromoteInput{PrimaryStopped: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("primary promoted: %v", err)
	}
	if _, err := r.svc.Fence(ctx, r.id, "x"); !errors.Is(err, ErrStandby) {
		t.Fatalf("fenced a standby: %v", err)
	}
}
