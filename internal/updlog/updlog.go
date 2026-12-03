package updlog

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	KindPanel     = "panel"
	KindEdge      = "edge"
	KindPostgres  = "postgres"
	KindPooler    = "pooler"
	KindDocker    = "docker"
	KindOS        = "os"
	KindComponent = "component"

	ResultOK       = "ok"
	ResultRollback = "rollback"
	ResultFail     = "fail"

	keep = 1000
)

type UpdateEntry struct {
	ID     string    `json:"id,omitempty" doc:"Entry id; with at, the cursor for the next page"`
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Object string    `json:"object"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	Actor  string    `json:"actor,omitempty"`
	Result string    `json:"result"`
	Error  string    `json:"error,omitempty"`
	JobID  string    `json:"job_id,omitempty"`
}

type Recorder interface {
	Record(ctx context.Context, e UpdateEntry)
}

type Log struct {
	st *store.Store
}

func New(st *store.Store) *Log { return &Log{st: st} }

func (l *Log) Insert(ctx context.Context, e UpdateEntry) error {
	if e.At.IsZero() {
		e.At = time.Now()
	}
	if e.Result == "" {
		e.Result = ResultOK
	}
	if len(e.Error) > 2000 {
		e.Error = e.Error[:2000]
	}
	if e.ID == "" {
		e.ID = uuid.Must(uuid.NewV7()).String()
	}
	_, err := l.st.Q.InsertUpdateHistory(ctx, db.InsertUpdateHistoryParams{
		ID: e.ID, NodeID: store.LocalNode, Kind: e.Kind, Object: e.Object,
		FromVersion: e.From, ToVersion: e.To, Actor: e.Actor, Result: e.Result, Error: e.Error, JobID: e.JobID,
		CreatedAt: e.At.UTC(),
	})
	if err != nil {
		return err
	}
	return l.st.Q.PruneUpdateHistory(ctx, db.PruneUpdateHistoryParams{NodeID: store.LocalNode, Keep: keep})
}

func (l *Log) Record(ctx context.Context, e UpdateEntry) {
	if err := l.Insert(context.WithoutCancel(ctx), e); err != nil {
		slog.Error("record update history", "kind", e.Kind, "object", e.Object, "err", err)
	}
}

func (l *Log) List(ctx context.Context, kinds []string, before time.Time, beforeID string, limit int) ([]UpdateEntry, error) {
	if before.IsZero() {
		before, beforeID = time.Now().Add(time.Hour), ""
	}
	if len(kinds) == 0 {
		kinds = []string{""}
	}
	out := []UpdateEntry{}
	for _, kind := range kinds {
		rows, err := l.st.Q.ListUpdateHistory(ctx, db.ListUpdateHistoryParams{NodeID: store.LocalNode, Before: before.UTC(), BeforeID: beforeID, Kind: kind, MaxRows: int64(limit)})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, UpdateEntry{ID: r.ID, At: r.CreatedAt, Kind: r.Kind, Object: r.Object, From: r.FromVersion, To: r.ToVersion, Actor: r.Actor, Result: r.Result, Error: r.Error, JobID: r.JobID})
		}
	}
	if len(kinds) > 1 {
		slices.SortStableFunc(out, func(a, b UpdateEntry) int {
			if c := b.At.Compare(a.At); c != 0 {
				return c
			}
			return strings.Compare(b.ID, a.ID)
		})
	}
	return out[:min(len(out), limit)], nil
}

func Record(ctx context.Context, r Recorder, e UpdateEntry) {
	if r != nil {
		r.Record(ctx, e)
	}
}
