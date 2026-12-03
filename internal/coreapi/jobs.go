package coreapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2/sse"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/realtime"
)

const (
	heartbeat  = 25 * time.Second
	jobPoll    = 300 * time.Millisecond
	waitBytes  = 32 << 10
	waitResult = 8 << 10
)

type jobItem struct {
	ID         string          `json:"id"`
	NodeID     string          `json:"node_id"`
	Kind       string          `json:"kind"`
	Target     string          `json:"target"`
	Status     string          `json:"status" enum:"queued,running,succeeded,failed,canceled"`
	Error      string          `json:"error,omitempty"`
	Progress   int             `json:"progress"`
	Actor      string          `json:"actor"`
	Result     json.RawMessage `json:"result,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	StartedAt  *time.Time      `json:"started_at,omitempty"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
}

type jobsListIn struct {
	Before string `query:"before" format:"uuid"`
	Kind   string `query:"kind" maxLength:"64"`
	Target string `query:"target" maxLength:"256"`
	Status string `query:"status" enum:"queued,running,succeeded,failed,canceled"`
	Limit  int    `query:"limit" minimum:"1" maximum:"500" default:"50"`
}

type jobsOut struct {
	Body struct {
		Items []jobItem `json:"items"`
	}
}

type jobOut struct {
	Body jobItem
}

type jobLogsIn struct {
	ID    string `path:"id" format:"uuid"`
	After int64  `query:"after" minimum:"0"`
	Limit int    `query:"limit" minimum:"1" maximum:"5000" default:"1000"`
}

type jobLogsOut struct {
	Body struct {
		Items []jobs.LogLine `json:"items"`
	}
}

type jobWaitIn struct {
	ID      string `path:"id" format:"uuid" doc:"Job id, from a job_id in a response or from listJobs"`
	Timeout int    `query:"timeout_s" minimum:"1" maximum:"55" default:"30" doc:"Seconds to wait, at most 55; the call returns earlier when the job ends"`
	After   int64  `query:"after" minimum:"0" doc:"Return log lines after this sequence number, 0 for all"`
	Limit   int    `query:"limit" minimum:"1" maximum:"1000" default:"200" doc:"Most log lines to return"`
}

type jobWaitOut struct {
	Body struct {
		Job       jobItem        `json:"job"`
		Done      bool           `json:"done" doc:"The job has ended and every log line was delivered"`
		Lines     []jobs.LogLine `json:"lines"`
		NextAfter int64          `json:"next_after" doc:"Pass as after on the next call"`
		ResultCut bool           `json:"result_cut,omitempty" doc:"The job result is too large for this call: read it with getJob"`
	}
}

type jobEventsIn struct {
	ID          string `path:"id" format:"uuid"`
	LastEventID int64  `header:"Last-Event-ID" minimum:"0"`
}

type eventsIn struct {
	Topics []string `query:"topic" maxItems:"20"`
}

func JobItem(j *jobs.Job) jobItem {
	it := jobItem{
		ID: j.ID, NodeID: j.NodeID, Kind: j.Kind, Target: j.Target, Status: string(j.Status), Error: j.Error,
		Progress: j.Progress, Actor: j.Actor, CreatedAt: j.CreatedAt, StartedAt: j.StartedAt, FinishedAt: j.FinishedAt,
	}
	if len(j.Result) > 0 && string(j.Result) != "{}" {
		it.Result = j.Result
	}
	return it
}

func waitJob(ctx context.Context, r *jobs.Runner, id string, limit time.Duration) (*jobs.Job, error) {
	stop := time.After(limit)
	tick := time.NewTicker(jobPoll)
	defer tick.Stop()
	for {
		j, err := r.Get(ctx, id)
		if err != nil || j.FinishedAt != nil {
			return j, err
		}
		select {
		case <-ctx.Done():
			return j, nil
		case <-stop:
			return j, nil
		case <-tick.C:
		}
	}
}

