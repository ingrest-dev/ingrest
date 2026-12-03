package edge

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

const (
	JobImageUpdate   = "edge.image.update"
	JobImageRollback = "edge.image.rollback"
	ImageTaskKey     = "edge.image"
)

func JobSpec(kind, actor string) jobs.Spec {
	return jobs.Spec{Kind: kind, Target: ContainerName, LockKey: "edge", Actor: actor}
}

func UpdateSpec(actor, image string) jobs.Spec {
	return updateSpec(actor, imageUpdateParams{Image: image})
}

func updateSpec(actor string, p imageUpdateParams) jobs.Spec {
	spec := JobSpec(JobImageUpdate, actor)
	spec.Params = p
	return spec
}

type imageOut struct {
	Body *ImageStatus
}

type imagePinIn struct {
	Body struct {
		Image string `json:"image" maxLength:"300" doc:"Image of ghcr.io/ingrest-dev/edge by tag or digest, such as a test-<version>-<commit> tag of a pull request; empty removes the pin"`
	}
}

func imageErr(err error) error {
	if errors.Is(err, ErrNoPrevious) {
		return api.Conflict("no_previous", err.Error())
	}
	return apiErr(err)
}

func (m *Manager) submitImage(ctx context.Context, runner *jobs.Runner, kind, actor string) (*api.Accepted, error) {
	st, err := m.State(ctx)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, apiErr(ErrNotDeployed)
	}
	if kind == JobImageRollback && st.PrevImage == "" {
		return nil, imageErr(ErrNoPrevious)
	}
	spec := JobSpec(kind, actor)
	if kind == JobImageUpdate {
		is, err := m.ImageStatus(ctx)
		if err != nil {
			return nil, err
		}
		spec = UpdateSpec(actor, is.Target)
	}
	j, err := runner.Submit(ctx, spec)
	if err != nil {
		return nil, err
	}
	audit.SetTarget(ctx, ContainerName)
	audit.Detail(ctx, "job", j.ID)
	return api.NewAccepted(j.ID, string(j.Status)), nil
}

type imageUpdateParams struct {
	Floor bool   `json:"floor,omitempty"`
	Raise bool   `json:"raise,omitempty"`
	Image string `json:"image,omitempty"`
}

func (m *Manager) runImageUpdate(ctx context.Context, run *jobs.Run) (any, error) {
	before, berr := m.State(ctx)
	store.LogErr("web server state before the image update", berr)
	var p imageUpdateParams
	if err := run.Params(&p); err != nil {
		return nil, err
	}
	st, attempted, err := m.updateImage(ctx, run, run.Actor(), p.Floor, p.Image)
	m.recordImage(ctx, run, before, st, attempted, err, updlog.ResultOK)
	var fault imageFault
	if p.Raise && (err == nil || (errors.As(err, &fault) && attempted == Floor.Ref)) {
		if ferr := m.editImage(context.WithoutCancel(ctx), func(s *imageState) bool { s.Floor = Floor.Ref; return true }); ferr != nil {
			err = errors.Join(err, ferr)
		}
	}
	return st, err
}

func (m *Manager) runImageRollback(ctx context.Context, run *jobs.Run) (any, error) {
	before, berr := m.State(ctx)
	store.LogErr("web server state before the rollback", berr)
	st, err := m.RollbackImage(ctx, run, run.Actor())
	attempted := ""
	if before != nil {
		attempted = before.PrevImage
	}
	m.recordImage(ctx, run, before, st, attempted, err, updlog.ResultRollback)
	return st, err
}

