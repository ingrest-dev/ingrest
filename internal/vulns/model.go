package vulns

import (
	"errors"
	"time"
)

const (
	KindContainer = "container"
	KindSite      = "site"
	KindImage     = "image"
	KindHost      = "host"

	RoleRuntime = "runtime"
	RoleBuild   = "build"

	StatusOpen    = "open"
	StatusFixed   = "fixed"
	StatusIgnored = "ignored"

	SourceTrivy = "trivy"
	SourceOSV   = "osv"

	JobScan = "vulns.scan"
	lockKey = "vulns"

	stateKey  = "vulns.state"
	fixedKeep = 30 * 24 * time.Hour
)

var (
	ErrNotFound = errors.New("not found")
	ErrBusy     = errors.New("a vulnerability scan is already running")
	ErrNoEngine = errors.New("choose a vulnerability engine first")
	ErrDisabled = errors.New("the vulnerability scanner is turned off")
)

var severities = []string{"critical", "high", "medium", "low", "unknown"}

type VulnSiteRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type VulnCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
	Unknown  int `json:"unknown"`
}

func (c *VulnCounts) add(severity string) {
	switch severity {
	case "critical":
		c.Critical++
	case "high":
		c.High++
	case "medium":
		c.Medium++
	case "low":
		c.Low++
	default:
		c.Unknown++
	}
}

type VulnTarget struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind" enum:"container,site,image,host" doc:"image: a tagged image no running container uses; host: the server itself"`
	Name      string        `json:"name"`
	Runtime   string        `json:"runtime,omitempty"`
	Image     string        `json:"image,omitempty"`
	Kernel    string        `json:"kernel,omitempty" doc:"Host only: the running kernel; empty means it was not checked, for example inside LXC or with a custom kernel"`
	Path      string        `json:"path,omitempty" doc:"Site directory"`
	OS        string        `json:"os,omitempty" doc:"Distribution found in the container"`
	Sites     []VulnSiteRef `json:"sites"`
	Packages  int64         `json:"packages"`
	Error     string        `json:"error,omitempty"`
	Gone      bool          `json:"gone" doc:"No longer present; open findings stay until the next pruning"`
	Exposed   bool          `json:"exposed" doc:"Reachable from outside: a public site, host networking or ports published beyond loopback"`
	ScannedAt *time.Time    `json:"scanned_at,omitempty"`
	Open      VulnCounts    `json:"open" doc:"Open findings by severity"`
}

type VulnIntel struct {
	KEV            bool       `json:"kev" doc:"Listed in the CISA Known Exploited Vulnerabilities catalog"`
	KEVAdded       *time.Time `json:"kev_added,omitempty"`
	KEVRansomware  bool       `json:"kev_ransomware,omitempty"`
	EPSS           float64    `json:"epss" doc:"Probability of exploitation in the next 30 days (0-1)"`
	EPSSPercentile float64    `json:"epss_percentile"`
}

type VulnAffected struct {
	FindingID    string        `json:"finding_id"`
	TargetID     string        `json:"target_id"`
	TargetName   string        `json:"target_name"`
	TargetKind   string        `json:"target_kind" enum:"container,site,image,host"`
	Sites        []VulnSiteRef `json:"sites"`
	Pkg          string        `json:"pkg"`
	Version      string        `json:"version"`
	PkgPath      string        `json:"pkg_path,omitempty"`
	Ecosystem    string        `json:"ecosystem"`
	Class        string        `json:"class" enum:"os-pkgs,lang-pkgs"`
	Role         string        `json:"role" enum:"runtime,build"`
	Dev          bool          `json:"dev" doc:"Development dependency in the lock file"`
	Direct       bool          `json:"direct"`
	FixedVersion string        `json:"fixed_version,omitempty"`
	Status       string        `json:"status" enum:"open,fixed,ignored"`
	FirstSeen    time.Time     `json:"first_seen"`
	LastSeen     time.Time     `json:"last_seen"`
}

