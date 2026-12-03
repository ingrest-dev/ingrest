package crash

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	keep         = 200
	keepUI       = 50
	maxStack     = 64 << 10
	maxIssueURL  = 8000
	uiPerHour    = 30
	issueStack   = 6000
	issueMessage = 1000
)

var ErrNotFound = errors.New("crash not found")

type Host struct {
	Version        string
	Channel        string
	OS             string
	Kernel         string
	Arch           string
	Virtualization string
}

type Deps struct {
	Store    *store.Store
	Dir      string
	Current  string
	Host     func(ctx context.Context) Host
	Notify   func(ctx context.Context, e CrashEntry)
	OnChange func(op, target string)
	Now      func() time.Time
}

type CrashEntry struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind" enum:"fatal,panic,ui"`
	Source    string    `json:"source"`
	Message   string    `json:"message"`
	Version   string    `json:"version"`
	Count     int64     `json:"count"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen"`
}

type CrashDetail struct {
	CrashEntry
	Stack    string `json:"stack" doc:"Own frames of the first goroutine"`
	Report   string `json:"report" doc:"Full report to paste into an issue"`
	IssueURL string `json:"issue_url" doc:"Prefilled GitHub issue form"`
}

type Service struct {
	d  Deps
	mu sync.Mutex
	ui []time.Time
}

func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	if d.Host == nil {
		d.Host = func(context.Context) Host { return Host{Version: version.Version} }
	}
	return &Service{d: d}
}

func (s *Service) Sink(ctx context.Context) func(Event) {
	return func(ev Event) {
		if _, err := s.Record(ctx, ev); err != nil && ctx.Err() == nil {
			slog.Warn("record crash", "err", err)
		}
	}
}

func (s *Service) Record(ctx context.Context, ev Event) (CrashEntry, error) {
	if ev.Kind == KindUI && !s.allowUI() {
		return CrashEntry{}, nil
	}
	ev.Message = textx.Cut(strings.TrimSpace(ev.Message), 4000)
	ev.Stack = textx.Cut(ev.Stack, maxStack)
	var sig string
	if ev.Kind == KindUI {
		h := sha256.Sum256([]byte(ev.Kind + "\x00" + Shape(firstLine(ev.Message)) + "\x00" + Shape(ev.Source)))
		sig = hex.EncodeToString(h[:16])
	} else {
		sig = Signature(ev)
	}
	now := s.d.Now()
	row, err := s.d.Store.Q.RecordCrash(ctx, db.RecordCrashParams{
		ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Kind: ev.Kind, Source: textx.Cut(ev.Source, 200),
		Message: ev.Message, Stack: ev.Stack, Signature: sig, Version: cmp.Or(ev.Version, version.Version), CreatedAt: now, LastSeen: now,
	})
	if err != nil {
		return CrashEntry{}, err
	}
	if ev.Kind == KindUI {
		_ = s.d.Store.Q.PruneUICrashes(ctx, db.PruneUICrashesParams{NodeID: store.LocalNode, Keep: keepUI})
	} else {
		_ = s.d.Store.Q.PruneCrashes(ctx, db.PruneCrashesParams{NodeID: store.LocalNode, Keep: keep})
	}
	e := entryOf(row)
	if row.Count == 1 && s.d.Notify != nil {
		s.d.Notify(ctx, e)
	}
	if s.d.OnChange != nil {
		s.d.OnChange("crashRecorded", e.ID)
	}
	return e, nil
}

func (s *Service) allowUI() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.d.Now()
	kept := s.ui[:0]
	for _, t := range s.ui {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	s.ui = kept
	if len(s.ui) >= uiPerHour {
		return false
	}
	s.ui = append(s.ui, now)
	return true
}

