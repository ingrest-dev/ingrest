package components

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/ingrest-dev/ingrest/internal/updlog"
)

const (
	JobUpdate   = "components.update"
	JobRollback = "components.rollback"
	LockKey     = "components"
	maxBad      = 20
)

var (
	ErrUnknown    = errors.New("unknown component")
	ErrInstance   = errors.New("this component updates per instance, from its PostgreSQL page")
	ErrNoUpdate   = errors.New("no newer version of this component in the channel")
	ErrNoPrevious = errors.New("no previous version to return to")
)

type Logf func(string, ...any)

type rejectedError struct{ err error }

func (e *rejectedError) Error() string { return e.err.Error() }
func (e *rejectedError) Unwrap() error { return e.err }

func Reject(err error) error {
	if err == nil {
		return nil
	}
	return &rejectedError{err}
}

func RejectMissing(err error) error {
	if cerrdefs.IsNotFound(err) {
		return Reject(err)
	}
	return err
}

func IsRejected(err error) bool {
	var r *rejectedError
	return errors.As(err, &r)
}

type Applier struct {
	Used     func(ctx context.Context) bool
	Drop     func(ctx context.Context, ref string) (bool, error)
	Verify   func(ctx context.Context, e Entry, logf Logf) error
	Activate func(ctx context.Context, logf Logf) error
}

var verifyTimeout = 30 * time.Minute

func (s *Service) Register(name string, a Applier) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appliers[name] = a
}

func (s *Service) applier(name string) Applier {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appliers[name]
}

func version(k Known, e Entry) string {
	if k.Tool {
		return e.Version
	}
	return Tag(e.Ref)
}

func label(k Known, e Entry) string {
	if k.Tool {
		return e.Version
	}
	d := Digest(e.Ref)
	if len(d) > 8 {
		d = d[:8]
	}
	if d == "" {
		return Tag(e.Ref)
	}
	return Tag(e.Ref) + " · " + d
}

func badKey(k Known, e Entry) string {
	if k.Tool {
		return e.Version
	}
	return e.Ref
}

func isBad(st *State, k Known, e Entry) bool {
	return slices.Contains(st.Bad[k.Name], badKey(k, e))
}

func (s *Service) candidate(k Known, st *State, cur Entry, applied, withBad bool) (Entry, bool, bool) {
	var best Entry
	var rebuild, found bool
	for _, e := range st.Entries {
		if e.Name != k.Name || (!withBad && isBad(st, k, e)) || Validate(k, e, s.d.Panel) != nil {
			continue
		}
		newer, rb := s.newer(k, e, cur, applied)
		if !newer {
			continue
		}
		if !found || Newer(e.Version, best.Version) || (SameVersion(e.Version, best.Version) && later(e, best)) {
			best, rebuild, found = e, rb, true
		}
	}
	return best, rebuild, found
}

func later(a, b Entry) bool {
	return a.Published != nil && (b.Published == nil || a.Published.After(*b.Published))
}

type Candidate struct {
	Name     string
	Current  string
	Next     string
	Key      string
	Security bool
	Tool     bool
}

func (s *Service) Candidates(ctx context.Context) ([]Candidate, error) {
	st, err := s.State(ctx)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, k := range s.d.Known {
		if k.Instance {
			continue
		}
		cur, applied := s.current(k)
		if e, _, ok := s.candidate(k, st, cur, applied, false); ok {
			out = append(out, Candidate{Name: k.Name, Current: version(k, cur), Next: e.Version, Key: badKey(k, e), Security: e.Security, Tool: k.Tool})
		}
	}
	return out, nil
}

func (s *Service) Security(name, ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.applied[name]
	return ok && e.Ref == ref && e.Security
}

func (s *Service) switchable(name string) (Known, error) {
	k, ok := s.known(name)
	if !ok {
		return k, ErrUnknown
	}
	if k.Instance {
		return k, ErrInstance
	}
	return k, nil
}