type VulnAdvisory struct {
	ID          string         `json:"id" doc:"CVE or advisory id"`
	Source      string         `json:"source" enum:"trivy,osv"`
	Severity    string         `json:"severity" enum:"critical,high,medium,low,unknown"`
	CVSS        float64        `json:"cvss,omitempty"`
	CVSSVector  string         `json:"cvss_vector,omitempty"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	URL         string         `json:"url,omitempty"`
	Published   *time.Time     `json:"published,omitempty"`
	FirstSeen   time.Time      `json:"first_seen"`
	Intel       VulnIntel      `json:"intel"`
	Runtime     bool           `json:"runtime" doc:"At least one open finding is a runtime, non-dev dependency of a running container or a site"`
	Fixable     bool           `json:"fixable" doc:"Every open finding has a fixed version"`
	Affected    []VulnAffected `json:"affected"`
}

type VulnSummary struct {
	Advisories int                `json:"advisories" doc:"Open advisories"`
	Open       VulnCounts         `json:"open" doc:"Open advisories by severity"`
	Fixable    int                `json:"fixable" doc:"Advisories with a fixed version for every open finding"`
	Runtime    int                `json:"runtime" doc:"Advisories with a runtime, non-dev finding of a running container or a site"`
	KEV        int                `json:"kev" doc:"Advisories in the CISA Known Exploited Vulnerabilities catalog"`
	Targets    []VulnTargetCounts `json:"targets" doc:"Open advisories per target, most severe first"`
	Packages   []VulnPackageCount `json:"packages" doc:"Top 10 packages by open advisories"`
	State      string             `json:"state" required:"false" enum:"unset,disabled,ready" doc:"unset: no engine is chosen and nothing was ever scanned; disabled: the scanner is off, counts are from its last scan; ready: scans run"`
	Note       string             `json:"note,omitempty" doc:"Why the counts may not mean the server is clean"`
}

type VulnTargetCounts struct {
	ID   string     `json:"id"`
	Name string     `json:"name"`
	Kind string     `json:"kind" enum:"container,site,image,host"`
	Open VulnCounts `json:"open"`
}

type VulnPackageCount struct {
	Pkg        string `json:"pkg"`
	Advisories int    `json:"advisories"`
	Fixable    int    `json:"fixable" doc:"Advisories with a fixed version of this package"`
	Targets    int    `json:"targets"`
}

type VulnStatus struct {
	Engine       string       `json:"engine,omitempty" enum:"trivy,osv" doc:"Empty until chosen"`
	Disabled     bool         `json:"disabled,omitempty" doc:"The scanner is turned off"`
	TrivyVersion string       `json:"trivy_version"`
	DBUpdatedAt  *time.Time   `json:"db_updated_at,omitempty"`
	IntelAt      *time.Time   `json:"intel_at,omitempty" doc:"Last KEV and EPSS download"`
	LastScan     *time.Time   `json:"last_scan,omitempty"`
	LastError    string       `json:"last_error,omitempty"`
	Duration     float64      `json:"duration,omitempty" doc:"Seconds of the last scan"`
	Running      bool         `json:"running"`
	JobID        string       `json:"job_id,omitempty"`
	Targets      []VulnTarget `json:"targets"`
	Open         VulnCounts   `json:"open" doc:"Open advisories by severity"`
	OpenRuntime  VulnCounts   `json:"open_runtime" doc:"Open advisories with a runtime, non-dev finding"`
	KEV          int          `json:"kev" doc:"Open advisories listed in KEV"`
	State        string       `json:"state" required:"false" enum:"unset,disabled,ready" doc:"unset: no engine is chosen and nothing was ever scanned; disabled: the scanner is off, counts are from its last scan; ready: scans run"`
	Note         string       `json:"note,omitempty" doc:"Why the counts may not mean the server is clean"`
}

type scanState struct {
	LastScan    *time.Time      `json:"last_scan,omitempty"`
	LastFull    *time.Time      `json:"last_full,omitempty"`
	DBUpdatedAt time.Time       `json:"db_updated_at"`
	DBDigest    string          `json:"db_digest,omitempty"`
	DBCheck     VulnSourceCheck `json:"db_check"`
	OSVCheck    VulnSourceCheck `json:"osv_check"`
	LastError   string          `json:"last_error,omitempty"`
	Duration    float64         `json:"duration,omitempty"`
	StaleSince  *time.Time      `json:"stale_since,omitempty"`
}
