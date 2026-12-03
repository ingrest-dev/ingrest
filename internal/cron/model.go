package cron

import (
	"errors"
	"fmt"
	"net/url"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	robfig "github.com/robfig/cron/v3"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/lazyre"
)

var (
	ErrNotFound  = errors.New("cron job not found")
	ErrNameTaken = errors.New("a cron job with this name exists")
	ErrRunning   = errors.New("the job is already running")
	ErrFinished  = errors.New("the run has finished")
	ErrReboot    = errors.New("a reboot job exists already")

	nameRe      = lazyre.New(`^[\p{L}\p{N}][\p{L}\p{N} ._:()/+-]{0,63}$`)
	envKeyRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	containerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	headerRe    = lazyre.New(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,128}$`)
	uuidRe      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	runtimeRe   = regexp.MustCompile(`^[a-z]{1,16}(@[a-z_][a-z0-9_.-]{0,31})?$`)
	userRe      = lazyre.New(`^[A-Za-z0-9._-]{1,64}(:[A-Za-z0-9._-]{1,64})?$`)

	parser = robfig.NewParser(robfig.Minute | robfig.Hour | robfig.Dom | robfig.Month | robfig.Dow | robfig.Descriptor)
)

const (
	DefaultTimeout = 600
	keepRuns       = 100
	DefaultLead    = 15
	rebootMargin   = 15 * 60
	rebootGap      = 12 * time.Hour
	aiTimeout      = 300
)

var (
	AIPeriods = []string{"24h", "7d"}
	AISources = []string{"alerts", "metrics", "sites", "deploys", "audit", "drift", "updates", "backups"}
)

var CleanupTasks = []string{"web_logs", "container_logs", "journal", "dangling", "build_cache", "stopped_containers", "recordings", "trash", "apt_cache"}

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

type CronHeader struct {
	Name  string `json:"name" maxLength:"128"`
	Value string `json:"value" maxLength:"4096" doc:"${NAME} expands to an environment variable of the job"`
}

type CronSpec struct {
	Kind      string       `json:"kind" enum:"shell,container,http,backup,cleanup,reboot,ai"`
	Schedule  string       `json:"schedule" minLength:"1" maxLength:"128" example:"0 3 * * *" doc:"Five cron fields (minute hour day month weekday) or @hourly, @daily, @weekly, @monthly, @yearly; server local time"`
	Command   string       `json:"command,omitempty" maxLength:"8192" doc:"shell and container: run with /bin/sh -c"`
	User      string       `json:"user,omitempty" maxLength:"129" doc:"shell: local user (default root); container: exec user"`
	Dir       string       `json:"dir,omitempty" maxLength:"4096" doc:"shell: working directory; default the user's home"`
	Container string       `json:"container,omitempty" maxLength:"128" doc:"container: container name"`
	Runtime   string       `json:"runtime,omitempty" maxLength:"64" doc:"container: runtime of the container (docker or docker@<user>); default the rootful runtimes"`
	Method    string       `json:"method,omitempty" enum:"GET,POST,PUT,PATCH,DELETE,HEAD" doc:"http: default GET"`
	URL       string       `json:"url,omitempty" maxLength:"2048" doc:"http: request URL; ${NAME} expands to an environment variable"`
	Headers   []CronHeader `json:"headers,omitempty" maxItems:"32"`
	Body      string       `json:"body,omitempty" maxLength:"65536"`
	BackupSet string       `json:"backup_set,omitempty" maxLength:"36" doc:"backup: id of the backup set to run"`
	Tasks     []string     `json:"tasks,omitempty" maxItems:"16" enum:"web_logs,container_logs,journal,dangling,build_cache,stopped_containers,recordings,trash,apt_cache" doc:"cleanup: tasks to run, see GET /cleanup"`
	Required  bool         `json:"only_required,omitempty" doc:"reboot: reboot only when the OS asks for it (/var/run/reboot-required)"`
	Lead      int          `json:"lead,omitempty" minimum:"0" maximum:"120" doc:"reboot: minutes between the notification and the reboot, the run can be canceled meanwhile; default 15"`
	Prompt    string       `json:"prompt,omitempty" maxLength:"4000" doc:"ai: what the report should cover, in the owner's words"`
	Period    string       `json:"period,omitempty" enum:"24h,7d" doc:"ai: time range of the facts; default 24h"`
	Sources   []string     `json:"sources,omitempty" maxItems:"10" enum:"alerts,metrics,sites,deploys,audit,drift,updates,backups" doc:"ai: facts the model gets"`
	Channels  []string     `json:"channels,omitempty" maxItems:"10" doc:"ai: alert channel ids that receive the report"`
	Expect    int          `json:"expect,omitempty" minimum:"0" maximum:"599" doc:"http: expected status; 0 accepts any 2xx"`
	Timeout   int          `json:"timeout,omitempty" minimum:"0" maximum:"86400" doc:"Seconds; default 600"`
	Overlap   string       `json:"overlap,omitempty" enum:"skip,parallel" doc:"skip (default): a scheduled run is skipped while the previous one is active"`
	Notify    bool         `json:"notify,omitempty" doc:"Alert on failed and missed runs"`
}

type CronInput struct {
	Name    string                `json:"name" minLength:"1" maxLength:"64"`
	Enabled *bool                 `json:"enabled,omitempty" doc:"Default true"`
	Spec    CronSpec              `json:"spec"`
	Env     []envvars.EnvVarInput `json:"env,omitempty" maxItems:"64"`
}

type CronJob struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Enabled   bool                 `json:"enabled"`
	Spec      CronSpec             `json:"spec"`
	Env       []envvars.EnvVarItem `json:"env"`
	NextRun   *time.Time           `json:"next_run,omitempty"`
	LastRun   *CronRun             `json:"last_run,omitempty"`
	Recent    []string             `json:"recent" doc:"Statuses of the last 10 finished runs, oldest first"`
	Running   int                  `json:"running"`
	CreatedAt time.Time            `json:"created_at"`
	UpdatedAt time.Time            `json:"updated_at"`
}

type CronRun struct {
	ID          string     `json:"id"`
	JobID       string     `json:"job_id"`
	Trigger     string     `json:"trigger" enum:"schedule,manual"`
	Actor       string     `json:"actor,omitempty"`
	Status      string     `json:"status" enum:"running,succeeded,failed,timeout,canceled,skipped,missed"`
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Duration    float64    `json:"duration" doc:"Seconds"`
	ExitCode    *int       `json:"exit_code,omitempty"`
	Error       string     `json:"error,omitempty"`
	Output      *string    `json:"output,omitempty" doc:"Last 64 KiB of stdout and stderr; only in the run detail"`
}

func parseSchedule(expr string) (robfig.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "@every") || strings.Contains(expr, "TZ=") {
		return nil, invalid("spec.schedule", "use five cron fields or @hourly, @daily, @weekly, @monthly, @yearly")
	}
	s, err := parser.Parse(expr)
	if err != nil {
		return nil, invalid("spec.schedule", "%s", err.Error())
	}
	return s, nil
}

func sparse(expr string, gap time.Duration) bool {
	sched, err := parseSchedule(expr)
	if err != nil {
		return false
	}
	at := sched.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	end := at.AddDate(1, 1, 0)
	for range 1000 {
		next := sched.Next(at)
		if next.IsZero() || next.After(end) {
			return true
		}
		if next.Sub(at) < gap {
			return false
		}
		at = next
	}
	return true
}

func NextRuns(expr string, from time.Time, n int) ([]time.Time, error) {
	s, err := parseSchedule(expr)
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, n)
	t := from
	for range n {
		t = s.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t)
	}
	return out, nil
}

func normalize(in *CronInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if !nameRe().MatchString(in.Name) {
		return invalid("name", "1-64 letters, digits, spaces and . _ : ( ) / + -")
	}
	sp := &in.Spec
	sp.Schedule = strings.Join(strings.Fields(sp.Schedule), " ")
	if _, err := parseSchedule(sp.Schedule); err != nil {
		return err
	}
	if sp.Timeout == 0 {
		sp.Timeout = DefaultTimeout
	}
	if sp.Overlap == "" {
		sp.Overlap = "skip"
	}
	if sp.Kind != "reboot" {
		sp.Required, sp.Lead = false, 0
	}
	if sp.Kind != "ai" {
		sp.Prompt, sp.Period, sp.Sources, sp.Channels = "", "", nil, nil
	}
	switch sp.Kind {
	case "shell":
		if strings.TrimSpace(sp.Command) == "" {
			return invalid("spec.command", "enter a command")
		}
		if sp.User != "" {
			if _, err := user.Lookup(sp.User); err != nil {
				return invalid("spec.user", "unknown local user %q", sp.User)
			}
		}
		if sp.Dir != "" && !filepath.IsAbs(sp.Dir) {
			return invalid("spec.dir", "must be an absolute path")
		}
		sp.Container, sp.Runtime, sp.Method, sp.URL, sp.Headers, sp.Body, sp.Expect = "", "", "", "", nil, "", 0
		sp.BackupSet, sp.Tasks = "", nil
	case "container":
		if strings.TrimSpace(sp.Command) == "" {
			return invalid("spec.command", "enter a command")
		}
		if !containerRe.MatchString(sp.Container) {
			return invalid("spec.container", "enter a container name")
		}
		if sp.User != "" && !userRe().MatchString(sp.User) {
			return invalid("spec.user", "invalid user")
		}
		if sp.Runtime != "" && !runtimeRe.MatchString(sp.Runtime) {
			return invalid("spec.runtime", "invalid runtime")
		}
		sp.Dir, sp.Method, sp.URL, sp.Headers, sp.Body, sp.Expect = "", "", "", nil, "", 0
		sp.BackupSet, sp.Tasks = "", nil
	case "http":
		if sp.Method == "" {
			sp.Method = "GET"
		}
		u, err := url.Parse(sp.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return invalid("spec.url", "enter an http or https URL")
		}
		for i, h := range sp.Headers {
			if !headerRe().MatchString(h.Name) || strings.ContainsAny(h.Value, "\r\n") {
				return invalid(fmt.Sprintf("spec.headers[%d]", i), "invalid header")
			}
		}
		sp.Command, sp.User, sp.Dir, sp.Container, sp.Runtime = "", "", "", "", ""
		sp.BackupSet, sp.Tasks = "", nil
	case "backup":
		if !uuidRe.MatchString(sp.BackupSet) {
			return invalid("spec.backup_set", "select a backup set")
		}
		clearExec(sp)
		sp.Tasks = nil
	case "cleanup":
		if len(sp.Tasks) == 0 {
			return invalid("spec.tasks", "select at least one task")
		}
		for _, t := range sp.Tasks {
			if !slices.Contains(CleanupTasks, t) {
				return invalid("spec.tasks", "unknown task %q", t)
			}
		}
		clearExec(sp)
		sp.BackupSet = ""
	case "reboot":
		if !sparse(sp.Schedule, rebootGap) {
			return invalid("spec.schedule", "runs of a reboot job must be at least %d hours apart", int(rebootGap.Hours()))
		}
		if sp.Lead == 0 {
			sp.Lead = DefaultLead
		}
		if sp.Lead < 1 || sp.Lead > 120 {
			return invalid("spec.lead", "between 1 and 120 minutes")
		}
		clearExec(sp)
		sp.BackupSet, sp.Tasks = "", nil
		sp.Timeout, sp.Overlap = sp.Lead*60+rebootMargin, "skip"
		in.Env = nil
	case "ai":
		sp.Prompt = strings.TrimSpace(sp.Prompt)
		if sp.Prompt == "" || utf8.RuneCountInString(sp.Prompt) > 4000 {
			return invalid("spec.prompt", "describe the report in 1 to 4000 characters")
		}
		if sp.Period == "" {
			sp.Period = "24h"
		}
		if !slices.Contains(AIPeriods, sp.Period) {
			return invalid("spec.period", "24h or 7d")
		}
		sources := []string{}
		for _, src := range sp.Sources {
			if !slices.Contains(AISources, src) {
				return invalid("spec.sources", "unknown source %q", src)
			}
			if !slices.Contains(sources, src) {
				sources = append(sources, src)
			}
		}
		if len(sources) == 0 {
			return invalid("spec.sources", "select at least one source")
		}
		channels := []string{}
		for _, ch := range sp.Channels {
			if !uuidRe.MatchString(ch) {
				return invalid("spec.channels", "invalid channel id")
			}
			if !slices.Contains(channels, ch) {
				channels = append(channels, ch)
			}
		}
		if len(channels) == 0 {
			return invalid("spec.channels", "select at least one channel")
		}
		sp.Sources, sp.Channels = sources, channels
		clearExec(sp)
		sp.BackupSet, sp.Tasks = "", nil
		sp.Timeout, sp.Overlap = aiTimeout, "skip"
		in.Env = nil
	default:
		return invalid("spec.kind", "unknown kind")
	}
	seen := map[string]bool{}
	for i, e := range in.Env {
		if !envKeyRe.MatchString(e.Key) {
			return invalid(fmt.Sprintf("env[%d].key", i), "invalid variable name")
		}
		if seen[e.Key] {
			return invalid(fmt.Sprintf("env[%d].key", i), "duplicate variable %s", e.Key)
		}
		seen[e.Key] = true
	}
	return nil
}

func clearExec(sp *CronSpec) {
	sp.Command, sp.User, sp.Dir, sp.Container, sp.Runtime = "", "", "", "", ""
	sp.Method, sp.URL, sp.Headers, sp.Body, sp.Expect = "", "", nil, "", 0
}
