package containers

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/terminal"
)

type ctrEmpty struct{}

type ctrRuntimeIn struct {
	Runtime string `query:"runtime" pattern:"^docker(@[a-z_][a-z0-9_-]{0,31})?$" doc:"Runtime of the container. Without it the id or name must match in exactly one runtime"`
}

func (in ctrRuntimeIn) scoped(ctx context.Context) context.Context {
	return withRuntime(ctx, in.Runtime)
}

type ctrIDIn struct {
	ctrRuntimeIn
	ID string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$" doc:"Container id or name"`
}

type ctrListOut struct {
	Body struct {
		Items    []ContainerSummary `json:"items"`
		Warnings []string           `json:"warnings" doc:"Runtimes or containers that could not be read"`
	}
}

type ctrDetailOut struct {
	Body ContainerDetail
}

type ctrSummaryOut struct {
	Body ContainerSummary
}

type ctrInspectOut struct {
	Body map[string]any
}

type ctrEnvOut struct {
	Body struct {
		Env map[string]string `json:"env"`
	}
}

type ctrActionIn struct {
	ctrRuntimeIn
	ID     string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"`
	Action string `path:"action" enum:"start,stop,restart,pause,unpause,kill"`
}

type ctrRemoveIn struct {
	ctrRuntimeIn
	ID      string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"`
	Volumes bool   `query:"volumes" doc:"Also remove anonymous volumes"`
}

type ctrLogsIn struct {
	ctrRuntimeIn
	ID     string    `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"`
	Since  time.Time `query:"since"`
	Until  time.Time `query:"until"`
	Stream string    `query:"stream" enum:"stdout,stderr"`
}

type ctrShellsOut struct {
	Body ExecShells
}

type ctrExecIn struct {
	ctrRuntimeIn
	ID   string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$" doc:"Container id or name"`
	Body struct {
		Shell string `json:"shell,omitempty" maxLength:"128" doc:"Absolute shell path; empty picks the first available"`
		User  string `json:"user,omitempty" maxLength:"129" doc:"User or user:group; empty uses the image default"`
	}
}

type ctrCommandIn struct {
	ctrRuntimeIn
	ID   string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$" doc:"Container id or name, from listContainers"`
	Body struct {
		Command []string `json:"command" minItems:"1" maxItems:"256" doc:"Program and arguments. No shell is involved: use [\"sh\", \"-c\", \"...\"] for pipes"`
		User    string   `json:"user,omitempty" maxLength:"129" doc:"User or user:group; empty uses the image default"`
		Timeout int      `json:"timeout_s,omitempty" minimum:"1" maximum:"60" default:"30" doc:"Seconds before the command is killed"`
	}
}

type ctrCommandOut struct {
	Body struct {
		ExitCode  int    `json:"exit_code" doc:"-1 when the command was killed on timeout"`
		Output    string `json:"output" doc:"Stdout and stderr together, the last 64 KiB"`
		Truncated bool   `json:"truncated,omitempty" doc:"Earlier output was dropped"`
		TimedOut  bool   `json:"timed_out,omitempty"`
	}
}

type ctrExecOut struct {
	Body struct {
		Ticket    string    `json:"ticket"`
		ExpiresAt time.Time `json:"expires_at"`
		Shell     string    `json:"shell"`
		User      string    `json:"user"`
		Path      string    `json:"path" doc:"WebSocket path"`
	}
}

type ctrLogsOut struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	Truncated          string `header:"X-Logs-Truncated" doc:"true when the output holds only the last 32 MB"`
	Body               []byte
}

func apiErr(err error) error {
	var fe *fielderr.Error
	var re *RuntimeError
	switch {
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNoExec):
		return api.Forbidden("privileged_container", "exec into a privileged system container is refused: it would be root on the host")
	case errors.Is(err, ErrSystem):
		return api.Forbidden("system_container", "system containers are managed by the panel; this action is refused")
	case errors.Is(err, ErrNameTaken):
		e := api.NewError(http.StatusConflict, "name_taken", err.Error())
		if errors.As(err, &fe) {
			e.Errors = []*huma.ErrorDetail{{Location: "body." + fe.Field, Message: fe.Msg}}
		}
		return e
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.As(err, &re):
		return api.Conflict("runtime_conflict", re.Error())
	}
	return err
}

const masked = "••••"

func canReadCommand(ctx context.Context) bool {
	p := auth.PrincipalFrom(ctx)
	return p != nil && p.Allows("containers:write")
}

func maskArgs(args []string, from int) []string {
	out := slices.Clone(args)
	for i := from; i < len(out); i++ {
		out[i] = masked
	}
	return out
}

func maskDetail(d *ContainerDetail) {
	first := 1
	if len(d.Entrypoint) > 0 {
		first = 0
	}
	d.Entrypoint = maskArgs(d.Entrypoint, 1)
	d.Command = maskArgs(d.Command, first)
	labels := make(map[string]string, len(d.Labels))
	for k, v := range d.Labels {
		if !plainLabel(k) {
			v = masked
		}
		labels[k] = v
	}
	d.Labels = labels
}

