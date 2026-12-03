package components

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

const (
	ManifestKind = "components"
	File         = "components.json"
	BetaFile     = "components-beta.json"
	TaskKey      = "components.check"
	stateKey     = "components.state"
)

var Arches = []string{"amd64", "arm64"}

var ErrNotConfigured = errors.New("no components channel")

func FileFor(channel string) string {
	if channel == "beta" {
		return BetaFile
	}
	return File
}

type ToolEntry struct {
	Version string            `json:"version"`
	SHA256  map[string]string `json:"sha256"`
}

type Entry struct {
	Name     string     `json:"name"`
	Version  string     `json:"version"`
	Ref      string     `json:"ref,omitempty"`
	Tool     *ToolEntry `json:"tool,omitempty"`
	MinPanel string     `json:"min_panel,omitempty"`
	Security bool       `json:"security,omitempty"`

	Serial    int64      `json:"serial,omitempty"`
	Published *time.Time `json:"published_at,omitempty"`
}

type Manifest struct {
	Kind        string    `json:"kind"`
	Serial      int64     `json:"serial"`
	PublishedAt time.Time `json:"published_at"`
	Entries     []Entry   `json:"entries"`
}

type Known struct {
	Name     string
	Floor    string
	Tool     bool
	Major    int
	Instance bool
}

type Rejected struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

type State struct {
	Channel   string               `json:"channel,omitempty"`
	Serial    int64                `json:"serial"`
	CheckedAt *time.Time           `json:"checked_at,omitempty"`
	Error     string               `json:"error,omitempty"`
	Entries   []Entry              `json:"entries"`
	Rejected  []Rejected           `json:"rejected,omitempty"`
	Applied   map[string]Entry     `json:"applied,omitempty"`
	Previous  map[string]Entry     `json:"previous,omitempty"`
	Bad       map[string][]string  `json:"bad,omitempty"`
	Pending   map[string]Pending   `json:"pending,omitempty"`
	Floors    map[string]FloorMark `json:"floors,omitempty"`
}

type FloorMark struct {
	Ref   string `json:"ref"`
	Floor string `json:"floor"`
}

type Pending struct {
	JobID    string     `json:"job_id,omitempty"`
	Actor    string     `json:"actor,omitempty"`
	From     string     `json:"from"`
	To       string     `json:"to"`
	Applied  *Entry     `json:"applied,omitempty"`
	Previous *Entry     `json:"previous,omitempty"`
	Floor    *FloorMark `json:"floor,omitempty"`
}

type Status struct {
	Name      string
	Current   string
	Available string
	Rebuild   bool
	Security  bool
	Held      bool
	Previous  string
	Attempt   string
	Instance  bool
	CheckedAt *time.Time
	Error     string
}

type Source struct {
	Base    string
	Channel string
	Key     *minisign.PublicKey
}

type Deps struct {
	Store   *store.Store
	Known   []Known
	Panel   string
	Built   time.Time
	Channel func(ctx context.Context) (Source, error)
	Fetch   func(ctx context.Context, src Source) ([]byte, error)
	History updlog.Recorder

	DropImage   func(ctx context.Context, ref string) (bool, error)
	AfterCheck  func(ctx context.Context)
	EngineEpoch func() string
}

type Service struct {
	d        Deps
	mu       sync.Mutex
	applied  map[string]Entry
	writeMu  sync.Mutex
	appliers map[string]Applier
}

func New(d Deps) *Service {
	if d.Fetch == nil {
		d.Fetch = func(ctx context.Context, src Source) ([]byte, error) {
			return relchan.Fetch(ctx, relchan.Client(), src.Key, strings.TrimRight(src.Base, "/"), FileFor(src.Channel))
		}
	}
	return &Service{d: d, applied: map[string]Entry{}, appliers: map[string]Applier{}}
}

func (s *Service) Load(ctx context.Context) error {
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.applied = map[string]Entry{}
	for name, e := range st.Applied {
		if k, ok := s.known(name); ok && Validate(k, e, s.d.Panel) == nil && (s.aboveFloor(k, e) || st.Floors[name] == FloorMark{Ref: e.Ref, Floor: k.Floor}) {
			s.applied[name] = e
		}
	}
	return nil
}

