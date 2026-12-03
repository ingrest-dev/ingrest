package coreapi

import (
	"context"
	"errors"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/realtime"
)

func RegisterRealtime(h *realtime.Hub, d Deps) {
	h.Handle(jobs.TopicJobs, "jobs:read", func(ctx context.Context, _ *auth.Principal, _ string, _ int64, emit realtime.Emit) error {
		for e := range d.Broker.Subscribe(ctx, jobs.TopicJobs) {
			j, ok := e.Data.(*jobs.Job)
			if !ok {
				continue
			}
			if err := emit("status", JobItem(j)); err != nil {
				return err
			}
		}
		return nil
	})
	h.Handle("job:", "jobs:read", func(ctx context.Context, _ *auth.Principal, id string, from int64, emit realtime.Emit) error {
		err := followJob(ctx, d, id, from,
			func(l jobs.LogLine) error { return emit("log", l) },
			func(j jobItem) error { return emit("status", j) },
			nil)
		if errors.Is(err, jobs.ErrNotFound) {
			return realtime.ErrNotFound
		}
		return err
	})
}
