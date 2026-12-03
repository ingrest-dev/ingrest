package postgres

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const adminQueryWait = 5 * time.Second

type keptAdmin struct {
	mu   sync.Mutex
	key  string
	conn *pgx.Conn
}

func (s *Service) adminQuery(ctx context.Context, r db.PgInstance, p db.PgPooler, pw string, fn func(ctx context.Context, conn *pgx.Conn) error) error {
	v, _ := s.admins.LoadOrStore(r.ID, &keptAdmin{})
	k := v.(*keptAdmin)
	k.mu.Lock()
	defer k.mu.Unlock()
	key := fmt.Sprintf("%d/%x", p.Port, sha256.Sum256([]byte(pw)))
	if k.conn != nil && (k.key != key || k.conn.IsClosed()) {
		k.drop()
	}
	run := func(fresh bool) (bool, error) {
		if k.conn == nil {
			dial := s.adminConn
			if s.dialAdmin != nil {
				dial = s.dialAdmin
			}
			conn, err := dial(ctx, r, p, pw)
			if err != nil {
				return true, err
			}
			k.conn, k.key, fresh = conn, key, true
		}
		qctx, cancel := context.WithTimeout(ctx, adminQueryWait)
		defer cancel()
		err := fn(qctx, k.conn)
		if err != nil {
			k.drop()
		}
		return fresh, err
	}
	defer func() {
		if cur, ok := s.admins.Load(r.ID); !ok || cur != k {
			k.drop()
		}
	}()
	fresh, err := run(false)
	if err == nil || fresh || ctx.Err() != nil {
		return err
	}
	_, err = run(true)
	return err
}

func (k *keptAdmin) drop() {
	if k.conn != nil {
		closeConn(k.conn)
	}
	k.conn, k.key = nil, ""
}

func (s *Service) dropAdmin(id string) {
	v, ok := s.admins.LoadAndDelete(id)
	if !ok {
		return
	}
	k := v.(*keptAdmin)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.drop()
}
