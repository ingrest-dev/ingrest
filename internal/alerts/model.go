package alerts

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/metrics"
)

const (
	KindMetric      = "metric"
	KindDisk        = "disk"
	KindCert        = "cert"
	KindSiteDown    = "site_down"
	KindSite5xx     = "site_5xx"
	KindSiteP95     = "site_p95"
	KindNewCountry  = "new_country"
	KindEgressNew   = "egress_new"
	KindEgressNoDNS = "egress_no_dns"
	KindEgressBlock = "egress_block"
	KindRuntime     = "runtime"
	KindDNSNXDomain = "dns_nxdomain"
	KindDNSEntropy  = "dns_entropy"
	KindRestarts    = "container_restarts"
	KindUnhealthy   = "container_unhealthy"
	KindOOM         = "container_oom"
	KindBackup      = "backup"
	KindCron        = "cron"
	KindLogin       = "login"
	KindAutoban     = "autoban"
	KindProcess     = "process"
	KindMeshPeer    = "mesh_peer"
	KindNodeOffline = "node_offline"
	KindUpstream    = "upstream_health"
	KindPgPool      = "pg_pool_wait"
	KindPgReplLag   = "pg_repl_lag"
	KindOSUpdates   = "os_updates"
	KindLibrary     = "library_updates"
	KindDeploy      = "deploy"
	KindMCPApproval = "mcp_approval"
	KindVuln        = "vuln"
	KindVulnAction  = "vuln_action"
	KindDrift       = "drift"
	KindReboot      = "reboot"
	KindPanelCrash  = "panel_crash"
	KindConsole     = "console_reset"
	KindPasskeyOff  = "passkey_fallback"
	KindCtrUpdates  = "container_updates"
	KindTimeSync    = "time_sync"
	KindHostUnits   = "host_units"
	KindAccount     = "account_change"
	KindSSHLogin    = "ssh_login"
	KindEdgeDenied  = "edge_denied"
	KindCtlOutdated = "controller_outdated"
	KindDevSettings = "dev_settings"
	KindTokenNewIP  = "token_new_ip"
	SeverityInfo    = "info"
	SeverityWarning = "warning"
	SeverityCrit    = "critical"
	SeverityNone    = "none"

	ChannelShoutrrr = "shoutrrr"

	StatusFiring   = "firing"
	StatusResolved = "resolved"

	settingsKey  = "alerts.settings"
	evalInterval = 30 * time.Second
	resolvedKeep = 30 * 24 * time.Hour
)