func (s *Service) CanUpdate(ctx context.Context, name string) (string, error) {
	k, err := s.switchable(name)
	if err != nil {
		return "", err
	}
	st, err := s.State(ctx)
	if err != nil {
		return "", err
	}
	cur, applied := s.current(k)
	e, _, ok := s.candidate(k, st, cur, applied, true)
	if !ok {
		return "", ErrNoUpdate
	}
	return badKey(k, e), nil
}

func (s *Service) wanted(k Known, st *State, cur Entry, applied bool, r updateReq) (Entry, bool) {
	if r.Want == "" {
		e, _, ok := s.candidate(k, st, cur, applied, !r.Auto)
		return e, ok
	}
	for _, e := range st.Entries {
		if e.Name != k.Name || badKey(k, e) != r.Want || Validate(k, e, s.d.Panel) != nil || (r.Auto && isBad(st, k, e)) {
			continue
		}
		if newer, _ := s.newer(k, e, cur, applied); newer {
			return e, true
		}
	}
	return Entry{}, false
}

func (s *Service) CanRollback(ctx context.Context, name string) error {
	k, err := s.switchable(name)
	if err != nil {
		return err
	}
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	if _, ok := st.Previous[k.Name]; !ok {
		return ErrNoPrevious
	}
	return nil
}

func (s *Service) mutate(ctx context.Context, fn func(st *State) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	if st.Applied == nil {
		st.Applied = map[string]Entry{}
	}
	if st.Previous == nil {
		st.Previous = map[string]Entry{}
	}
	if st.Bad == nil {
		st.Bad = map[string][]string{}
	}
	if st.Pending == nil {
		st.Pending = map[string]Pending{}
	}
	if st.Floors == nil {
		st.Floors = map[string]FloorMark{}
	}
	if err := fn(st); err != nil {
		return err
	}
	if err := s.save(ctx, st); err != nil {
		return err
	}
	return s.Load(ctx)
}

func markBad(st *State, k Known, e Entry) {
	key := badKey(k, e)
	list := slices.DeleteFunc(st.Bad[k.Name], func(v string) bool { return v == key })
	list = append(list, key)
	if len(list) > maxBad {
		list = list[len(list)-maxBad:]
	}
	st.Bad[k.Name] = list
}

func clearBad(st *State, k Known, e Entry) {
	key := badKey(k, e)
	st.Bad[k.Name] = slices.DeleteFunc(st.Bad[k.Name], func(v string) bool { return v == key })
	if len(st.Bad[k.Name]) == 0 {
		delete(st.Bad, k.Name)
	}
}

func (s *Service) Update(ctx context.Context, name string, logf Logf) (from, to string, err error) {
	return s.update(ctx, updateReq{Name: name}, logf)
}

type updateReq struct {
	Name  string
	Auto  bool
	Want  string
	JobID string
	Actor string
}

