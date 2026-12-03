package cron

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

type Health struct {
	ID     string
	Name   string
	Status string
	Error  string
	At     time.Time
}

func (s *Service) Failing(ctx context.Context) ([]Health, error) {
	rows, err := s.deps.Store.Q.ListCronJobs(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := []Health{}
	for _, r := range rows {
		sp, err := spec(r)
		if err != nil || r.Enabled != 1 || !sp.Notify {
			continue
		}
		last, err := s.deps.Store.Q.LastSettledCronRun(ctx, r.ID)
		if err != nil || last.Status == "succeeded" {
			continue
		}
		out = append(out, Health{ID: r.ID, Name: r.Name, Status: last.Status, Error: last.Error, At: last.StartedAt})
	}
	return out, nil
}
