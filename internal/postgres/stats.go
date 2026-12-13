package postgres

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

const statWait = 2500 * time.Millisecond

type PgStat struct {
	InstanceID  string
	Instance    string
	Size        int64
	Connections int
	MaxConn     int
	Busy        bool
	Error       string
}

func (s *Service) Stats(ctx context.Context) ([]PgStat, error) {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	stopped, err := s.stoppedIDs(ctx)
	if err != nil {
		return nil, err
	}
	active := s.activeJobs(ctx)
	out := make([]PgStat, 0, len(rows))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range rows {
		if r.Kind != KindManaged || slices.Contains(stopped, r.ID) {
			continue
		}
		if s.busyIn(active, r.ID, r.Name) {
			out = append(out, PgStat{InstanceID: r.ID, Instance: r.Name, Busy: true})
			continue
		}
		wg.Go(func() {
			st := PgStat{InstanceID: r.ID, Instance: r.Name}
			sctx, cancel := context.WithTimeout(ctx, statWait)
			defer cancel()
			if f, err := s.fenced(sctx, r.ID); err != nil || f != nil {
				return
			}
			conn, err := s.connect(sctx, r, "")
			if err == nil {
				defer closeConn(conn)
				err = conn.QueryRow(sctx, `SELECT current_setting('max_connections')::int,
					(SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'),
					(SELECT coalesce(sum(pg_database_size(datname)), 0)::bigint FROM pg_database WHERE datallowconn AND has_database_privilege(datname, 'CONNECT'))`).
					Scan(&st.MaxConn, &st.Connections, &st.Size)
			}
			if err != nil {
				st.Error = err.Error()
			}
			mu.Lock()
			out = append(out, st)
			mu.Unlock()
		})
	}
	wg.Wait()
	return out, nil
}
