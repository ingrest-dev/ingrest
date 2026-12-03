package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Entry struct {
	Source    string
	Actor     string
	IP        string
	Operation string
	Target    string
	Status    int
	Details   map[string]any
}

type Recorder struct {
	st       *store.Store
	mu       sync.Mutex
	onRecord func()
}

func NewRecorder(st *store.Store) *Recorder { return &Recorder{st: st} }

func (r *Recorder) OnRecord(fn func()) {
	r.mu.Lock()
	r.onRecord = fn
	r.mu.Unlock()
}

func (r *Recorder) Record(ctx context.Context, e Entry) {
	details := []byte("{}")
	if len(e.Details) > 0 {
		if b, err := json.Marshal(e.Details); err == nil {
			details = b
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx = context.WithoutCancel(ctx)
	err := r.st.Tx(ctx, func(q *db.Queries) error {
		prev, err := q.LastAuditHash(ctx)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		row := db.AuditLog{
			ID:        uuid.Must(uuid.NewV7()).String(),
			CreatedAt: store.Now(),
			Source:    e.Source,
			Actor:     e.Actor,
			IP:        e.IP,
			Operation: e.Operation,
			Target:    e.Target,
			Status:    int64(e.Status),
			Details:   string(details),
			PrevHash:  prev,
		}
		row.Hash = Hash(row)
		return q.CreateAuditEntry(ctx, db.CreateAuditEntryParams(row))
	})
	if err != nil {
		slog.Error("audit write failed", "operation", e.Operation, "err", err)
		return
	}
	if r.onRecord != nil {
		r.onRecord()
	}
}

func Hash(e db.AuditLog) string {
	b, _ := json.Marshal([]any{e.PrevHash, e.ID, e.CreatedAt.UTC().Format(time.RFC3339Nano), e.Source, e.Actor, e.IP, e.Operation, e.Target, e.Status, e.Details})
	return textx.SHA256Hex(b)
}

type Verification struct {
	OK       bool   `json:"ok"`
	Checked  int    `json:"checked" doc:"Entries with a hash that were checked"`
	Legacy   int    `json:"legacy" doc:"Entries written before the hash chain existed"`
	FirstID  string `json:"first_id,omitempty"`
	LastID   string `json:"last_id,omitempty"`
	BrokenAt string `json:"broken_at,omitempty" doc:"First entry whose hash or link does not match"`
	Reason   string `json:"reason,omitempty" enum:"hash,link,unhashed"`
}

func Verify(ctx context.Context, st *store.Store) (Verification, error) {
	out := Verification{OK: true}
	after, prev := "", ""
	for {
		rows, err := st.Q.ListAuditChain(ctx, db.ListAuditChainParams{AfterID: after, Lim: 1000})
		if err != nil {
			return out, err
		}
		for _, e := range rows {
			after = e.ID
			if e.Hash == "" {
				if out.Checked > 0 {
					out.OK, out.BrokenAt, out.Reason = false, e.ID, "unhashed"
					return out, nil
				}
				out.Legacy++
				continue
			}
			if out.Checked > 0 && e.PrevHash != prev {
				out.OK, out.BrokenAt, out.Reason = false, e.ID, "link"
				return out, nil
			}
			if Hash(e) != e.Hash {
				out.OK, out.BrokenAt, out.Reason = false, e.ID, "hash"
				return out, nil
			}
			if out.Checked == 0 {
				out.FirstID = e.ID
			}
			out.Checked++
			out.LastID, prev = e.ID, e.Hash
		}
		if len(rows) < 1000 {
			return out, nil
		}
	}
}

type collector struct {
	mu      sync.Mutex
	force   bool
	target  string
	source  string
	actor   string
	details map[string]any
}

type collectorKey struct{}

func WithCollector(ctx context.Context) context.Context {
	return context.WithValue(ctx, collectorKey{}, &collector{details: map[string]any{}})
}

func Force(ctx context.Context) {
	if c, ok := ctx.Value(collectorKey{}).(*collector); ok {
		c.mu.Lock()
		c.force = true
		c.mu.Unlock()
	}
}

func Forced(ctx context.Context) bool {
	c, ok := ctx.Value(collectorKey{}).(*collector)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.force
}

func SetTarget(ctx context.Context, target string) {
	if c, ok := ctx.Value(collectorKey{}).(*collector); ok {
		c.mu.Lock()
		c.target = target
		c.mu.Unlock()
	}
}

func SetActor(ctx context.Context, source, actor string) {
	if c, ok := ctx.Value(collectorKey{}).(*collector); ok {
		c.mu.Lock()
		c.source, c.actor = source, actor
		c.mu.Unlock()
	}
}

func Detail(ctx context.Context, key string, value any) {
	if c, ok := ctx.Value(collectorKey{}).(*collector); ok {
		c.mu.Lock()
		c.details[key] = value
		c.mu.Unlock()
	}
}

type Collection struct {
	Target  string
	Source  string
	Actor   string
	Details map[string]any
}

func Collected(ctx context.Context) Collection {
	c, ok := ctx.Value(collectorKey{}).(*collector)
	if !ok {
		return Collection{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return Collection{Target: c.target, Source: c.source, Actor: c.actor, Details: c.details}
}

type extraKey struct{}

func WithExtra(ctx context.Context, details map[string]any) context.Context {
	return context.WithValue(ctx, extraKey{}, details)
}

func Extra(ctx context.Context) map[string]any {
	m, _ := ctx.Value(extraKey{}).(map[string]any)
	return m
}
