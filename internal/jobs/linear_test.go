package jobs

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/racetest"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type linOp struct {
	Op  string
	ID  string
	Err bool
}

type linOut struct {
	ID     string
	Status Status
	Error  string
	Res    string
}

type linPhase uint8

const (
	phNone linPhase = iota
	phQueued
	phStarted
	phBegun
	phReturned
	phDecided
	phDone
)

type linState struct {
	Phase     linPhase
	Status    Status
	Before    bool
	CancelReq bool
	RetErr    bool
	Hooked    bool
}

func (s linState) closure() []linState {
	out := []linState{s}
	for {
		next := out[len(out)-1]
		switch next.Phase {
		case phQueued:
			if next.Before {
				return out
			}
			next.Phase = phStarted
		case phReturned:
			next.Phase = phDecided
			switch {
			case !next.RetErr:
				next.Status = StatusSucceeded
			case next.CancelReq:
				next.Status = StatusCanceled
			default:
				next.Status = StatusFailed
			}
		case phDecided:
			next.Phase = phDone
		default:
			return out
		}
		out = append(out, next)
	}
}

func (s linState) observed() (Status, string) {
	switch s.Phase {
	case phQueued:
		return StatusQueued, ""
	case phDone:
		switch {
		case s.Before:
			return StatusCanceled, "canceled before start"
		case s.Status == StatusCanceled:
			return StatusCanceled, "canceled"
		}
		return s.Status, ""
	}
	return StatusRunning, ""
}

func (s linState) apply(in linOp, out linOut) []linState {
	switch in.Op {
	case "submit":
		if s.Phase == phNone {
			return []linState{{Phase: phQueued}}
		}
	case "begin":
		if s.Phase == phStarted {
			s.Phase = phBegun
			return []linState{s}
		}
	case "ret":
		if s.Phase == phBegun {
			s.Phase, s.RetErr = phReturned, in.Err
			return []linState{s}
		}
	case "hook":
		if s.Phase == phDone && s.Before && !s.Hooked {
			s.Hooked = true
			return []linState{s}
		}
	case "cancel":
		switch {
		case out.Res == "finished" && s.Phase == phDone:
			return []linState{s}
		case out.Res != "ok" || s.Phase == phNone || s.Phase == phDone:
		case s.Phase == phQueued:
			before := linState{Phase: phDone, Status: StatusCanceled, Before: true}
			s.CancelReq = true
			return []linState{before, s}
		default:
			s.CancelReq = true
			return []linState{s}
		}
	case "get":
		if st, msg := s.observed(); s.Phase != phNone && st == out.Status && (st != StatusCanceled || msg == out.Error) {
			return []linState{s}
		}
	}
	return nil
}

var linModel = porcupine.NondeterministicModel{
	Partition: func(h []porcupine.Operation) [][]porcupine.Operation {
		byID := map[string][]porcupine.Operation{}
		var keys []string
		for _, op := range h {
			id := op.Input.(linOp).ID
			if id == "" {
				id = op.Output.(linOut).ID
			}
			if _, ok := byID[id]; !ok {
				keys = append(keys, id)
			}
			byID[id] = append(byID[id], op)
		}
		out := make([][]porcupine.Operation, 0, len(keys))
		for _, k := range keys {
			out = append(out, byID[k])
		}
		return out
	},
	Init: func() []any { return []any{linState{}} },
	Step: func(state, input, output any) []any {
		var next []any
		seen := map[linState]bool{}
		for _, c := range state.(linState).closure() {
			for _, n := range c.apply(input.(linOp), output.(linOut)) {
				if !seen[n] {
					seen[n] = true
					next = append(next, n)
				}
			}
		}
		return next
	},
	DescribeOperation: func(input, output any) string {
		in, out := input.(linOp), output.(linOut)
		return fmt.Sprintf("%s(%s err=%v) -> %+v", in.Op, in.ID, in.Err, out)
	},
	DescribeState: func(state any) string { return fmt.Sprintf("%+v", state) },
}

const (
	behaveOK = iota
	behaveFail
	behaveWaitCtx
	behaveIgnore
	behaveCount
)

type linParams struct {
	Behave int
	Fail   bool
	Wait   time.Duration
}

type linAction struct {
	Kind int
	Job  int
	Key  string
	Spec Spec
}

const (
	actSubmit = iota
	actGet
	actCancel
	actHold
	actYield
	actCount
)

var linKeys = []string{"a", "b", "c"}

