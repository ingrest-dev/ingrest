package procs

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

var (
	ErrNotFound  = errors.New("process not found")
	ErrNameTaken = errors.New("a process with this name exists")
	ErrUnit      = errors.New("systemd refused the request")

	nameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	userRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}(:[A-Za-z0-9._-]{1,64})?$`)
	sizeRe   = regexp.MustCompile(`^[1-9][0-9]{0,8}[KMGT]?$`)
)

const (
	UnitPrefix        = "ingrest-proc-"
	DefaultRestartSec = 5
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

type ProcSpec struct {
	Description string `json:"description,omitempty" maxLength:"200"`
	Command     string `json:"command" minLength:"1" maxLength:"8192" doc:"Run with /bin/sh -c; a single simple command is started with exec so it becomes the main PID"`
	User        string `json:"user,omitempty" maxLength:"129" doc:"user or user:group; default root"`
	Dir         string `json:"dir,omitempty" maxLength:"4096" doc:"Working directory; default the user's home"`
	Restart     string `json:"restart,omitempty" enum:"always,on-failure,no" doc:"Default always"`
	RestartSec  int    `json:"restart_sec,omitempty" minimum:"0" maximum:"3600" doc:"Seconds between restarts; 0 means the default 5"`
	MemoryMax   string `json:"memory_max,omitempty" maxLength:"16" example:"512M" doc:"Hard memory limit: bytes or K, M, G, T suffix; empty for none"`
	CPUQuota    int    `json:"cpu_quota,omitempty" minimum:"0" maximum:"25600" doc:"Percent of one CPU (200 = two CPUs); 0 for none"`
	Autostart   bool   `json:"autostart" required:"false" doc:"Start at boot (systemctl enable); default false"`
}

type ProcInput struct {
	Name  string                `json:"name" minLength:"1" maxLength:"48" doc:"Lowercase letters, digits and dashes; the unit is ingrest-proc-<name>.service. Cannot be changed"`
	Spec  ProcSpec              `json:"spec"`
	Env   []envvars.EnvVarInput `json:"env,omitempty" maxItems:"64"`
	Start *bool                 `json:"start,omitempty" doc:"Create: start right away (default true). Update: restart if running (default true)"`
}

type ProcStatus struct {
	Active     string     `json:"active" doc:"systemd ActiveState: active, inactive, failed, activating, deactivating, reloading or unknown"`
	Sub        string     `json:"sub,omitempty"`
	Result     string     `json:"result,omitempty"`
	PID        int        `json:"pid,omitempty"`
	Since      *time.Time `json:"since,omitempty" doc:"When the unit entered the active state"`
	Restarts   int        `json:"restarts"`
	Memory     *int64     `json:"memory,omitempty" doc:"Bytes"`
	CPU        *float64   `json:"cpu,omitempty" doc:"Percent of one CPU since the previous status read"`
	ExitStatus *int       `json:"exit_status,omitempty"`
	Enabled    string     `json:"enabled,omitempty" doc:"UnitFileState: enabled, disabled, ..."`
}

type Process struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Unit      string               `json:"unit"`
	Spec      ProcSpec             `json:"spec"`
	Env       []envvars.EnvVarItem `json:"env"`
	Status    ProcStatus           `json:"status"`
	CreatedAt time.Time            `json:"created_at"`
	UpdatedAt time.Time            `json:"updated_at"`
}

type ProcLogLine struct {
	Time     time.Time `json:"time"`
	Message  string    `json:"message"`
	Priority int       `json:"priority" doc:"syslog priority: 0 emerg … 7 debug"`
	Cursor   string    `json:"cursor"`
}

func UnitName(name string) string { return UnitPrefix + name + ".service" }

func (sp *ProcSpec) normalize() {
	sp.Description = strings.TrimSpace(sp.Description)
	sp.Command = strings.TrimSpace(strings.ReplaceAll(sp.Command, "\r\n", "\n"))
	sp.User = strings.TrimSpace(sp.User)
	sp.Dir = strings.TrimSpace(sp.Dir)
	sp.MemoryMax = strings.ToUpper(strings.TrimSpace(sp.MemoryMax))
	if sp.Restart == "" {
		sp.Restart = "always"
	}
	if sp.RestartSec == 0 {
		sp.RestartSec = DefaultRestartSec
	}
}

func (sp ProcSpec) validate() error {
	if sp.Command == "" {
		return invalid("spec.command", "command is required")
	}
	if strings.ContainsRune(sp.Command, 0) {
		return invalid("spec.command", "command contains a NUL byte")
	}
	if strings.ContainsAny(sp.Description, "\n\r") || strings.HasSuffix(sp.Description, `\`) {
		return invalid("spec.description", "single line only, not ending with a backslash")
	}
	if sp.User != "" && !userRe.MatchString(sp.User) {
		return invalid("spec.user", "use user or user:group")
	}
	if sp.Dir != "" && (!filepath.IsAbs(sp.Dir) || filepath.Clean(sp.Dir) != sp.Dir || strings.ContainsAny(sp.Dir, "\n\r") || strings.HasSuffix(sp.Dir, `\`)) {
		return invalid("spec.dir", "use an absolute clean path")
	}
	switch sp.Restart {
	case "always", "on-failure", "no":
	default:
		return invalid("spec.restart", "use always, on-failure or no")
	}
	if sp.RestartSec < 0 || sp.RestartSec > 3600 {
		return invalid("spec.restart_sec", "0 to 3600 seconds")
	}
	if sp.MemoryMax != "" && !sizeRe.MatchString(sp.MemoryMax) {
		return invalid("spec.memory_max", "use bytes or a K, M, G, T suffix, e.g. 512M")
	}
	if sp.CPUQuota < 0 || sp.CPUQuota > 25600 {
		return invalid("spec.cpu_quota", "0 to 25600 percent")
	}
	return nil
}

func mergeEnv(old []envvars.Entry, in []envvars.EnvVarInput) ([]envvars.Entry, error) {
	if err := validateEnv(in); err != nil {
		return nil, err
	}
	return envvars.Merge(old, in, invalid)
}

func validateEnv(env []envvars.EnvVarInput) error {
	seen := map[string]bool{}
	for i, e := range env {
		field := fmt.Sprintf("env[%d]", i)
		if !envKeyRe.MatchString(e.Key) {
			return invalid(field+".key", "letters, digits and _; must not start with a digit")
		}
		if seen[e.Key] {
			return invalid(field+".key", "duplicate variable %s", e.Key)
		}
		seen[e.Key] = true
		if e.Value != nil && strings.ContainsAny(*e.Value, "\n\r\x00") {
			return invalid(field+".value", "single line only")
		}
	}
	return nil
}