func (s *Service) update(ctx context.Context, r updateReq, logf Logf) (from, to string, err error) {
	name := r.Name
	k, err := s.switchable(name)
	if err != nil {
		return "", "", err
	}
	st, err := s.State(ctx)
	if err != nil {
		return "", "", err
	}
	cur, applied := s.current(k)
	e, ok := s.wanted(k, st, cur, applied, r)
	if !ok {
		return "", "", ErrNoUpdate
	}
	from, to = label(k, cur), label(k, e)
	a := s.applier(name)
	steady := func() bool { return true }
	if !k.Tool {
		steady = s.engineSteady()
	}
	switch {
	case a.Verify == nil:
	case a.Used != nil && !a.Used(ctx):
		logf("%s is not in use: switching without a check, the new version starts with its first use", name)
	default:
		logf("Checking %s %s", name, to)
		vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
		err := a.Verify(vctx, e, logf)
		timedOut := vctx.Err() != nil
		cancel()
		if err != nil {
			err = fmt.Errorf("%s %s did not pass the check: %w", name, to, err)
			if ctx.Err() == nil && !timedOut && IsRejected(err) && steady() {
				err = errors.Join(err, s.mutate(ctx, func(st *State) error { markBad(st, k, e); return nil }))
			}
			s.dropUnused(context.WithoutCancel(ctx), k, logf, e.Ref)
			return from, to, err
		}
	}
	var before Pending
	if err := s.mutate(ctx, func(st *State) error {
		before = Pending{JobID: r.JobID, Actor: r.Actor, From: from, To: to, Applied: entryOf(st.Applied, name), Previous: entryOf(st.Previous, name), Floor: floorOf(st.Floors, name)}
		st.Previous[name] = st.Applied[name]
		st.Applied[name] = e
		clearBad(st, k, e)
		if !k.Tool {
			st.Floors[name] = FloorMark{Ref: e.Ref, Floor: k.Floor}
		}
		if a.Activate != nil {
			st.Pending[name] = before
		}
		return nil
	}); err != nil {
		return from, to, err
	}
	logf("Switched %s to %s", name, to)
	dropped := ""
	if before.Previous != nil {
		dropped = s.previousRef(k, map[string]Entry{name: *before.Previous})
	}
	defer func() { s.dropUnused(context.WithoutCancel(ctx), k, logf, dropped, e.Ref) }()
	if a.Activate == nil {
		return from, to, nil
	}
	aerr := a.Activate(ctx, logf)
	if aerr == nil {
		if err := s.mutate(context.WithoutCancel(ctx), func(st *State) error { delete(st.Pending, name); return nil }); err != nil {
			logf("Warning: %v", err)
		}
		return from, to, nil
	}
	logf("%s %s failed: %v; returning to %s", name, to, aerr, from)
	held := ctx.Err() == nil && steady()
	if !held {
		logf("The container engine restarted or stopped meanwhile; %s %s is not blamed", name, to)
	}
	if err := s.mutate(context.WithoutCancel(ctx), func(st *State) error {
		before.restore(st, name)
		if held {
			markBad(st, k, e)
		}
		return nil
	}); err != nil {
		return from, to, errors.Join(aerr, err)
	}
	if err := a.Activate(context.WithoutCancel(ctx), logf); err != nil {
		return from, to, errors.Join(aerr, fmt.Errorf("restore %s: %w", from, err))
	}
	return from, to, aerr
}

func (s *Service) engineSteady() func() bool {
	if s.d.EngineEpoch == nil {
		return func() bool { return true }
	}
	before := s.d.EngineEpoch()
	return func() bool { return before != "" && s.d.EngineEpoch() == before }
}

func entryOf(m map[string]Entry, name string) *Entry {
	if v, ok := m[name]; ok {
		return &v
	}
	return nil
}

func floorOf(m map[string]FloorMark, name string) *FloorMark {
	if v, ok := m[name]; ok {
		return &v
	}
	return nil
}

func put(m map[string]Entry, name string, e *Entry) {
	if e == nil {
		delete(m, name)
		return
	}
	m[name] = *e
}

func (p Pending) restore(st *State, name string) {
	put(st.Applied, name, p.Applied)
	put(st.Previous, name, p.Previous)
	if p.Floor == nil {
		delete(st.Floors, name)
	} else {
		st.Floors[name] = *p.Floor
	}
	delete(st.Pending, name)
}

func (s *Service) Start(ctx context.Context) error {
	return errors.Join(s.Recover(ctx), s.Load(ctx))
}

func (s *Service) Recover(ctx context.Context) error {
	var left map[string]Pending
	if err := s.mutate(ctx, func(st *State) error {
		left = maps.Clone(st.Pending)
		for name, p := range left {
			p.restore(st, name)
		}
		return nil
	}); err != nil {
		return err
	}
	for name, p := range left {
		updlog.Record(ctx, s.d.History, updlog.UpdateEntry{
			Kind: updlog.KindComponent, Object: name, From: p.From, To: p.To, Actor: p.Actor, JobID: p.JobID,
			Result: updlog.ResultFail, Error: "interrupted by a panel restart; the previous version is back",
		})
	}
	return nil
}

