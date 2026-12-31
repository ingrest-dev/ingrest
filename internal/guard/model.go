package guard

import (
	"errors"
	"net/netip"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	settingsKey = "guard"

	JobAgent = "guard.agent"

	ContainerName = "ingrest-tetragon"
	Component     = "tetragon"
	Version       = "1.8.0"
	Image         = upstream.Tetragon

	specVersion    = "2"
	labelSystem    = "dev.ingrest.system"
	labelComponent = "dev.ingrest.component"
	labelSpec      = "dev.ingrest.spec"

	memoryLimit = 400 << 20
	goMemLimit  = "300MiB"

	socketInside   = "/run/ingrest-guard/tetragon.sock"
	runInside      = "/var/run/tetragon"
	pidFile        = "tetragon.pid"
	policiesInside = "/etc/tetragon/tetragon.tp.d"

	driftKey = "guard:agent"
)

var ErrNotFound = errors.New("finding not found")

type stored struct {
	Enabled  bool             `json:"enabled"`
	Settings *RuntimeSettings `json:"settings,omitempty"`
}

func (st stored) settings() RuntimeSettings {
	if st.Settings == nil {
		return defaultSettings()
	}
	out := *st.Settings
	if out.Disabled == nil {
		out.Disabled = []string{}
	}
	if out.Enabled == nil {
		out.Enabled = []string{}
	}
	if out.Ignores == nil {
		out.Ignores = []RuntimeIgnore{}
	}
	if out.Severity == nil {
		out.Severity = map[string]string{}
	}
	if out.Custom == nil {
		out.Custom = []RuntimeCustomRule{}
	}
	return out
}

type RuntimeSettings struct {
	Disabled      []string            `json:"disabled" doc:"Built-in rules, on by default, that record nothing" enum:"web_shell,code_write,host_persistence,kernel_load,edge_exec"`
	Enabled       []string            `json:"enabled" doc:"Built-in rules, off by default because they are noisy, that are turned on" enum:"app_shell,host_shell"`
	Severity      map[string]string   `json:"severity" doc:"Severity of built-in rules that differs from the default"`
	Custom        []RuntimeCustomRule `json:"custom" maxItems:"50"`
	Ignores       []RuntimeIgnore     `json:"ignores" maxItems:"200"`
	RetentionDays int                 `json:"retention_days" minimum:"1" maximum:"365"`
}

type RuntimeCustomRule struct {
	ID       string   `json:"id,omitempty" doc:"Empty for a new rule"`
	Name     string   `json:"name" minLength:"1" maxLength:"80"`
	Kind     string   `json:"kind" enum:"exec,write" doc:"exec: a process starts; write: a file is written"`
	Severity string   `json:"severity" enum:"info,warning,critical"`
	Enabled  bool     `json:"enabled"`
	Binaries []string `json:"binaries,omitempty" maxItems:"20" doc:"exec: the program that starts, a file name or a full path"`
	Parents  []string `json:"parents,omitempty" maxItems:"20" doc:"exec: its parent program, a file name or a full path"`
	Args     string   `json:"args,omitempty" maxLength:"200" doc:"exec: the arguments contain this text"`
	Prefixes []string `json:"prefixes,omitempty" maxItems:"20" doc:"write: the path starts with one of these, as the process sees it"`
	Suffixes []string `json:"suffixes,omitempty" maxItems:"20" doc:"write: the path ends with one of these"`
	Workload string   `json:"workload,omitempty" maxLength:"200" doc:"Only this source, e.g. host or container:wp; empty for every source"`
}

type RuntimeIgnore struct {
	Rule     string `json:"rule,omitempty" maxLength:"64" doc:"A built-in rule or the id of a custom rule; empty matches every rule"`
	Workload string `json:"workload,omitempty" maxLength:"200" doc:"Exact workload, e.g. container:wp or host"`
	Binary   string `json:"binary,omitempty" maxLength:"200" doc:"Process binary: a full path or a file name"`
	Path     string `json:"path,omitempty" maxLength:"500" doc:"Matches when the target contains this text"`
	Parent   string `json:"parent,omitempty" maxLength:"200" doc:"Parent binary: a full path or a file name"`
}