type linRig struct {
	r      *Runner
	h      *racetest.History
	limit  int
	active atomic.Int32
	held   map[string]*atomic.Int32
	gated  atomic.Bool
	mu     sync.Mutex
	errs   []string
	ids    []string
	hooked map[string]bool
	sysID  int
	stop   context.CancelFunc
}

func (g *linRig) failf(format string, args ...any) {
	g.mu.Lock()
	g.errs = append(g.errs, fmt.Sprintf(format, args...))
	g.mu.Unlock()
}

func (g *linRig) enter(key string) {
	if n := g.active.Add(1); int(n) > g.limit {
		g.failf("%d handlers run at once, limit %d", n, g.limit)
	}
	if g.gated.Load() {
		g.failf("a job started while an exclusive job held the gate")
	}
	if n := g.held[key].Add(1); n > 1 {
		g.failf("lock key %s held %d times", key, n)
	}
}

func (g *linRig) leave(key string) {
	g.held[key].Add(-1)
	g.active.Add(-1)
}

func newLinRig(t *testing.T, st *store.Store, limit, clients int) *linRig {
	g := &linRig{
		r: NewRunner(st, events.NewBroker(), limit), h: &racetest.History{}, limit: limit,
		held: map[string]*atomic.Int32{}, hooked: map[string]bool{}, sysID: clients,
	}
	for _, k := range linKeys {
		g.held[k] = &atomic.Int32{}
	}
	g.r.Register(Kind{Name: "lin", Handler: func(ctx context.Context, run *Run) (any, error) {
		var p linParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		key := run.job.Target
		g.h.Event(g.sysID, linOp{Op: "begin", ID: run.ID()}, linOut{})
		g.enter(key)
		var err error
		switch p.Behave {
		case behaveFail:
			err = errors.New("boom")
		case behaveWaitCtx:
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(p.Wait):
			}
		case behaveIgnore:
			time.Sleep(p.Wait)
			if p.Fail {
				err = errors.New("boom")
			}
		}
		g.leave(key)
		g.h.Event(g.sysID, linOp{Op: "ret", ID: run.ID(), Err: err != nil}, linOut{})
		return nil, err
	}, Canceled: func(_ context.Context, j *Job) {
		g.mu.Lock()
		g.hooked[j.ID] = true
		g.mu.Unlock()
		g.h.Event(g.sysID, linOp{Op: "hook", ID: j.ID}, linOut{})
	}})
	ctx, cancel := context.WithCancel(t.Context())
	g.stop = cancel
	if err := g.r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *linRig) client(ctx context.Context, id int, script []linAction) {
	var mine []string
	for _, a := range script {
		switch a.Kind {
		case actSubmit:
			done := g.h.Call(id, linOp{Op: "submit"})
			j, err := g.r.Submit(ctx, a.Spec)
			if err != nil {
				g.failf("submit: %v", err)
				done(linOut{ID: "failed-submit"})
				continue
			}
			done(linOut{ID: j.ID})
			mine = append(mine, j.ID)
			g.mu.Lock()
			g.ids = append(g.ids, j.ID)
			g.mu.Unlock()
		case actGet:
			if len(mine) == 0 {
				continue
			}
			jid := mine[a.Job%len(mine)]
			done := g.h.Call(id, linOp{Op: "get", ID: jid})
			j, err := g.r.Get(ctx, jid)
			if err != nil {
				g.failf("get: %v", err)
				done(linOut{Error: err.Error()})
				continue
			}
			out := linOut{Status: j.Status}
			if j.Status == StatusCanceled {
				out.Error = j.Error
			}
			done(out)
		case actCancel:
			if len(mine) == 0 {
				continue
			}
			jid := mine[a.Job%len(mine)]
			done := g.h.Call(id, linOp{Op: "cancel", ID: jid})
			err := g.r.Cancel(ctx, jid)
			res := "ok"
			switch {
			case errors.Is(err, ErrFinished):
				res = "finished"
			case err != nil:
				res = "error: " + err.Error()
			}
			done(linOut{Res: res})
		case actHold:
			release, ok := g.r.TryHold(a.Key)
			if !ok {
				continue
			}
			if n := g.held[a.Key].Add(1); n > 1 {
				g.failf("lock key %s held %d times by a holder", a.Key, n)
			}
			runtime.Gosched()
			g.held[a.Key].Add(-1)
			release()
		case actYield:
			runtime.Gosched()
		}
	}
}