func (s *Service) Rollback(ctx context.Context, name string, logf Logf) (from, to string, err error) {
	k, err := s.switchable(name)
	if err != nil {
		return "", "", err
	}
	cur, _ := s.current(k)
	from = label(k, cur)
	var before Pending
	var bad []string
	if err := s.mutate(ctx, func(st *State) error {
		prev, ok := st.Previous[name]
		if !ok {
			return ErrNoPrevious
		}
		before = Pending{Applied: entryOf(st.Applied, name), Previous: entryOf(st.Previous, name), Floor: floorOf(st.Floors, name)}
		bad = slices.Clone(st.Bad[name])
		if v, ok := st.Applied[name]; ok {
			markBad(st, k, v)
		}
		if prev.Name == "" {
			delete(st.Applied, name)
		} else {
			st.Applied[name] = prev
		}
		delete(st.Previous, name)
		return nil
	}); err != nil {
		return from, "", err
	}
	now, _ := s.current(k)
	to = label(k, now)
	logf("Returned %s to %s", name, to)
	if a := s.applier(name); a.Activate != nil {
		if err := a.Activate(ctx, logf); err != nil {
			logf("%s %s failed: %v; keeping %s", name, to, err, from)
			return from, to, s.undoRollback(ctx, a, name, from, before, bad, err, logf)
		}
	}
	s.dropUnused(context.WithoutCancel(ctx), k, logf, cur.Ref)
	return from, to, nil
}

func (s *Service) undoRollback(ctx context.Context, a Applier, name, from string, before Pending, bad []string, cause error, logf Logf) error {
	ctx = context.WithoutCancel(ctx)
	if err := s.mutate(ctx, func(st *State) error {
		before.restore(st, name)
		if bad == nil {
			delete(st.Bad, name)
		} else {
			st.Bad[name] = bad
		}
		return nil
	}); err != nil {
		return errors.Join(cause, err)
	}
	if err := a.Activate(ctx, logf); err != nil {
		return errors.Join(cause, fmt.Errorf("restore %s: %w", from, err))
	}
	return cause
}

func (s *Service) previousRef(k Known, prev map[string]Entry) string {
	p, ok := prev[k.Name]
	switch {
	case !ok:
		return ""
	case p.Name == "":
		return k.Floor
	}
	return p.Ref
}

func (s *Service) dropUnused(ctx context.Context, k Known, logf Logf, refs ...string) {
	drop := s.d.DropImage
	if a := s.applier(k.Name); a.Drop != nil {
		drop = a.Drop
	}
	if k.Tool || drop == nil {
		return
	}
	st, err := s.State(ctx)
	if err != nil {
		return
	}
	cur, _ := s.current(k)
	keep := map[string]bool{"": true, cur.Ref: true, s.previousRef(k, st.Previous): true}
	for _, ref := range refs {
		if keep[ref] {
			continue
		}
		keep[ref] = true
		removed, err := drop(ctx, ref)
		switch {
		case err != nil:
			logf("Could not remove the unused image %s: %v", ref, err)
		case removed:
			logf("Removed the unused image %s", ref)
		}
	}
}

func (s *Service) record(ctx context.Context, actor, jobID, name, from, to, result string, err error) {
	e := updlog.UpdateEntry{Kind: updlog.KindComponent, Object: name, From: from, To: to, Actor: actor, Result: result, JobID: jobID}
	if err != nil {
		if errors.Is(err, ErrNoUpdate) || errors.Is(err, ErrNoPrevious) {
			return
		}
		e.Result, e.Error = updlog.ResultFail, err.Error()
	}
	updlog.Record(ctx, s.d.History, e)
}
