package edge

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const JobDeploy = "edge.deploy"

type settingsBody struct {
	Runtime string   `json:"runtime" enum:"docker," doc:"Empty picks Docker"`
	Modules []string `json:"modules" maxItems:"20"`
}

type containerItem struct {
	ID      string    `json:"id"`
	Status  string    `json:"status"`
	Health  string    `json:"health,omitempty"`
	Running bool      `json:"running"`
	Started time.Time `json:"started"`
}

type statusBody struct {
	Deployed         bool           `json:"deployed"`
	Runtime          string         `json:"runtime,omitempty"`
	Image            string         `json:"image,omitempty"`
	DesiredImage     string         `json:"desired_image"`
	UpdateAvailable  bool           `json:"update_available" doc:"A redeploy is needed: the runtime changed or the image was built locally by an older panel"`
	ImageUpdate      bool           `json:"image_update" doc:"A newer web server image is available; see GET /webserver/image"`
	DeployedAt       *time.Time     `json:"deployed_at,omitempty"`
	Container        *containerItem `json:"container,omitempty"`
	Healthy          bool           `json:"healthy"`
	Version          string         `json:"version,omitempty"`
	Config           string         `json:"config,omitempty" doc:"Configuration version the web server has loaded"`
	LoadTime         *time.Time     `json:"load_time,omitempty" doc:"When the current configuration version was activated"`
	Error            string         `json:"error,omitempty"`
	Settings         settingsBody   `json:"settings"`
	AvailableModules []string       `json:"available_modules"`
	Worker           WorkerInfo     `json:"worker" doc:"Host account the web server workers read site files as"`
	HostIPv6         bool           `json:"host_ipv6" doc:"The host has a global IPv6 address and a default route (what tuning ipv6 auto follows)"`
	IPv6             bool           `json:"ipv6" doc:"The web server listens on IPv6 and resolves AAAA records"`
}