func (s *Service) Collect(ctx context.Context) error {
	files, err := filepath.Glob(filepath.Join(s.d.Dir, "*.log"))
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		if f == s.d.Current {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if strings.TrimSpace(string(raw)) != "" {
			ev := ParseFatal(string(raw))
			ev.Version = FileVersion(f)
			if _, err := s.Record(ctx, ev); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := os.Remove(f); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) List(ctx context.Context) ([]CrashEntry, error) {
	rows, err := s.d.Store.Q.ListCrashes(ctx, db.ListCrashesParams{NodeID: store.LocalNode, Limit: keep + keepUI})
	if err != nil {
		return nil, err
	}
	out := make([]CrashEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, entryOf(r))
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (CrashDetail, error) {
	row, err := s.d.Store.Q.GetCrash(ctx, db.GetCrashParams{NodeID: store.LocalNode, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return CrashDetail{}, ErrNotFound
	}
	if err != nil {
		return CrashDetail{}, err
	}
	host := s.d.Host(ctx)
	host.Version = row.Version
	d := CrashDetail{CrashEntry: entryOf(row), Stack: ownStack(row)}
	d.Report = report(row, host)
	d.IssueURL = issueURL(row, host, d.Stack)
	return d, nil
}

func (s *Service) Delete(ctx context.Context, id string) error {
	n, err := s.d.Store.Q.DeleteCrash(ctx, db.DeleteCrashParams{NodeID: store.LocalNode, ID: id})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if s.d.OnChange != nil {
		s.d.OnChange("crashDeleted", id)
	}
	return nil
}

func (s *Service) Clear(ctx context.Context) (int64, error) {
	n, err := s.d.Store.Q.DeleteCrashes(ctx, store.LocalNode)
	if err == nil && s.d.OnChange != nil {
		s.d.OnChange("crashesCleared", "")
	}
	return n, err
}

func entryOf(r db.Crash) CrashEntry {
	return CrashEntry{ID: r.ID, Kind: r.Kind, Source: r.Source, Message: r.Message, Version: r.Version, Count: r.Count, CreatedAt: r.CreatedAt, LastSeen: r.LastSeen}
}

func ownStack(r db.Crash) string {
	if r.Kind == KindUI {
		return textx.Cut(r.Stack, issueStack)
	}
	return OwnStack(r.Stack, issueStack)
}

func system(h Host) string {
	parts := []string{h.OS, "kernel " + h.Kernel, h.Arch}
	if h.Virtualization != "" {
		parts = append(parts, h.Virtualization)
	}
	return strings.Join(parts, ", ")
}

func report(r db.Crash, h Host) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Ingrest crash report\n\nKind: %s\nSource: %s\nVersion: %s\nChannel: %s\nSystem: %s\n", r.Kind, r.Source, h.Version, h.Channel, system(h))
	fmt.Fprintf(&b, "Seen: %d times, first %s, last %s\n\n", r.Count, r.CreatedAt.Format(time.RFC3339), r.LastSeen.Format(time.RFC3339))
	fmt.Fprintf(&b, "Message:\n%s\n\nStack:\n%s\n", r.Message, r.Stack)
	return b.String()
}

func issueURL(r db.Crash, h Host, stack string) string {
	build := func(stack string) string {
		q := url.Values{}
		q.Set("template", "crash.yml")
		q.Set("title", "Crash: "+textx.Cut(firstLine(r.Message), 120))
		q.Set("kind", r.Kind)
		q.Set("source", r.Source)
		q.Set("version", h.Version)
		q.Set("channel", h.Channel)
		q.Set("os", h.OS)
		q.Set("kernel", h.Kernel)
		q.Set("arch", h.Arch)
		q.Set("virtualization", h.Virtualization)
		q.Set("message", textx.Cut(r.Message, issueMessage))
		q.Set("stack", stack)
		return version.RepoURL + "/issues/new?" + q.Encode()
	}
	u := build(stack)
	for len(u) > maxIssueURL && stack != "" {
		lines := strings.Split(stack, "\n")
		stack = strings.Join(lines[:max(0, len(lines)-2)], "\n")
		u = build(stack)
	}
	return u
}
