package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func (s *Service) SetName(ctx context.Context, id string) (string, error) {
	r, err := s.setRow(ctx, id)
	if err != nil {
		return "", err
	}
	return r.Name, nil
}

func (s *Service) RunScheduled(ctx context.Context, setID string, out io.Writer) error {
	if s.RestoreHold(ctx) != nil {
		return ErrRestoreHeld
	}
	return s.RunAndWait(ctx, setID, "cron", out)
}

func (s *Service) RunAndWait(ctx context.Context, setID, actor string, out io.Writer) error {
	run, name, err := s.Start(ctx, setID, "backup", "schedule", actor, nil, false)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Backup of %s started, job %s\n", name, run.JobID)
	var seq int64
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		lines, err := s.deps.Runner.Logs(context.WithoutCancel(ctx), run.JobID, seq, 500)
		if err == nil {
			for _, l := range lines {
				seq = l.Seq
				_, _ = fmt.Fprintln(out, l.Line)
			}
		}
		j, err := s.deps.Runner.Get(context.WithoutCancel(ctx), run.JobID)
		if err != nil {
			return err
		}
		if j.Done() && len(lines) == 0 {
			switch j.Status {
			case jobs.StatusSucceeded:
				return nil
			case jobs.StatusCanceled:
				return errors.New("the backup job was canceled")
			}
			if j.Error != "" {
				return errors.New(j.Error)
			}
			return errors.New("the backup failed")
		}
		select {
		case <-ctx.Done():
			_ = s.deps.Runner.Cancel(context.WithoutCancel(ctx), run.JobID)
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (s *Service) LocalPaths(ctx context.Context) []string {
	list, err := s.Storages(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, st := range list {
		if st.Kind == KindLocal && st.Path != "" {
			out = append(out, st.Path)
		}
	}
	return out
}