type WorkerInfo struct {
	User string `json:"user,omitempty" doc:"Empty when the panel runs without root and the image account is used"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
}

type empty struct{}

type kernelIn struct {
	Body EdgeKernelSettings
}

type kernelOut struct {
	Body EdgeKernel
}

type denialsIn struct {
	Site  string `query:"site" maxLength:"64" doc:"Only denials under this site's folder"`
	Limit int    `query:"limit" minimum:"1" maximum:"1000" default:"200"`
}

type EdgeDenials struct {
	Items []EdgeDenial `json:"items"`
}

type denialsOut struct {
	Body EdgeDenials
}

type confOut struct {
	Body EdgeConf
}

type webConfIn struct {
	DryRun bool `query:"dry_run" doc:"Return the configuration diff without applying it"`
	Force  bool `query:"force" doc:"Overwrite hand edits that conflict with the change"`
	Body   struct {
		Conf string `json:"conf" maxLength:"262144" doc:"Complete configuration file"`
		Base string `json:"base,omitempty" maxLength:"64" doc:"Hash from GET /webserver/conf; a newer file answers 409 stale"`
	}
}

type statusOut struct {
	Body statusBody
}

type settingsIn struct {
	Body settingsBody
}

type settingsOut struct {
	Body settingsBody
}

func toBody(s Settings) settingsBody {
	return settingsBody{Runtime: string(s.Runtime), Modules: s.Modules}
}

type resolverOut struct {
	Body Resolver
}

type resolverIn struct {
	DryRun bool `query:"dry_run" doc:"Return the configuration diff without applying it"`
	Body   struct {
		Servers []string `json:"servers" maxItems:"4" doc:"Resolver IPs with optional port; empty uses the host resolv.conf. MagicDNS is 100.100.100.100"`
	}
}

type resolverChangeBody struct {
	Resolver Resolver `json:"resolver"`
	DryRun   bool     `json:"dry_run"`
	Diff     string   `json:"diff,omitempty"`
}

type resolverChangeOut struct {
	Body resolverChangeBody
}

func apiErr(err error) error {
	var te *TestError
	var ce *ConflictError
	switch {
	case errors.Is(err, ErrStale):
		return api.Conflict("stale", err.Error())
	case errors.As(err, &ce):
		e := api.NewError(http.StatusConflict, "conf_conflict", err.Error())
		for _, f := range ce.Fields {
			e.Errors = append(e.Errors, &huma.ErrorDetail{Location: f, Message: "edited by hand in the configuration file"})
		}
		return e
	case errors.As(err, &te):
		return api.NewError(http.StatusUnprocessableEntity, "config_test_failed", "The web server rejected the configuration: "+te.Output)
	case errors.Is(err, ErrActivation):
		return api.Conflict("activation_failed", err.Error())
	case errors.Is(err, ErrKernelRules):
		return api.Conflict("kernel_rules_failed", err.Error())
	case errors.Is(err, ErrInvalid):
		return api.BadRequest("invalid", err.Error())
	case errors.Is(err, ErrNotDeployed):
		return api.Conflict("not_deployed", err.Error())
	case errors.Is(err, engine.ErrNoRuntime):
		return api.Conflict("no_runtime", "no Docker runtime available")
	}
	return err
}

const overviewWait = 3 * time.Second

func (m *Manager) Overview(ctx context.Context) (statusBody, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return statusBody{}, err
	}
	is, err := m.imageState(ctx)
	if err != nil {
		return statusBody{}, err
	}
	target := is.target()
	out := statusBody{
		DesiredImage:     target.Image,
		Settings:         toBody(s),
		AvailableModules: slices.Sorted(maps.Keys(Modules)),
		Worker:           m.Worker(),
		HostIPv6:         m.HostIPv6(),
		IPv6:             m.IPv6(s),
	}
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return out, err
	}
	out.Deployed, out.Runtime, out.Image = true, string(st.Runtime), st.Image
	out.UpdateAvailable = st.Built() || (s.Runtime != "" && s.Runtime != st.Runtime)
	out.ImageUpdate = !st.Built() && st.Image != target.Image
	out.DeployedAt = &st.DeployedAt
	dctx, cancel := context.WithTimeout(ctx, overviewWait)
	defer cancel()
	if rt, err := m.runtimes.Runtime(dctx, st.Runtime); err != nil {
		out.Error = err.Error()
	} else if c, err := rt.Container(dctx, ContainerName); err != nil {
		out.Error = err.Error()
	} else if c != nil {
		out.Container = &containerItem{ID: c.ID[:min(12, len(c.ID))], Status: c.Status, Health: c.Health, Running: c.Running, Started: c.Started}
	}
	if cfg, err := m.LoadedVersion(ctx); err != nil {
		if out.Error == "" {
			out.Error = err.Error()
		}
	} else {
		out.Healthy, out.Version, out.Config = true, versionOf(append(slices.Clone(is.Images), is.Kept...), st.Image), cfg
		if fi, err := os.Lstat(filepath.Join(m.paths.Conf, currentLink)); err == nil {
			t := fi.ModTime().UTC()
			out.LoadTime = &t
		}
	}
	return out, nil
}

func Register(r *api.Registry, m *Manager, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobDeploy, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return m.Deploy(ctx, run, run.Actor())
	}})
	runner.Register(jobs.Kind{Name: JobRepair, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return m.Repair(ctx, run, run.Actor())
	}})

	tag := "Web server"
	registerDirectives(r, tag, m.paths.Upstreams)
	registerImage(r, m, runner, tag)
	api.Register(r, api.Op{
		ID: "getWebServer", Method: http.MethodGet, Path: "/webserver", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Web server status, image and settings",
	}, func(ctx context.Context, _ *empty) (*statusOut, error) {
		body, err := m.Overview(ctx)
		if err != nil {
			return nil, err
		}
		return &statusOut{Body: body}, nil
	})

	api.Register(r, api.Op{
		ID: "getWebServerKernel", Method: http.MethodGet, Path: "/webserver/kernel", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary:     "Kernel (AppArmor) rules of the web server",
		Description: "Sites keep working without them: on hosts without AppArmor (LXC, no securityfs, no apparmor_parser) the state is unavailable.",
	}, func(ctx context.Context, _ *empty) (*kernelOut, error) {
		return &kernelOut{Body: m.KernelStatus(ctx)}, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerKernel", Method: http.MethodPut, Path: "/webserver/kernel", Tag: tag, Scope: "webserver:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Turn the kernel (AppArmor) rules of the web server on or off",
		Description: "Recreates the web server container when it runs.",
	}, func(ctx context.Context, in *kernelIn) (*kernelOut, error) {
		k, err := m.SetKernel(ctx, in.Body.Off, Meta{Actor: auth.ActorOf(ctx), Message: "web server kernel rules"})
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, ContainerName)
		audit.Detail(ctx, "off", in.Body.Off)
		return &kernelOut{Body: k}, nil
	})

	api.Register(r, api.Op{
		ID: "getWebServerKernelDenials", Method: http.MethodGet, Path: "/webserver/kernel/denials", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary:     "File access the kernel refused the web server in the last 24 hours",
		Description: "Repeats of one path and access are counted in one item; under bursts the kernel drops records, so counts are a lower bound. Kept in memory: a panel restart starts a new list.",
	}, func(ctx context.Context, in *denialsIn) (*denialsOut, error) {
		out := &denialsOut{}
		out.Body.Items = m.Denials(in.Site, in.Limit)
		if out.Body.Items == nil {
			out.Body.Items = []EdgeDenial{}
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerSettings", Method: http.MethodPut, Path: "/webserver/settings", Tag: tag, Scope: "webserver:write", Idempotent: true, Destructive: true,
		Summary:     "Update the web server runtime and modules",
		Description: "Module changes are applied right away when the web server is running; a runtime change applies on the next deploy.",
	}, func(ctx context.Context, in *settingsIn) (*settingsOut, error) {
		before, after, err := m.UpdateSettings(ctx, func(s *Settings) {
			s.Runtime, s.Modules = engine.Kind(in.Body.Runtime), in.Body.Modules
			if s.Modules == nil {
				s.Modules = []string{}
			}
		}, Meta{Actor: auth.ActorOf(ctx), Message: "web server modules"})
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, ContainerName)
		audit.Detail(ctx, "diff", audit.Diff(toBody(before), toBody(after)))
		return &settingsOut{Body: toBody(after)}, nil
	})

	api.Register(r, api.Op{
		ID: "getWebServerResolver", Method: http.MethodGet, Path: "/webserver/resolver", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "DNS resolver used by the web server for upstream names",
	}, func(ctx context.Context, _ *empty) (*resolverOut, error) {
		res, err := m.Resolver(ctx)
		if err != nil {
			return nil, err
		}
		return &resolverOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerResolver", Method: http.MethodPut, Path: "/webserver/resolver", Tag: tag, Scope: "webserver:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Override the web server DNS resolver",
		Description: "Applies the configuration right away when the web server is running. An empty list returns to the host resolv.conf.",
	}, func(ctx context.Context, in *resolverIn) (*resolverChangeOut, error) {
		before, err := m.Resolver(ctx)
		if err != nil {
			return nil, err
		}
		diff, err := m.SetResolver(ctx, in.Body.Servers, Meta{Actor: auth.ActorOf(ctx), Message: "web server resolver"}, in.DryRun)
		if err != nil {
			return nil, apiErr(err)
		}
		after := before
		if !in.DryRun {
			if after, err = m.Resolver(ctx); err != nil {
				return nil, err
			}
			audit.SetTarget(ctx, ContainerName)
			audit.Detail(ctx, "diff", audit.Diff(before, after))
		}
		return &resolverChangeOut{Body: resolverChangeBody{Resolver: after, DryRun: in.DryRun, Diff: diff}}, nil
	})

	api.Register(r, api.Op{
		ID: "getWebServerConf", Method: http.MethodGet, Path: "/webserver/conf", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Main web server configuration file",
	}, func(ctx context.Context, _ *empty) (*confOut, error) {
		c, err := m.Conf(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &confOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerConf", Method: http.MethodPut, Path: "/webserver/conf", Tag: tag, Scope: "webserver:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Replace the main web server configuration file",
		Description: "Settings the forms can show are read back from the file. Later changes from the forms are applied to it as point edits and everything else stays as written.",
	}, func(ctx context.Context, in *webConfIn) (*edgeChangeOut, error) {
		diff, err := m.SetConf(ctx, in.Body.Conf, in.Body.Base, Meta{Actor: auth.ActorOf(ctx), Message: "edit main configuration"}, in.DryRun, in.Force)
		if err != nil {
			return nil, apiErr(err)
		}
		if !in.DryRun {
			audit.SetTarget(ctx, ContainerName)
		}
		return &edgeChangeOut{Body: edgeChangeBody{DryRun: in.DryRun, Diff: diff}}, nil
	})

	api.Register(r, api.Op{
		ID: "deployWebServer", Method: http.MethodPost, Path: "/webserver/deploy", Tag: tag, Scope: "webserver:write", Status: http.StatusAccepted, External: true,
		Summary:     "Pull the image if needed and (re)create the web server container",
		Description: "Runs as a job. Keeps the running image; a first deploy or one replacing an image built by an older panel takes the target image. The current container is kept until the new one is healthy and restored on failure.",
	}, func(ctx context.Context, _ *empty) (*api.Accepted, error) {
		j, err := runner.Submit(ctx, JobSpec(JobDeploy, auth.ActorOf(ctx)))
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, ContainerName)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "reloadWebServer", Method: http.MethodPost, Path: "/webserver/reload", Tag: tag, Scope: "webserver:write", Idempotent: true,
		Summary: "Test the configuration and reload the web server",
	}, func(ctx context.Context, _ *empty) (*empty, error) {
		audit.SetTarget(ctx, ContainerName)
		return nil, apiErr(m.Reload(ctx, auth.ActorOf(ctx)))
	})

	api.Register(r, api.Op{
		ID: "removeWebServer", Method: http.MethodPost, Path: "/webserver/remove", Tag: tag, Scope: "webserver:write", Destructive: true, Sudo: true,
		Summary:     "Stop and remove the web server container",
		Description: "All sites go offline until the web server is deployed again. Configs, certificates and logs are kept.",
	}, func(ctx context.Context, _ *empty) (*empty, error) {
		audit.SetTarget(ctx, ContainerName)
		return nil, apiErr(m.Remove(ctx))
	})
}