func jobError(err error) error {
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		return api.NotFound()
	case errors.Is(err, jobs.ErrFinished):
		return api.Conflict("job_finished", err.Error())
	case errors.Is(err, context.Canceled):
		return api.NewError(http.StatusRequestTimeout, "canceled", "the request was canceled")
	}
	return err
}

func waitLines(ctx context.Context, r *jobs.Runner, id string, after int64, limit int) ([]jobs.LogLine, bool, error) {
	lines, err := r.Logs(ctx, id, after, limit+1)
	if err != nil {
		return nil, false, err
	}
	more := len(lines) > limit
	used := 0
	for i, l := range lines {
		used += len(l.Line) + 64
		if i >= limit || (i > 0 && used > waitBytes) {
			return lines[:i], true, nil
		}
	}
	return lines, more, nil
}

func registerJobs(r *api.Registry, d Deps) {
	tag := "Jobs"
	api.Register(r, api.Op{
		ID: "listJobs", Method: http.MethodGet, Path: "/jobs", Tag: tag, Scope: "jobs:read", ReadOnly: true,
		Summary: "List background jobs, newest first",
	}, func(ctx context.Context, in *jobsListIn) (*jobsOut, error) {
		list, err := d.Jobs.List(ctx, jobs.ListFilter{Before: in.Before, Kind: in.Kind, Target: in.Target, Status: in.Status, Limit: in.Limit})
		if err != nil {
			return nil, err
		}
		out := &jobsOut{}
		out.Body.Items = make([]jobItem, 0, len(list))
		for _, j := range list {
			out.Body.Items = append(out.Body.Items, JobItem(j))
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getJob", Method: http.MethodGet, Path: "/jobs/{id}", Tag: tag, Scope: "jobs:read", ReadOnly: true,
		Summary: "Get a job",
	}, func(ctx context.Context, in *idIn) (*jobOut, error) {
		j, err := d.Jobs.Get(ctx, in.ID)
		if err != nil {
			return nil, jobError(err)
		}
		return &jobOut{Body: JobItem(j)}, nil
	})

	api.Register(r, api.Op{
		ID: "getJobLogs", Method: http.MethodGet, Path: "/jobs/{id}/logs", Tag: tag, Scope: "jobs:read", ReadOnly: true,
		Summary: "Get job log lines after a sequence number",
	}, func(ctx context.Context, in *jobLogsIn) (*jobLogsOut, error) {
		if _, err := d.Jobs.Get(ctx, in.ID); err != nil {
			return nil, jobError(err)
		}
		lines, err := d.Jobs.Logs(ctx, in.ID, in.After, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &jobLogsOut{}
		out.Body.Items = lines
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "waitJob", Method: http.MethodGet, Path: "/jobs/{id}/wait", Tag: tag, Scope: "jobs:read", ReadOnly: true,
		Summary:     "Wait for a job and read its new log lines",
		Description: "Blocks until the job ends or timeout_s passes, then returns its state and the log lines after `after`, up to limit lines or about 32 KiB. Repeat with next_after until done is true: done stays false while lines are left to read.",
	}, func(ctx context.Context, in *jobWaitIn) (*jobWaitOut, error) {
		j, err := waitJob(ctx, d.Jobs, in.ID, time.Duration(in.Timeout)*time.Second)
		if err != nil {
			return nil, jobError(err)
		}
		lines, more, err := waitLines(ctx, d.Jobs, in.ID, in.After, in.Limit)
		if err != nil {
			return nil, jobError(err)
		}
		out := &jobWaitOut{}
		out.Body.Job, out.Body.Done, out.Body.Lines, out.Body.NextAfter = JobItem(j), j.FinishedAt != nil && !more, lines, in.After
		if len(j.Result) > waitResult {
			out.Body.Job.Result, out.Body.ResultCut = nil, true
		}
		if n := len(lines); n > 0 {
			out.Body.NextAfter = lines[n-1].Seq
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "cancelJob", Method: http.MethodPost, Path: "/jobs/{id}/cancel", Tag: tag, Scope: "jobs:write", Idempotent: true,
		SudoIf:  "the job installs, upgrades or rolls back software",
		Summary: "Cancel a queued or running job",
	}, func(ctx context.Context, in *idIn) (*empty, error) {
		protected, err := d.Jobs.Protected(ctx, in.ID)
		if err != nil {
			return nil, jobError(err)
		}
		if protected && !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "confirm with a second factor to cancel this job: stopping it halfway can leave packages, the panel binary or a database half upgraded")
		}
		return nil, jobError(d.Jobs.Cancel(ctx, in.ID))
	})

	api.RegisterSSE(r, api.Op{
		ID: "streamJobEvents", Method: http.MethodGet, Path: "/jobs/{id}/events", Tag: tag, Scope: "jobs:read",
		Summary: "Stream job log lines and status changes",
	}, map[string]any{"log": jobs.LogLine{}, "status": jobItem{}}, func(ctx context.Context, in *jobEventsIn, send sse.Sender) {
		_ = followJob(ctx, d, in.ID, in.LastEventID,
			func(l jobs.LogLine) error { return send(sse.Message{IDString: strconv.FormatInt(l.Seq, 10), Data: l}) },
			func(j jobItem) error { return send.Data(j) },
			func() error { return send.Comment("ping") })
	})

	api.RegisterSSE(r, api.Op{
		ID: "streamEvents", Method: http.MethodGet, Path: "/events", Tag: "Events", Scope: "events:read",
		Summary: "Stream panel events", Description: "Each event is sent only when the token has the read scope of its area: jobs, containers, metrics, shield, deploy, or the scope of a change notice. Change notices of session-only operations go only to signed-in sessions.",
	}, map[string]any{"event": events.Event{}}, func(ctx context.Context, in *eventsIn, send sse.Sender) {
		p := auth.PrincipalFrom(ctx)
		sub := d.Broker.Subscribe(ctx, in.Topics...)
		tick := time.NewTicker(heartbeat)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if send.Comment("ping") != nil {
					return
				}
			case e, ok := <-sub:
				if !ok {
					return
				}
				if !eventAllowed(p, e) {
					continue
				}
				if send.Data(e) != nil {
					return
				}
			}
		}
	})
}