var (
	Kinds      = []string{KindMetric, KindDisk, KindCert, KindSiteDown, KindSite5xx, KindSiteP95, KindNewCountry, KindRestarts, KindUnhealthy, KindOOM, KindBackup, KindCron, KindDeploy, KindLogin, KindAutoban, KindProcess, KindMeshPeer, KindNodeOffline, KindUpstream, KindOSUpdates, KindLibrary, KindMCPApproval, KindVuln, KindVulnAction, KindDrift, KindEgressNew, KindEgressNoDNS, KindEgressBlock, KindDNSNXDomain, KindDNSEntropy, KindReboot, KindPgPool, KindPgReplLag, KindRuntime, KindPanelCrash, KindConsole, KindPasskeyOff, KindCtrUpdates, KindTimeSync, KindHostUnits, KindAccount, KindSSHLogin, KindEdgeDenied, KindCtlOutdated, KindTokenNewIP, KindDevSettings}
	Severities = []string{SeverityInfo, SeverityWarning, SeverityCrit}
	Metrics    = []string{"cpu", "iowait", "load1", "load15", "mem", "swap", "net_rx", "net_tx", "disk_read", "disk_write", "http_req", "http_5xx", "conntrack"}
	clockRe    = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

type AlertRuleParams struct {
	Metric    string   `json:"metric,omitempty" enum:"cpu,iowait,load1,load15,mem,swap,net_rx,net_tx,disk_read,disk_write,http_req,http_5xx,conntrack" doc:"metric: percent for cpu/iowait/mem/swap/conntrack, Mbit/s for net, MB/s for disk, per second for http"`
	Op        string   `json:"op,omitempty" enum:">,<" doc:"metric: comparison"`
	Threshold float64  `json:"threshold,omitempty" doc:"metric value; pg_pool_wait seconds a client waits for a server connection; pg_repl_lag seconds a replica is behind; disk used percent; site_5xx percent; site_p95 milliseconds; new_country minimum requests today; cert days; container_restarts exits in 10 min; backup max age in hours (0 only failures); autoban bans per hour; os_updates pending packages (0 only security updates)"`
	Window    int      `json:"window,omitempty" minimum:"0" maximum:"3600" doc:"Seconds the condition must hold (metric, site_down, site_5xx, site_p95, container_unhealthy, process, mesh_peer, node_offline, upstream_health, pg_pool_wait, pg_repl_lag, time_sync, host_units)"`
	Target    string   `json:"target,omitempty" maxLength:"255" doc:"Only this mount, site, container, certificate name, backup set, cron job, process, systemd unit (host_units), private network peer, node, site (upstream_health) or PostgreSQL instance (pg_pool_wait, pg_repl_lag); empty means all (mesh_peer: peers used as site upstreams)"`
	Mode      string   `json:"mode,omitempty" enum:"new_ip,every,new_asn" doc:"ssh_login: new_ip alerts on the first login of a user from an address, every on each login. token_new_ip: new_asn (default) alerts when a token or OAuth connection is used from a network (AS) it never used, new_ip on every new address (IPv6 by /64)"`
	Except    []string `json:"except,omitempty" maxItems:"50" doc:"ssh_login: logins that never alert: a user name, an address or CIDR, or user@CIDR. token_new_ip: a token name, an address or CIDR, or name@CIDR"`
}

type AlertRule struct {
	ID           string          `json:"id"`
	Name         string          `json:"name,omitempty" doc:"Empty uses the default name of the kind"`
	Kind         string          `json:"kind" enum:"metric,disk,cert,site_down,site_5xx,site_p95,new_country,container_restarts,container_unhealthy,container_oom,backup,cron,deploy,login,autoban,process,mesh_peer,node_offline,upstream_health,os_updates,library_updates,mcp_approval,vuln,vuln_action,drift,egress_new,egress_no_dns,egress_block,dns_nxdomain,dns_entropy,reboot,pg_pool_wait,pg_repl_lag,runtime,panel_crash,console_reset,passkey_fallback,container_updates,time_sync,host_units,account_change,ssh_login,edge_denied,controller_outdated,token_new_ip,dev_settings"`
	Params       AlertRuleParams `json:"params"`
	Severity     string          `json:"severity" enum:"info,warning,critical"`
	Channels     []string        `json:"channels" doc:"Channel ids this rule sends to, on top of channels subscribed to its severity"`
	ChannelsOnly bool            `json:"channels_only" doc:"Send only to the listed channels, skipping severity subscriptions; with none listed, incidents stay in the panel"`
	Enabled      bool            `json:"enabled"`
	Expression   string          `json:"expression" readOnly:"true"`
	Firing       int             `json:"firing" readOnly:"true"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

type AlertRuleInput struct {
	Name         string          `json:"name,omitempty" maxLength:"100"`
	Kind         string          `json:"kind" enum:"metric,disk,cert,site_down,site_5xx,site_p95,new_country,container_restarts,container_unhealthy,container_oom,backup,cron,deploy,login,autoban,process,mesh_peer,node_offline,upstream_health,os_updates,library_updates,mcp_approval,vuln,vuln_action,drift,egress_new,egress_no_dns,egress_block,dns_nxdomain,dns_entropy,reboot,pg_pool_wait,pg_repl_lag,runtime,panel_crash,console_reset,passkey_fallback,container_updates,time_sync,host_units,account_change,ssh_login,edge_denied,controller_outdated,token_new_ip,dev_settings"`
	Params       AlertRuleParams `json:"params"`
	Severity     string          `json:"severity" enum:"info,warning,critical"`
	Channels     []string        `json:"channels,omitempty" maxItems:"20"`
	ChannelsOnly bool            `json:"channels_only,omitempty" doc:"Send only to the listed channels, skipping severity subscriptions"`
	Enabled      *bool           `json:"enabled,omitempty"`
}

type AlertRulesChannelsInput struct {
	IDs          []string `json:"ids" minItems:"1" maxItems:"200" doc:"Rule ids to change"`
	Add          []string `json:"add,omitempty" maxItems:"20" doc:"Channel ids to add to every rule"`
	Remove       []string `json:"remove,omitempty" maxItems:"20" doc:"Channel ids to remove from every rule"`
	ChannelsOnly *bool    `json:"channels_only,omitempty" doc:"Set channels_only on every rule; omitted keeps each rule's value"`
}

type AlertIncident struct {
	ID            string      `json:"id"`
	RuleID        string      `json:"rule_id"`
	RuleKind      string      `json:"rule_kind"`
	Key           string      `json:"key"`
	Severity      string      `json:"severity" enum:"info,warning,critical"`
	Title         string      `json:"title"`
	Detail        string      `json:"detail,omitempty"`
	Link          string      `json:"link,omitempty" doc:"Panel path with the details"`
	Value         *float64    `json:"value,omitempty"`
	Status        string      `json:"status" enum:"firing,resolved"`
	StartedAt     time.Time   `json:"started_at"`
	ResolvedAt    *time.Time  `json:"resolved_at,omitempty"`
	AckedAt       *time.Time  `json:"acked_at,omitempty"`
	AckedBy       string      `json:"acked_by,omitempty"`
	MutedUntil    *time.Time  `json:"muted_until,omitempty"`
	NotifiedAt    *time.Time  `json:"notified_at,omitempty"`
	Notifications int         `json:"notifications"`
	Pending       bool        `json:"pending" doc:"Held for the digest after quiet hours"`
	AI            *IncidentAI `json:"ai,omitempty" doc:"What the AI task alerts.explain answered"`
}

type channelConfig struct {
	Service string            `json:"service,omitempty"`
	Fields  map[string]string `json:"fields,omitempty"`
	Secrets []string          `json:"secrets,omitempty"`
}

type channelSecret struct {
	URL string `json:"url,omitempty"`
}

type AlertChannel struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Enabled      bool              `json:"enabled"`
	Service      string            `json:"service" doc:"Shoutrrr service scheme, see listAlertChannelServices"`
	Fields       map[string]string `json:"fields,omitempty" doc:"Fields that differ from their defaults, secrets left out"`
	SecretFields []string          `json:"secret_fields,omitempty" doc:"Secret fields that hold a value"`
	HasSecret    bool              `json:"has_secret" doc:"A service URL is stored"`
	Host         string            `json:"host,omitempty" doc:"Host of the address a generic webhook posts to"`
	MinSeverity  string            `json:"min_severity" enum:"none,info,warning,critical" doc:"Incidents of this severity and higher from every rule come here, except rules with channels_only; none means only rules that list the channel"`
	Rules        int               `json:"rules" doc:"Rules that send to this channel, by listing it or by severity"`
	LastSentAt   *time.Time        `json:"last_sent_at,omitempty"`
	LastError    string            `json:"last_error,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

type AlertChannelInput struct {
	Name        string            `json:"name" minLength:"1" maxLength:"64"`
	Enabled     *bool             `json:"enabled,omitempty"`
	MinSeverity string            `json:"min_severity,omitempty" enum:"none,info,warning,critical" doc:"Incidents of this severity and higher from every rule come here, except rules with channels_only; none (the default) means only rules that list the channel; on update an omitted value keeps the stored one"`
	Service     string            `json:"service,omitempty" maxLength:"32" doc:"Shoutrrr service scheme; on update an omitted service keeps the stored one"`
	Fields      map[string]string `json:"fields,omitempty" maxProperties:"64" doc:"Field values by key; on update an omitted field keeps its value and an empty one returns to the default"`
	URL         string            `json:"url,omitempty" maxLength:"2048" doc:"A full Shoutrrr service URL that replaces service and fields"`
}

type AlertQuietHours struct {
	Enabled bool   `json:"enabled"`
	From    string `json:"from" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" example:"23:00"`
	To      string `json:"to" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" example:"08:00"`
}

type AlertSettings struct {
	Repeat   int             `json:"repeat" minimum:"0" maximum:"1440" doc:"Minutes between repeated notifications while an incident is not acknowledged; 0 disables"`
	Resolved bool            `json:"resolved" doc:"Notify when an incident resolves"`
	Quiet    AlertQuietHours `json:"quiet" doc:"Warning and info notifications wait and arrive as one digest after quiet hours; critical ones are always sent"`
	Language string          `json:"language" enum:"en,ru" doc:"Language of notifications"`
	PanelURL string          `json:"panel_url,omitempty" doc:"Panel address used to make absolute links in notifications, e.g. https://panel.example.com:24817"`
}

func DefaultSettings() AlertSettings {
	return AlertSettings{Repeat: 60, Resolved: true, Quiet: AlertQuietHours{From: "23:00", To: "08:00"}, Language: "en"}
}

func (a *AlertSettings) normalize() error {
	if a.Repeat < 0 || a.Repeat > 1440 {
		return invalid("repeat", "between 0 and 1440 minutes")
	}
	if a.Language == "" {
		a.Language = "en"
	}
	if a.Language != "en" && a.Language != "ru" {
		return invalid("language", "en or ru")
	}
	if a.Quiet.From == "" {
		a.Quiet.From = "23:00"
	}
	if a.Quiet.To == "" {
		a.Quiet.To = "08:00"
	}
	if !clockRe.MatchString(a.Quiet.From) {
		return invalid("quiet.from", "use HH:MM")
	}
	if !clockRe.MatchString(a.Quiet.To) {
		return invalid("quiet.to", "use HH:MM")
	}
	if a.Quiet.Enabled && a.Quiet.From == a.Quiet.To {
		return invalid("quiet.to", "must differ from the start")
	}
	a.PanelURL = strings.TrimRight(strings.TrimSpace(a.PanelURL), "/")
	if a.PanelURL != "" {
		u, err := url.Parse(a.PanelURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return invalid("panel_url", "use an http(s) address without query")
		}
	}
	return nil
}

func (a AlertSettings) link(path string) string {
	if a.PanelURL == "" || path == "" {
		return path
	}
	return a.PanelURL + path
}

func clockMinutes(s string) int {
	h, _ := strconv.Atoi(s[:2])
	m, _ := strconv.Atoi(s[3:])
	return h*60 + m
}

func (q AlertQuietHours) active(t time.Time) bool {
	if !q.Enabled || !clockRe.MatchString(q.From) || !clockRe.MatchString(q.To) {
		return false
	}
	now := t.Hour()*60 + t.Minute()
	from, to := clockMinutes(q.From), clockMinutes(q.To)
	if from < to {
		return now >= from && now < to
	}
	return now >= from || now < to
}

func normalizeRule(in *AlertRuleInput, channels map[string]bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if utf8.RuneCountInString(in.Name) > 100 {
		return invalid("name", "at most 100 characters")
	}
	if !slices.Contains(Kinds, in.Kind) {
		return invalid("kind", "unknown kind")
	}
	if !slices.Contains(Severities, in.Severity) {
		return invalid("severity", "info, warning or critical")
	}
	p := &in.Params
	p.Target = strings.TrimSpace(p.Target)
	keep := AlertRuleParams{Target: p.Target}
	switch in.Kind {
	case KindMetric:
		if !metrics.KnownMetric(p.Metric) {
			return invalid("params.metric", "unknown metric")
		}
		if p.Op != ">" && p.Op != "<" {
			return invalid("params.op", "> or <")
		}
		if p.Window < 60 || p.Window > 3600 {
			return invalid("params.window", "between 1 minute and 1 hour")
		}
		if p.Threshold < 0 || (percentMetric(p.Metric) && p.Threshold > 100) {
			return invalid("params.threshold", "out of range")
		}
		keep = AlertRuleParams{Metric: p.Metric, Op: p.Op, Threshold: p.Threshold, Window: p.Window}
	case KindDisk:
		if err := diskParams(*p, &keep); err != nil {
			return err
		}
	case KindCert:
		if p.Threshold < 1 || p.Threshold > 90 {
			return invalid("params.threshold", "between 1 and 90 days")
		}
		keep.Threshold = float64(int(p.Threshold))
	case KindSiteDown, KindUnhealthy:
		if p.Window < 30 || p.Window > 3600 {
			return invalid("params.window", "between 30 seconds and 1 hour")
		}
		keep.Window = p.Window
	case KindSite5xx:
		if p.Threshold <= 0 || p.Threshold > 100 {
			return invalid("params.threshold", "percent between 0 and 100")
		}
		if p.Window < 60 || p.Window > 3600 {
			return invalid("params.window", "between 1 minute and 1 hour")
		}
		keep.Threshold, keep.Window = p.Threshold, p.Window/60*60
	case KindSiteP95:
		if p.Threshold < 10 || p.Threshold > 60000 {
			return invalid("params.threshold", "between 10 and 60000 ms")
		}
		if p.Window < 60 || p.Window > 3600 {
			return invalid("params.window", "between 1 minute and 1 hour")
		}
		keep.Threshold, keep.Window = float64(int(p.Threshold)), p.Window/60*60
	case KindNewCountry:
		if p.Threshold < 1 || p.Threshold > 1000000 {
			return invalid("params.threshold", "between 1 and 1000000 requests")
		}
		keep.Threshold = float64(int(p.Threshold))
	case KindRestarts:
		if p.Threshold < 1 || p.Threshold > 100 {
			return invalid("params.threshold", "between 1 and 100 exits")
		}
		keep.Threshold = float64(int(p.Threshold))
	case KindBackup:
		if p.Threshold < 0 || p.Threshold > 24*90 {
			return invalid("params.threshold", "hours between 0 and 2160")
		}
		keep.Threshold = float64(int(p.Threshold))
	case KindAutoban:
		if p.Threshold < 1 || p.Threshold > 100000 {
			return invalid("params.threshold", "between 1 and 100000 bans")
		}
		keep.Threshold = float64(int(p.Threshold))
	case KindLogin, KindMCPApproval, KindReboot, KindPanelCrash, KindConsole, KindPasskeyOff, KindAccount, KindCtlOutdated, KindDevSettings:
		keep.Target = ""
	case KindTimeSync:
		if p.Window < 60 || p.Window > 3600 {
			return invalid("params.window", "between 1 minute and 1 hour")
		}
		keep = AlertRuleParams{Window: p.Window}
	case KindProcess, KindMeshPeer, KindNodeOffline, KindUpstream, KindHostUnits:
		if p.Window < 0 || p.Window > 3600 {
			return invalid("params.window", "between 0 and 1 hour")
		}
		keep.Window = p.Window
	case KindPgPool, KindPgReplLag:
		if p.Threshold < 1 || p.Threshold > 600 {
			return invalid("params.threshold", "between 1 and 600 seconds")
		}
		if p.Window < 0 || p.Window > 3600 {
			return invalid("params.window", "between 0 and 1 hour")
		}
		keep.Threshold, keep.Window = float64(int(p.Threshold)), p.Window
	case KindSSHLogin:
		keep = AlertRuleParams{Mode: SSHNewIP}
		if p.Mode == SSHEvery {
			keep.Mode = SSHEvery
		} else if p.Mode != "" && p.Mode != SSHNewIP {
			return invalid("params.mode", "new_ip or every")
		}
		except, err := normalizeExceptList(p.Except, sshUserName)
		if err != nil {
			return err
		}
		keep.Except = except
	case KindTokenNewIP:
		keep = AlertRuleParams{Mode: TokenNewASN}
		if p.Mode == SSHNewIP {
			keep.Mode = SSHNewIP
		} else if p.Mode != "" && p.Mode != TokenNewASN {
			return invalid("params.mode", "new_asn or new_ip")
		}
		except, err := normalizeExceptList(p.Except, tokenName)
		if err != nil {
			return err
		}
		keep.Except = except
	case KindOSUpdates:
		if p.Threshold < 0 || p.Threshold > 10000 {
			return invalid("params.threshold", "between 0 and 10000 packages")
		}
		keep.Threshold, keep.Target = float64(int(p.Threshold)), ""
	}
	*p = keep
	seen := map[string]bool{}
	out := []string{}
	for _, id := range in.Channels {
		if !channels[id] {
			return invalid("channels", "unknown channel %s", id)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	in.Channels = out
	return nil
}

func percentMetric(m string) bool {
	return m == "cpu" || m == "iowait" || m == "mem" || m == "swap" || m == "conntrack"
}

var metricUnits = map[string]string{"cpu": "%", "iowait": "%", "mem": "%", "swap": "%", "net_rx": " Mbit/s", "net_tx": " Mbit/s", "disk_read": " MB/s", "disk_write": " MB/s", "http_req": "/s", "http_5xx": "/s", "conntrack": "%"}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func duration(sec int) string {
	switch {
	case sec >= 3600 && sec%3600 == 0:
		return strconv.Itoa(sec/3600) + "h"
	case sec >= 60 && sec%60 == 0:
		return strconv.Itoa(sec/60) + "m"
	}
	return strconv.Itoa(sec) + "s"
}

func expression(kind string, p AlertRuleParams) string {
	t := ""
	if p.Target != "" {
		t = "{" + p.Target + "}"
	}
	switch kind {
	case KindMetric:
		if peakMetric(p.Metric) {
			return fmt.Sprintf("max(%s) %s %s%s over %s", p.Metric, p.Op, num(p.Threshold), metricUnits[p.Metric], duration(p.Window))
		}
		return fmt.Sprintf("%s %s %s%s for %s", p.Metric, p.Op, num(p.Threshold), metricUnits[p.Metric], duration(p.Window))
	case KindDisk:
		return fmt.Sprintf("disk.used%s > %s%%", t, num(p.Threshold))
	case KindCert:
		return fmt.Sprintf("cert.expires%s < %sd", t, num(p.Threshold))
	case KindSiteDown:
		return fmt.Sprintf("http.status%s !~ 2xx|3xx|4xx for %s", t, duration(p.Window))
	case KindSite5xx:
		return fmt.Sprintf("http.5xx_ratio%s > %s%% for %s", t, num(p.Threshold), duration(p.Window))
	case KindSiteP95:
		return fmt.Sprintf("http.p95%s > %sms for %s", t, num(p.Threshold), duration(p.Window))
	case KindNewCountry:
		return fmt.Sprintf("geo.new_country%s, requests today >= %s", t, num(p.Threshold))
	case KindRestarts:
		return fmt.Sprintf("restarts%s >= %s / 10m", t, num(p.Threshold))
	case KindUnhealthy:
		return fmt.Sprintf("health%s = unhealthy for %s", t, duration(p.Window))
	case KindOOM:
		return "oom_killed" + t
	case KindBackup:
		if p.Threshold > 0 {
			return fmt.Sprintf("backup.failed%s or age > %sh", t, num(p.Threshold))
		}
		return "backup.failed" + t
	case KindCron:
		return "cron.failed" + t
	case KindDeploy:
		return "deploy.failed" + t
	case KindLogin:
		return "login.new_ip"
	case KindMCPApproval:
		return "mcp.approval_requested"
	case KindReboot:
		return "reboot.scheduled"
	case KindPanelCrash:
		return "panel.crashed"
	case KindConsole:
		return "console.reset"
	case KindAccount:
		return "account.changed"
	case KindSSHLogin:
		e := "ssh.login"
		if p.Mode != SSHEvery {
			e += ".new_ip"
		}
		if len(p.Except) > 0 {
			e += " unless " + strings.Join(p.Except, ", ")
		}
		return e
	case KindTokenNewIP:
		e := "token." + TokenNewASN
		if p.Mode == SSHNewIP {
			e = "token." + SSHNewIP
		}
		if len(p.Except) > 0 {
			e += " unless " + strings.Join(p.Except, ", ")
		}
		return e
	case KindPasskeyOff:
		return "passkey.fallback"
	case KindCtlOutdated:
		return "controller.api_level < node.api_level"
	case KindDevSettings:
		return "config.dev != {}"
	case KindAutoban:
		return fmt.Sprintf("autoban > %s / 1h", num(p.Threshold))
	case KindProcess:
		return fmt.Sprintf("process%s = failed for %s", t, duration(p.Window))
	case KindTimeSync:
		return fmt.Sprintf("clock.synchronized = no for %s", duration(p.Window))
	case KindHostUnits:
		return fmt.Sprintf("systemd.unit%s = failed for %s", t, duration(p.Window))
	case KindMeshPeer:
		if t == "" {
			t = "{upstreams}"
		}
		return fmt.Sprintf("network.peer%s offline for %s", t, duration(p.Window))
	case KindNodeOffline:
		return fmt.Sprintf("node%s offline for %s", t, duration(p.Window))
	case KindUpstream:
		return fmt.Sprintf("upstream.server%s unhealthy for %s", t, duration(p.Window))
	case KindPgPool:
		return fmt.Sprintf("pg.pool.max_wait%s > %ss for %s", t, num(p.Threshold), duration(p.Window))
	case KindPgReplLag:
		return fmt.Sprintf("pg.replica.lag%s > %ss for %s", t, num(p.Threshold), duration(p.Window))
	case KindVuln:
		return fmt.Sprintf("vulns.notify%s", t)
	case KindVulnAction:
		return fmt.Sprintf("vulns.quarantine%s or vulns.stop%s", t, t)
	case KindDrift:
		return fmt.Sprintf("host.changed_outside%s", t)
	case KindRuntime:
		return fmt.Sprintf("runtime.finding%s", t)
	case KindEdgeDenied:
		return fmt.Sprintf("webserver.kernel_denied%s", t)
	case KindOSUpdates:
		if p.Threshold > 0 {
			return fmt.Sprintf("os.security > 0 or os.pending >= %s", num(p.Threshold))
		}
		return "os.security > 0"
	case KindLibrary:
		return "library.update_available"
	case KindCtrUpdates:
		return "container.update_available or container.update_failed"
	}
	return kind
}

func normalizeChannel(in *AlertChannelInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 64 {
		return invalid("name", "1 to 64 characters")
	}
	in.URL = strings.TrimSpace(in.URL)
	in.Service = strings.ToLower(strings.TrimSpace(in.Service))
	if in.URL == "" && in.Service == "" {
		return invalid("service", "pick a service")
	}
	fields := map[string]string{}
	for k, v := range in.Fields {
		fields[strings.ToLower(strings.TrimSpace(k))] = v
	}
	in.Fields = fields
	if in.MinSeverity != "" && in.MinSeverity != SeverityNone && !slices.Contains(Severities, in.MinSeverity) {
		return invalid("min_severity", "none, info, warning or critical")
	}
	return nil
}

func subscribed(minSeverity, severity string) bool {
	lo := slices.Index(Severities, minSeverity)
	return lo >= 0 && slices.Index(Severities, severity) >= lo
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func diskParams(p AlertRuleParams, keep *AlertRuleParams) error {
	if p.Threshold <= 0 || p.Threshold >= 100 {
		return invalid("params.threshold", "used percent between 1 and 99")
	}
	keep.Threshold = p.Threshold
	if keep.Target == "" {
		return nil
	}
	if !filepath.IsAbs(keep.Target) {
		return invalid("params.target", "an absolute path")
	}
	keep.Target = filepath.Clean(keep.Target)
	return nil
}