func (g *linRig) settle(t *rapid.T) {
	deadline := time.Now().Add(10 * time.Second)
	for _, id := range g.ids {
		for {
			j, err := g.r.Get(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if j.Done() {
				out := linOut{Status: j.Status}
				if j.Status == StatusCanceled {
					out.Error = j.Error
				}
				g.h.Event(g.sysID+1, linOp{Op: "get", ID: id}, out)
				if (j.Error == "canceled before start") != g.hooked[id] {
					t.Fatalf("job %s: status %s %q, canceled hook %v", id, j.Status, j.Error, g.hooked[id])
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("job %s stuck in %s", id, j.Status)
			}
			time.Sleep(time.Millisecond)
		}
	}
	g.stop()
	g.r.Wait()
}

func drawLinScripts(t *rapid.T, clients int) [][]linAction {
	scripts := make([][]linAction, clients)
	for c := range clients {
		n := rapid.IntRange(1, 10).Draw(t, fmt.Sprintf("c%d.len", c))
		for i := range n {
			label := fmt.Sprintf("c%d.%d", c, i)
			kind := actSubmit
			if i > 0 {
				kind = rapid.IntRange(0, actCount-1).Draw(t, label+".kind")
			}
			a := linAction{Kind: kind, Job: rapid.IntRange(0, 3).Draw(t, label+".job"), Key: rapid.SampledFrom(linKeys).Draw(t, label+".key")}
			if kind == actSubmit {
				p := linParams{
					Behave: rapid.IntRange(0, behaveCount-1).Draw(t, label+".behave"),
					Fail:   rapid.Bool().Draw(t, label+".fail"),
					Wait:   time.Duration(rapid.IntRange(0, 2000).Draw(t, label+".wait")) * time.Microsecond,
				}
				a.Spec = Spec{Kind: "lin", Target: a.Key, LockKey: a.Key, Params: p}
			}
			scripts[c] = append(scripts[c], a)
		}
	}
	return scripts
}

func TestJobsLinearizable(t *testing.T) {
	st := storetest.Open(t)
	rapid.Check(t, func(rt *rapid.T) {
		clients := rapid.IntRange(2, 4).Draw(rt, "clients")
		g := newLinRig(t, st, rapid.IntRange(1, 3).Draw(rt, "limit"), clients)
		scripts := drawLinScripts(rt, clients)
		fns := make([]func(), clients)
		for c := range clients {
			fns[c] = func() { g.client(t.Context(), c, scripts[c]) }
		}
		racetest.Together(fns...)
		g.settle(rt)
		if len(g.errs) > 0 {
			rt.Fatalf("invariants: %v", g.errs)
		}
		racetest.Linearizable(rt, linModel.ToModel(), g.h)
	})
}

func TestJobsExclusiveGate(t *testing.T) {
	st := storetest.Open(t)
	rapid.Check(t, func(rt *rapid.T) {
		g := newLinRig(t, st, rapid.IntRange(1, 3).Draw(rt, "limit"), 1)
		g.r.Register(Kind{Name: "excl", Handler: func(ctx context.Context, run *Run) (any, error) {
			release, err := run.Exclusive(ctx, OthersWait{Wait: 10 * time.Second, Poll: time.Millisecond, Stuck: time.Hour})
			if err != nil {
				return nil, err
			}
			g.gated.Store(true)
			if n := g.active.Load(); n > 0 {
				g.failf("exclusive job holds the gate while %d handlers run", n)
			}
			time.Sleep(time.Millisecond)
			g.gated.Store(false)
			release()
			return nil, nil
		}})
		n := rapid.IntRange(2, 12).Draw(rt, "jobs")
		specs := make([]Spec, n)
		for i := range n {
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("j%d.excl", i)) == 0 {
				specs[i] = Spec{Kind: "excl", Target: fmt.Sprint(i)}
				continue
			}
			key := rapid.SampledFrom(linKeys).Draw(rt, fmt.Sprintf("j%d.key", i))
			wait := time.Duration(rapid.IntRange(0, 2000).Draw(rt, fmt.Sprintf("j%d.wait", i))) * time.Microsecond
			specs[i] = Spec{Kind: "lin", Target: key, LockKey: key, Params: linParams{Behave: behaveIgnore, Wait: wait}}
		}
		fns := make([]func(), n)
		for i, spec := range specs {
			fns[i] = func() {
				j, err := g.r.Submit(t.Context(), spec)
				if err != nil {
					g.failf("submit: %v", err)
					return
				}
				g.mu.Lock()
				g.ids = append(g.ids, j.ID)
				g.mu.Unlock()
			}
		}
		racetest.Together(fns...)
		g.settle(rt)
		if len(g.errs) > 0 {
			rt.Fatalf("invariants: %v", g.errs)
		}
	})
}