var topicScopes = map[string]string{
	jobs.TopicJobs: "jobs:read",
	"containers":   "containers:read",
	"metrics":      "metrics:read",
	"shield":       "shield:read",
	"apps":         "deploy:read",
}

func eventAllowed(p *auth.Principal, e events.Event) bool {
	if p == nil {
		return false
	}
	if c, ok := e.Data.(api.Change); ok && e.Topic == realtime.TopicChanges {
		return realtime.ChangeAllowed(p, c)
	}
	scope := topicScopes[e.Topic]
	if strings.HasPrefix(e.Topic, "job:") {
		scope = "jobs:read"
	}
	return scope != "" && p.Allows(scope)
}

func followJob(ctx context.Context, d Deps, id string, last int64, onLog func(jobs.LogLine) error, onStatus func(jobItem) error, ping func() error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sub := d.Broker.Subscribe(ctx, jobs.Topic(id))
	j, err := d.Jobs.Get(ctx, id)
	if err != nil {
		return err
	}
	for {
		lines, err := d.Jobs.Logs(ctx, id, last, 1000)
		if err != nil {
			return err
		}
		for _, l := range lines {
			if err := onLog(l); err != nil {
				return err
			}
			last = l.Seq
		}
		if len(lines) < 1000 {
			break
		}
	}
	if err := onStatus(JobItem(j)); err != nil || j.Done() {
		return err
	}
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if ping != nil {
				if err := ping(); err != nil {
					return err
				}
			}
		case e, ok := <-sub:
			if !ok {
				return nil
			}
			switch v := e.Data.(type) {
			case jobs.LogLine:
				if v.Seq <= last {
					continue
				}
				last = v.Seq
				if err := onLog(v); err != nil {
					return err
				}
			case *jobs.Job:
				if err := onStatus(JobItem(v)); err != nil || v.Done() {
					return err
				}
			}
		}
	}
}