func (s *Service) aboveFloor(k Known, e Entry) bool {
	if k.Tool {
		return Newer(e.Tool.Version, k.Floor)
	}
	tag, floor := Tag(e.Ref), Tag(k.Floor)
	if Newer(tag, floor) {
		return true
	}
	return SameVersion(tag, floor) && Digest(e.Ref) != Digest(k.Floor) && e.Published != nil && e.Published.After(s.d.Built)
}

func (s *Service) newer(k Known, e Entry, cur Entry, applied bool) (newer, rebuild bool) {
	if k.Tool {
		return Newer(e.Version, cur.Version), false
	}
	tag, ct := Tag(e.Ref), Tag(cur.Ref)
	if Newer(tag, ct) {
		return true, false
	}
	if !SameVersion(tag, ct) || Digest(e.Ref) == Digest(cur.Ref) {
		return false, false
	}
	if applied {
		later := e.Published != nil && (cur.Published == nil || e.Published.After(*cur.Published))
		return later, later
	}
	ok := s.aboveFloor(k, e)
	return ok, ok
}

func (s *Service) Image(name string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.applied[name]
	return e.Ref, ok && e.Ref != ""
}

func (s *Service) Tool(name string) (Tool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.applied[name]
	if !ok || e.Tool == nil {
		return Tool{}, false
	}
	return Tool{Version: e.Tool.Version, SHA256: e.Tool.SHA256}, true
}

func (s *Service) known(name string) (Known, bool) {
	for _, k := range s.d.Known {
		if k.Name == name {
			return k, true
		}
	}
	return Known{}, false
}

func (s *Service) State(ctx context.Context) (*State, error) {
	out := &State{Entries: []Entry{}}
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, stateKey, out); err != nil {
		return nil, err
	}
	if out.Entries == nil {
		out.Entries = []Entry{}
	}
	return out, nil
}

func (s *Service) save(ctx context.Context, st *State) error {
	return store.SaveJSON(ctx, s.d.Store.Q, stateKey, st)
}