func defaultSettings() RuntimeSettings {
	return RuntimeSettings{
		Disabled: []string{},
		Enabled:  []string{},
		Severity: map[string]string{},
		Custom:   []RuntimeCustomRule{},
		Ignores: []RuntimeIgnore{
			{Rule: RuleCodeWrite, Path: "/storage/framework/views/"},
			{Rule: RuleCodeWrite, Path: "/cache/"},
			{Rule: RuleCodeWrite, Path: "/templates_c/"},
		},
		RetentionDays: 30,
	}
}

type RuntimeStream struct {
	Connected bool       `json:"connected"`
	Events    uint64     `json:"events" doc:"Events read since the panel started"`
	Dropped   uint64     `json:"dropped" doc:"Events the agent dropped under load since the panel started"`
	LastEvent *time.Time `json:"last_event,omitempty"`
	Error     string     `json:"error,omitempty"`
	Custom    string     `json:"custom_error,omitempty" doc:"Why the agent refused the policy of custom file rules"`
}

type RuntimeCounts struct {
	Critical int64 `json:"critical"`
	Warning  int64 `json:"warning"`
}

type RuntimeFinding struct {
	ID        string    `json:"id" format:"uuid"`
	Rule      string    `json:"rule" doc:"web_shell, code_write, host_persistence, kernel_load, edge_exec, app_shell, host_shell or the id of a custom rule"`
	RuleName  string    `json:"rule_name,omitempty" doc:"Name of a custom rule"`
	Severity  string    `json:"severity" enum:"info,warning,critical"`
	Workload  string    `json:"workload" doc:"container:<name>, stack:<project>/<service>, rootless:<user>/<name> or host"`
	Binary    string    `json:"binary"`
	Args      string    `json:"args"`
	Parent    string    `json:"parent"`
	Chain     []string  `json:"chain" doc:"Ancestor binaries, nearest first"`
	Target    string    `json:"target" doc:"File path, or parent and child of a process start; * counts what is over 500 different findings of one rule and workload an hour"`
	UID       int64     `json:"uid"`
	Count     int64     `json:"count"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type RuntimeStatus struct {
	Enabled bool          `json:"enabled" doc:"Runtime security is on for this node"`
	Prereq  string        `json:"prereq" enum:",container,btf,cgroup,docker,arch" doc:"Why the agent cannot run here; empty when it can"`
	Agent   RuntimeAgent  `json:"agent"`
	Stream  RuntimeStream `json:"stream"`
	Day     RuntimeCounts `json:"day" doc:"Findings seen in the last 24 hours"`
}

type RuntimeAgent struct {
	State       string     `json:"state" enum:"absent,starting,running,unhealthy,stopped" doc:"absent: no agent container"`
	Version     string     `json:"version" doc:"Tetragon version this panel runs"`
	Image       string     `json:"image"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	MemoryBytes int64      `json:"memory_bytes" doc:"Memory used by the agent container, 0 when unknown"`
	MemoryLimit int64      `json:"memory_limit"`
	Kernel      string     `json:"kernel"`
	Error       string     `json:"error,omitempty"`
}

type RuntimePlanItem struct {
	Code string   `json:"code"`
	Args []string `json:"args"`
}

type RuntimePlan struct {
	Enable   bool              `json:"enable"`
	Changes  []RuntimePlanItem `json:"changes"`
	Notes    []RuntimePlanItem `json:"notes"`
	Blockers []RuntimePlanItem `json:"blockers"`
}

type RuntimeAgentApply struct {
	Enable bool `json:"enable"`
}

func item(code string, args ...string) RuntimePlanItem {
	if args == nil {
		args = []string{}
	}
	return RuntimePlanItem{Code: code, Args: args}
}

type Connect struct {
	At       time.Time
	Workload string
	Binary   string
	Addr     netip.Addr
	Port     uint16
}

func CurrentImage() string { return components.Image(Component, Image) }

func CurrentVersion() string { return components.Version(CurrentImage()) }