func plainLabel(k string) bool {
	return strings.HasPrefix(k, "com.docker.") || strings.HasPrefix(k, "org.opencontainers.")
}

func maskInspect(m map[string]any) {
	maskAny := func(v any, from int) {
		list, ok := v.([]any)
		if !ok {
			return
		}
		for i := from; i < len(list); i++ {
			list[i] = masked
		}
	}
	maskAny(m["Args"], 0)
	cfg, ok := m["Config"].(map[string]any)
	if !ok {
		return
	}
	entry, _ := cfg["Entrypoint"].([]any)
	first := 1
	if len(entry) > 0 {
		first = 0
	}
	maskAny(cfg["Entrypoint"], 1)
	maskAny(cfg["Cmd"], first)
	if hc, ok := cfg["Healthcheck"].(map[string]any); ok {
		maskAny(hc["Test"], 1)
	}
	if labels, ok := cfg["Labels"].(map[string]any); ok {
		for k := range labels {
			if !plainLabel(k) {
				labels[k] = masked
			}
		}
	}
}

const listWait = 12 * time.Second

func Register(r *api.Registry, svc *Service, runner *jobs.Runner, term *terminal.Manager) {
	registerObjects(r, svc, runner)
	registerCreate(r, svc, runner)
	registerUpdates(r, svc, runner)
	registerSettings(r, svc)
	tag := "Containers"
	api.Register(r, api.Op{
		ID: "listContainers", Method: http.MethodGet, Path: "/containers", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary: "Containers of every runtime with state, limits, ports and linked sites",
	}, func(ctx context.Context, _ *ctrEmpty) (*ctrListOut, error) {
		lctx, cancel := context.WithTimeout(ctx, listWait)
		defer cancel()
		items, warns, err := svc.list(lctx)
		if err != nil {
			return nil, err
		}
		out := &ctrListOut{}
		out.Body.Items, out.Body.Warnings = items, warns
		if warns == nil {
			out.Body.Warnings = []string{}
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getContainer", Method: http.MethodGet, Path: "/containers/{id}", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary: "Container details; environment values are not included, and command arguments and labels need containers:write",
	}, func(ctx context.Context, in *ctrIDIn) (*ctrDetailOut, error) {
		d, err := svc.Get(in.scoped(ctx), in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		if !canReadCommand(ctx) {
			maskDetail(d)
		}
		return &ctrDetailOut{Body: *d}, nil
	})

	api.Register(r, api.Op{
		ID: "inspectContainer", Method: http.MethodGet, Path: "/containers/{id}/inspect", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary: "Raw runtime inspect output with environment and log driver values redacted, and command arguments, healthcheck and labels unless the caller has containers:write",
	}, func(ctx context.Context, in *ctrIDIn) (*ctrInspectOut, error) {
		m, err := svc.Inspect(in.scoped(ctx), in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		if !canReadCommand(ctx) {
			maskInspect(m)
		}
		return &ctrInspectOut{Body: m}, nil
	})

	api.Register(r, api.Op{
		ID: "getContainerEnv", Method: http.MethodGet, Path: "/containers/{id}/env", Tag: tag, Scope: "containers:write", ReadOnly: true, Sudo: true,
		Summary: "Environment variables with values",
	}, func(ctx context.Context, in *ctrIDIn) (*ctrEnvOut, error) {
		env, err := svc.Env(in.scoped(ctx), in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.ID)
		out := &ctrEnvOut{}
		out.Body.Env = env
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getContainerShells", Method: http.MethodGet, Path: "/containers/{id}/shells", Tag: tag, Scope: "containers:write", ReadOnly: true, NoMCP: true,
		Summary: "Shells available for exec",
	}, func(ctx context.Context, in *ctrIDIn) (*ctrShellsOut, error) {
		sh, err := svc.Shells(in.scoped(ctx), in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &ctrShellsOut{Body: sh}, nil
	})

	if term != nil {
		api.Register(r, api.Op{
			ID: "execContainer", Method: http.MethodPost, Path: "/containers/{id}/exec", Tag: tag, Scope: "containers:write", Sudo: true, SessionOnly: true,
			Summary:     "Open an interactive shell in a container",
			Description: "Returns a one-time ticket valid for 30 seconds. Connect to " + terminal.Path + "?ticket=…&cols=…&rows=… with a WebSocket: binary frames carry terminal data, text frames carry JSON control messages (resize from the client; ready, exit and error from the server). Sessions are recorded in asciinema format.",
		}, func(ctx context.Context, in *ctrExecIn) (*ctrExecOut, error) {
			audit.SetTarget(ctx, in.ID)
			spec, err := svc.Exec(in.scoped(ctx), in.ID, in.Body.Shell, in.Body.User)
			if err != nil {
				return nil, apiErr(err)
			}
			audit.Detail(ctx, "name", spec.Target)
			audit.Detail(ctx, "shell", spec.Shell)
			id, exp := term.Issue(auth.PrincipalFrom(ctx), spec)
			out := &ctrExecOut{}
			out.Body.Ticket, out.Body.ExpiresAt, out.Body.Shell, out.Body.User, out.Body.Path = id, exp, spec.Shell, spec.User, terminal.Path
			return out, nil
		})
	}

	api.Register(r, api.Op{
		ID: "runContainerCommand", Method: http.MethodPost, Path: "/containers/{id}/commands", Tag: tag, Scope: "containers:write", Sudo: true, Destructive: true, ProxyTimeout: 90 * time.Second,
		Summary:     "Run a command in a container and return its output",
		Description: "Non-interactive: the command runs with a terminal attached and TERM=dumb, at most 60 seconds, and the call returns the exit code and the end of the output. Pagers are turned off. A terminal alters binary output. A background child that outlives the command keeps running. The container must be running. Privileged system containers (the build daemon) are refused. For read-only SQL on a PostgreSQL instance known to the panel, postgres_query is the safer choice.",
	}, func(ctx context.Context, in *ctrCommandIn) (*ctrCommandOut, error) {
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "command", audit.Command(in.Body.Command))
		res, err := svc.Command(in.scoped(ctx), in.ID, in.Body.User, in.Body.Command, commandLimit(in.Body.Timeout))
		if err != nil {
			return nil, apiErr(err)
		}
		out := &ctrCommandOut{}
		out.Body.ExitCode, out.Body.Output, out.Body.Truncated, out.Body.TimedOut = res.ExitCode, res.Output, res.Truncated, res.TimedOut
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getContainerLogs", Method: http.MethodGet, Path: "/containers/{id}/logs", Tag: tag, Scope: "containers:read", ReadOnly: true,
		Summary:     "Container logs as text",
		Description: "Lines are prefixed with the RFC 3339 timestamp and, without a stream filter, the stream name. Output keeps the last 32 MB; X-Logs-Truncated says when earlier lines were dropped.",
	}, func(ctx context.Context, in *ctrLogsIn) (*ctrLogsOut, error) {
		if in.Since.Unix() < 0 && !in.Since.IsZero() || in.Until.Unix() < 0 && !in.Until.IsZero() {
			return nil, huma.Error422UnprocessableEntity("since and until must not be before 1970")
		}
		data, cut, err := svc.Logs(in.scoped(ctx), in.ID, in.Since, in.Until, in.Stream)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &ctrLogsOut{ContentType: "text/plain; charset=utf-8", ContentDisposition: `attachment; filename="` + in.ID + `.log"`, Body: data}
		if cut {
			out.Truncated = "true"
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "containerAction", Method: http.MethodPost, Path: "/containers/{id}/{action}", Tag: tag, Scope: "containers:write", Destructive: true,
		Summary:     "Start, stop, restart, pause, unpause or kill a container",
		Description: "System containers only allow restart.",
	}, func(ctx context.Context, in *ctrActionIn) (*ctrSummaryOut, error) {
		audit.SetTarget(ctx, in.ID)
		audit.Detail(ctx, "action", in.Action)
		c, err := svc.Action(in.scoped(ctx), in.ID, in.Action)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", c.Name)
		return &ctrSummaryOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteContainer", Method: http.MethodDelete, Path: "/containers/{id}", Tag: tag, Scope: "containers:write", Destructive: true, Idempotent: true, SudoIf: "volumes is true",
		Summary:     "Stop and remove a container",
		Description: "Named volumes are kept; anonymous volumes are removed only with volumes=true. System containers cannot be removed.",
	}, func(ctx context.Context, in *ctrRemoveIn) (*ctrEmpty, error) {
		audit.SetTarget(ctx, in.ID)
		if in.Volumes {
			if !auth.Elevated(ctx) {
				return nil, api.Forbidden("sudo_required", "removing volumes needs sudo")
			}
		}
		name, err := svc.Remove(in.scoped(ctx), in.ID, in.Volumes)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", name)
		audit.Detail(ctx, "volumes", in.Volumes)
		return nil, nil
	})
}

func RegisterRealtime(h *realtime.Hub, svc *Service) {
	h.Forward(TopicEvents, "containers:read", svc.broker)
	h.Handle(TopicStats, "containers:read", func(ctx context.Context, _ *auth.Principal, _ string, _ int64, emit realtime.Emit) error {
		for items := range svc.SubscribeStats(ctx) {
			if err := emit("stats", items); err != nil {
				return err
			}
		}
		return nil
	})
	h.Handle(TopicLogs+":", "containers:read", func(ctx context.Context, _ *auth.Principal, id string, from int64, emit realtime.Emit) error {
		var since time.Time
		if from > 0 {
			since = time.Unix(from, 0)
		}
		err := svc.FollowLogs(ctx, id, since, func(lines []ContainerLogLine) error { return emit("lines", lines) })
		if errors.Is(err, ErrNotFound) {
			return realtime.ErrNotFound
		}
		return err
	})
}