func (s *Service) Check(ctx context.Context) (*State, error) {
	m, channel, err := s.fetch(ctx)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	st, serr := s.State(ctx)
	if serr != nil {
		return nil, serr
	}
	if channel != "" && channel != st.Channel {
		st.Channel, st.Serial, st.Entries, st.Rejected = channel, 0, []Entry{}, nil
	}
	if errors.Is(err, ErrNotConfigured) {
		if st.Error == "" {
			return st, nil
		}
		st.Error = ""
		if err := s.save(ctx, st); err != nil {
			return nil, err
		}
		return st, nil
	}
	now := time.Now().UTC()
	st.CheckedAt, st.Error = &now, ""
	if err != nil {
		st.Error = err.Error()
	} else if m.Serial < st.Serial {
		st.Error = fmt.Sprintf("manifest serial %d is older than the accepted %d", m.Serial, st.Serial)
	} else {
		st.Serial, st.Entries, st.Rejected = m.Serial, []Entry{}, nil
		for _, e := range m.Entries {
			k, ok := s.known(e.Name)
			if !ok {
				st.Rejected = append(st.Rejected, Rejected{e.Name, e.Version, "unknown component"})
				continue
			}
			if err := Validate(k, e, s.d.Panel); err != nil {
				st.Rejected = append(st.Rejected, Rejected{e.Name, e.Version, err.Error()})
				continue
			}
			published := m.PublishedAt
			e.Serial, e.Published = m.Serial, &published
			st.Entries = append(st.Entries, e)
		}
	}
	accepted := s.acceptInstances(st)
	if err := s.save(ctx, st); err != nil {
		return nil, err
	}
	if accepted {
		if err := s.Load(ctx); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func (s *Service) acceptInstances(st *State) bool {
	accepted := false
	for _, k := range s.d.Known {
		if !k.Instance {
			continue
		}
		cur, applied := s.current(k)
		e, _, ok := s.candidate(k, st, cur, applied, false)
		if !ok {
			continue
		}
		if st.Applied == nil {
			st.Applied = map[string]Entry{}
		}
		st.Applied[k.Name], accepted = e, true
	}
	return accepted
}

func (s *Service) fetch(ctx context.Context) (*Manifest, string, error) {
	if s.d.Channel == nil {
		return nil, "", ErrNotConfigured
	}
	src, err := s.d.Channel(ctx)
	if err != nil {
		return nil, src.Channel, err
	}
	raw, err := s.d.Fetch(ctx, src)
	if err != nil {
		return nil, src.Channel, fmt.Errorf("components manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, src.Channel, fmt.Errorf("components manifest: %w", err)
	}
	if m.Kind != ManifestKind {
		return nil, src.Channel, fmt.Errorf("components manifest has kind %q", m.Kind)
	}
	return &m, src.Channel, nil
}

func (s *Service) Status(ctx context.Context) ([]Status, error) {
	st, err := s.State(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Status, 0, len(s.d.Known))
	for _, k := range s.d.Known {
		row := Status{Name: k.Name, CheckedAt: st.CheckedAt, Error: st.Error, Instance: k.Instance}
		cur, applied := s.current(k)
		row.Current = version(k, cur)
		if e, rebuild, ok := s.candidate(k, st, cur, applied, true); ok {
			row.Available, row.Rebuild, row.Security = e.Version, rebuild, e.Security
			row.Held, row.Attempt = isBad(st, k, e), label(k, e)
		}
		if prev, ok := st.Previous[k.Name]; ok && !k.Instance {
			row.Previous = Tag(k.Floor)
			if k.Tool {
				row.Previous = k.Floor
			}
			if prev.Name != "" {
				row.Previous = version(k, prev)
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Service) current(k Known) (Entry, bool) {
	if k.Tool {
		t := ToolPin(k.Name, Tool{Version: k.Floor})
		return Entry{Name: k.Name, Version: t.Version}, t.Version != k.Floor
	}
	ref := Image(k.Name, k.Floor)
	s.mu.Lock()
	e, ok := s.applied[k.Name]
	s.mu.Unlock()
	if ok && e.Ref == ref {
		return e, true
	}
	return Entry{Name: k.Name, Version: Tag(ref), Ref: ref}, false
}

func (s *Service) Task() systasks.Task {
	return systasks.Task{Key: TaskKey, Every: time.Hour, First: 5 * time.Minute, Pausable: true, Installs: true, RunNowInstalls: true, Run: func(ctx context.Context, _ bool) error {
		st, err := s.Check(ctx)
		if err != nil {
			return err
		}
		if s.d.AfterCheck != nil {
			s.d.AfterCheck(ctx)
		}
		if st.Error != "" {
			return errors.New(st.Error)
		}
		return nil
	}}
}

func hexSum(v string) bool {
	b, err := hex.DecodeString(v)
	return err == nil && len(b) == 32
}

func family(tag string) string {
	_, rest, ok := strings.Cut(tag, "-")
	if !ok {
		return ""
	}
	var parts []string
	for p := range strings.SplitSeq(rest, "-") {
		p = strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' || r == '.' {
				return -1
			}
			return r
		}, p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "-")
}

func Validate(k Known, e Entry, panel string) error {
	if !relchan.Satisfies(panel, e.MinPanel) {
		return fmt.Errorf("needs panel %s", e.MinPanel)
	}
	if k.Tool {
		if e.Tool == nil || e.Ref != "" {
			return errors.New("a tool entry needs tool and no ref")
		}
		if numbers(e.Tool.Version) == nil || e.Version != e.Tool.Version {
			return fmt.Errorf("tool version %q", e.Tool.Version)
		}
		for _, a := range Arches {
			if !hexSum(e.Tool.SHA256[a]) {
				return fmt.Errorf("no sha256 for %s", a)
			}
		}
		return nil
	}
	if e.Tool != nil {
		return errors.New("an image entry has no tool")
	}
	repo, digest, ok := strings.Cut(e.Ref, "@sha256:")
	if !ok || !hexSum(digest) {
		return errors.New("the image must be pinned by digest")
	}
	if engine.RefRepo(repo) != engine.RefRepo(k.Floor) {
		return fmt.Errorf("image of %s, not %s", engine.RefRepo(repo), engine.RefRepo(k.Floor))
	}
	tag := Tag(e.Ref)
	if numbers(Version(e.Ref)) == nil || e.Version != tag {
		return fmt.Errorf("version %q does not match tag %q", e.Version, tag)
	}
	if family(tag) != family(Tag(k.Floor)) {
		return fmt.Errorf("base %q differs from %q", family(tag), family(Tag(k.Floor)))
	}
	if k.Major != 0 && numbers(Version(e.Ref))[0] != k.Major {
		return fmt.Errorf("PostgreSQL major changes from %d", k.Major)
	}
	return nil
}