func registerImage(r *api.Registry, m *Manager, runner *jobs.Runner, tag string) {
	runner.Register(jobs.Kind{Name: JobImageUpdate, Protected: true, Handler: m.runImageUpdate})
	runner.Register(jobs.Kind{Name: JobImageRollback, Protected: true, Handler: m.runImageRollback})

	api.Register(r, api.Op{
		ID: "getWebServerImage", Method: http.MethodGet, Path: "/webserver/image", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary:     "Web server image: running, target and the signed manifest",
		Description: "The target is the pin if set, else the newest manifest image whose min_panel this panel meets and that never failed here, else the image this panel release was tested with.",
	}, func(ctx context.Context, _ *empty) (*imageOut, error) {
		st, err := m.ImageStatus(ctx)
		if err != nil {
			return nil, err
		}
		return &imageOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "checkWebServerImage", Method: http.MethodPost, Path: "/webserver/image/check", Tag: tag, Scope: "webserver:write", External: true, NoAudit: true,
		Summary: "Fetch and verify the image manifest now",
	}, func(ctx context.Context, _ *empty) (*imageOut, error) {
		st, err := m.CheckImage(ctx)
		if err != nil {
			return nil, api.Conflict("not_configured", err.Error())
		}
		return &imageOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerImage", Method: http.MethodPost, Path: "/webserver/image/update", Tag: tag, Scope: "webserver:write", Status: http.StatusAccepted, Sudo: true, External: true,
		Summary:     "Move the web server to the target image",
		Description: "Runs as a job: pulls the image by digest, tests the current configuration in it, then swaps the container. On failure the old container stays and the image is skipped from then on.",
	}, func(ctx context.Context, _ *empty) (*api.Accepted, error) {
		return m.submitImage(ctx, runner, JobImageUpdate, auth.ActorOf(ctx))
	})

	api.Register(r, api.Op{
		ID: "rollbackWebServerImage", Method: http.MethodPost, Path: "/webserver/image/rollback", Tag: tag, Scope: "webserver:write", Status: http.StatusAccepted, Sudo: true,
		Summary:     "Return the web server to the previous image",
		Description: "Runs as a job. The current image is skipped from then on; a pin to it is removed.",
	}, func(ctx context.Context, _ *empty) (*api.Accepted, error) {
		return m.submitImage(ctx, runner, JobImageRollback, auth.ActorOf(ctx))
	})

	api.Register(r, api.Op{
		ID: "pinWebServerImage", Method: http.MethodPut, Path: "/webserver/image/pin", Tag: tag, Scope: "webserver:write", Sudo: true, Idempotent: true,
		Summary:     "Pin the web server to an image or remove the pin",
		Description: "For testing an image before it reaches the manifest. The pin becomes the target; install it with updateWebServerImage.",
	}, func(ctx context.Context, in *imagePinIn) (*imageOut, error) {
		audit.SetTarget(ctx, ContainerName)
		audit.Detail(ctx, "image", in.Body.Image)
		st, err := m.SetImagePin(ctx, in.Body.Image)
		if err != nil {
			return nil, imageErr(err)
		}
		return &imageOut{Body: st}, nil
	})
}

func (m *Manager) ImageTask(runner *jobs.Runner) systasks.Task {
	return systasks.Task{Key: ImageTaskKey, Every: time.Hour, First: 3 * time.Minute, Pausable: true, Installs: true, Run: func(ctx context.Context, manual bool) error {
		if manual {
			_, err := m.CheckImage(ctx)
			return err
		}
		m.autoImage(ctx, runner)
		return nil
	}}
}

func (m *Manager) autoImage(ctx context.Context, runner *jobs.Runner) {
	if m.RaiseToFloor(ctx, runner) {
		return
	}
	if _, err := m.channelKey(); err != nil || m.channel.Policy == nil {
		return
	}
	s, err := m.imageState(ctx)
	if err != nil {
		return
	}
	if relchan.Due(s.CheckedAt, time.Now()) {
		if _, err := m.CheckImage(ctx); err != nil {
			slog.Warn("check web server image", "err", err)
			return
		}
	}
	k, err := m.channel.Policy(ctx)
	if err != nil || k.When != updpolicy.WhenNow {
		return
	}
	image, err := m.ImageInstallable(ctx, k)
	if err != nil || image == "" {
		return
	}
	if _, err := runner.Submit(ctx, UpdateSpec("system", image)); err != nil {
		slog.Error("start web server image update", "err", err)
	}
}

func (m *Manager) RaiseToFloor(ctx context.Context, runner *jobs.Runner) bool {
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return false
	}
	s, err := m.imageState(ctx)
	if err != nil || !s.belowFloor(st.Image) {
		return false
	}
	if runner.Held("edge") {
		return true
	}
	if queued, err := runner.List(ctx, jobs.ListFilter{Kind: JobImageUpdate, Status: string(jobs.StatusQueued), Limit: 1}); err != nil || len(queued) > 0 {
		return err == nil
	}
	p := imageUpdateParams{Raise: true, Image: m.newestImage(ctx)}
	if p.Image == "" {
		p.Floor, p.Image = true, Floor.Ref
	}
	if _, err := runner.Submit(ctx, updateSpec("system", p)); err != nil {
		slog.Error("start web server image update", "err", err)
		return false
	}
	return true
}

func (m *Manager) newestImage(ctx context.Context) string {
	if m.channel.Policy == nil {
		return ""
	}
	k, err := m.channel.Policy(ctx)
	if err != nil || k.When != updpolicy.WhenNow {
		return ""
	}
	image, err := m.ImageInstallable(ctx, k)
	if err != nil {
		return ""
	}
	return image
}

func (m *Manager) ImageInstallable(ctx context.Context, k updpolicy.KindPolicy) (string, error) {
	st, err := m.ImageStatus(ctx)
	if err != nil {
		return "", err
	}
	if st.Available && st.Pin == "" && st.Error == "" && k.Takes(st.CurrentVersion, st.TargetVersion, st.Security) {
		return st.Target, nil
	}
	return "", nil
}
