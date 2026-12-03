package postgres

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store"
)

func pausedKey(id string) string { return "postgres.pooler.paused." + id }

func (s *Service) pausedOf(ctx context.Context, id string) ([]string, error) {
	var list []string
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, pausedKey(id), &list); err != nil && !errors.Is(err, store.ErrDamaged) {
		return nil, err
	}
	return list, nil
}

func (s *Service) notePause(ctx context.Context, id, resume string, on bool) {
	s.pauseMu.Lock()
	defer s.pauseMu.Unlock()
	bg := context.WithoutCancel(ctx)
	list, err := s.pausedOf(bg, id)
	if err != nil {
		store.LogErr("read paused pooler", err)
		return
	}
	if on == slices.Contains(list, resume) {
		return
	}
	if on {
		list = append(list, resume)
	} else {
		list = slices.DeleteFunc(list, func(c string) bool { return c == resume })
	}
	if len(list) == 0 {
		store.LogErr("forget paused pooler", s.deps.Store.Q.DeleteSetting(bg, pausedKey(id)))
		return
	}
	store.LogErr("record paused pooler", store.SaveJSON(bg, s.deps.Store.Q, pausedKey(id), list))
}

func (s *Service) resumeLeftovers(ctx context.Context) {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return
	}
	for _, r := range rows {
		list, err := s.pausedOf(ctx, r.ID)
		if err != nil {
			store.LogErr("read paused pooler", err)
			continue
		}
		if len(list) == 0 {
			continue
		}
		release, err := s.exclusive(r.ID)
		if err != nil {
			continue
		}
		for _, c := range list {
			if s.pauseLive(r.ID, c) {
				continue
			}
			_, err := s.poolerCmd(ctx, r, poolerQuietWait, c)
			var ce *ConnError
			var pe *pgconn.PgError
			if err == nil || !errors.As(err, &ce) && errors.As(err, &pe) {
				s.notePause(ctx, r.ID, c, false)
			}
		}
		release()
	}
}

func (s *Service) livePause(id, resume string) func() {
	key := id + "\x00" + resume
	s.pauseMu.Lock()
	if s.livePauses == nil {
		s.livePauses = map[string]int{}
	}
	s.livePauses[key]++
	s.pauseMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.pauseMu.Lock()
			defer s.pauseMu.Unlock()
			if s.livePauses[key]--; s.livePauses[key] <= 0 {
				delete(s.livePauses, key)
			}
		})
	}
}

func (s *Service) pauseLive(id, resume string) bool {
	s.pauseMu.Lock()
	defer s.pauseMu.Unlock()
	return s.livePauses[id+"\x00"+resume] > 0
}
