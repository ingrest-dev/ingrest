package maint

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

var (
	ErrInvalid = errors.New("invalid input")
	ErrBusy    = errors.New("cleanup is already running")

	journalSizeRe = regexp.MustCompile(`^[1-9][0-9]{0,4}[MG]$`)
	dockerSizes   = []string{"5m", "10m", "20m", "50m", "100m", "500m"}
)

const (
	PartImages        = "images"
	PartVolumes       = "volumes"
	PartBuildCache    = "build_cache"
	PartContainers    = "containers"
	PartContainerLogs = "container_logs"
	PartWebLogs       = "web_logs"
	PartJournal       = "journal"
	PartVarLog        = "var_log"
	PartBackups       = "backups"
	PartRecordings    = "recordings"
	PartTrash         = "trash"
	PartPanel         = "panel"
	PartAptCache      = "apt_cache"

	TaskWebLogs       = "web_logs"
	TaskContainerLogs = "container_logs"
	TaskJournal       = "journal"
	TaskDangling      = "dangling"
	TaskBuildCache    = "build_cache"
	TaskStopped       = "stopped_containers"
	TaskRecordings    = "recordings"
	TaskTrash         = "trash"
	TaskAptCache      = "apt_cache"

	RecordingsAge = 30 * 24 * time.Hour
	defaultVacuum = "256M"
)

var Tasks = []string{TaskWebLogs, TaskContainerLogs, TaskJournal, TaskDangling, TaskBuildCache, TaskStopped, TaskRecordings, TaskTrash, TaskAptCache}

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type WebLogSettings struct {
	MaxSizeMB int  `json:"max_size_mb" minimum:"1" maximum:"10240" doc:"Rotate a log when it grows past this size"`
	Keep      int  `json:"keep" minimum:"1" maximum:"1000" doc:"At most this many rotated files per log"`
	KeepMB    int  `json:"keep_mb" minimum:"0" maximum:"102400" doc:"Total size of the rotated files of one log; the oldest go first past it. Compressed files count with their compressed size, so the same space holds far more history. 0 limits only the file count"`
	Daily     bool `json:"daily" doc:"Also rotate every day at midnight server time"`
	Compress  bool `json:"compress" doc:"Gzip rotated files except the newest one"`
}

type ContainerLogSettings struct {
	Driver  string `json:"driver" enum:"json-file,local" doc:"Docker log driver for containers the panel creates"`
	MaxSize string `json:"max_size" enum:"5m,10m,20m,50m,100m,500m"`
	MaxFile int    `json:"max_file" minimum:"1" maximum:"20" doc:"Files kept per container (Docker)"`
}

type JournalSettings struct {
	MaxUse     string `json:"max_use,omitempty" maxLength:"6" example:"1G" doc:"journald SystemMaxUse, e.g. 64M or 2G; empty keeps the system default: 10% of the filesystem, at most 4G"`
	MaxAgeDays int    `json:"max_age_days,omitempty" minimum:"0" maximum:"3650" doc:"journald MaxRetentionSec in days; 0 keeps the system default"`
}

type MaintSettings struct {
	Web        WebLogSettings       `json:"web"`
	Containers ContainerLogSettings `json:"containers"`
	Journal    JournalSettings      `json:"journal"`
}

func DefaultSettings() MaintSettings {
	return MaintSettings{
		Web:        WebLogSettings{MaxSizeMB: 100, Keep: keepFiles, KeepMB: 700, Daily: true, Compress: true},
		Containers: ContainerLogSettings{Driver: "json-file", MaxSize: "10m", MaxFile: 3},
	}
}

type diskTier struct {
	below        int64
	web, keep    int
	logSize      string
	logFiles     int
	journalLimit string
}

var diskTiers = []diskTier{
	{10 << 30, 10, 3, "5m", 2, "64M"},
	{40 << 30, 25, 5, "10m", 3, "128M"},
	{160 << 30, 50, 7, "10m", 3, "256M"},
	{math.MaxInt64, 100, 7, "10m", 3, "512M"},
}

const keepFiles = 365

func minBudget(maxSizeMB int) int { return 2 * maxSizeMB }

func SettingsForDisk(total int64) MaintSettings {
	s := DefaultSettings()
	i := slices.IndexFunc(diskTiers, func(t diskTier) bool { return total < t.below })
	t := diskTiers[max(i, 0)]
	s.Web.MaxSizeMB, s.Web.KeepMB = t.web, t.web*t.keep
	s.Containers.MaxSize, s.Containers.MaxFile = t.logSize, t.logFiles
	s.Journal.MaxUse = t.journalLimit
	return s
}

func (s *MaintSettings) Validate() error {
	if s.Web.MaxSizeMB < 1 || s.Web.MaxSizeMB > 10240 {
		return invalid("web.max_size_mb", "1-10240 MB")
	}
	if s.Web.Keep < 1 || s.Web.Keep > 1000 {
		return invalid("web.keep", "1-1000 files")
	}
	if s.Web.KeepMB < 0 || s.Web.KeepMB > 102400 {
		return invalid("web.keep_mb", "0-102400 MB")
	}
	if s.Web.KeepMB > 0 && s.Web.KeepMB < minBudget(s.Web.MaxSizeMB) {
		return invalid("web.keep_mb", "at least twice the rotation size (%d MB), or 0 for the file count only", minBudget(s.Web.MaxSizeMB))
	}
	if s.Containers.Driver != "json-file" && s.Containers.Driver != "local" {
		return invalid("containers.driver", "json-file or local")
	}
	if !slices.Contains(dockerSizes, s.Containers.MaxSize) {
		return invalid("containers.max_size", "one of 5m, 10m, 20m, 50m, 100m, 500m")
	}
	if s.Containers.MaxFile < 1 || s.Containers.MaxFile > 20 {
		return invalid("containers.max_file", "1-20 files")
	}
	if s.Journal.MaxUse != "" && !journalSizeRe.MatchString(s.Journal.MaxUse) {
		return invalid("journal.max_use", "a size like 512M or 2G")
	}
	if s.Journal.MaxAgeDays < 0 || s.Journal.MaxAgeDays > 3650 {
		return invalid("journal.max_age_days", "0-3650 days")
	}
	return nil
}

type DiskFilesystem struct {
	Mount        string   `json:"mount"`
	Also         []string `json:"also,omitempty" doc:"Other mount points of the same filesystem (bind mounts, subvolumes, datasets of one pool), at most 8"`
	AlsoMore     int      `json:"also_more,omitempty" doc:"Mount points beyond the listed ones"`
	Stale        bool     `json:"stale,omitempty" doc:"The filesystem did not answer in time (a hung network mount); sizes are unknown"`
	Device       string   `json:"device"`
	Fstype       string   `json:"fstype"`
	Total        uint64   `json:"total"`
	Used         uint64   `json:"used"`
	Free         uint64   `json:"free"`
	Parts        []string `json:"parts" doc:"Keys of the parts stored on this filesystem"`
	Days         *float64 `json:"days,omitempty" doc:"Days until full at the growth rate of the last week; 0 when not growing, absent when metrics do not track this filesystem"`
	Uncounted    int64    `json:"uncounted" doc:"Used bytes no part explains: used space minus the parts stored on this filesystem; 0 when stale"`
	UncountedMax bool     `json:"uncounted_max,omitempty" doc:"A part on this filesystem was scanned only partly or failed, so uncounted is an upper bound"`
}

type DiskPart struct {
	Key     string `json:"key" enum:"images,volumes,build_cache,containers,container_logs,web_logs,journal,var_log,backups,recordings,trash,panel,apt_cache"`
	Size    int64  `json:"size" doc:"Bytes on disk"`
	Path    string `json:"path,omitempty" doc:"Directory, when the part is one; open it in the directory breakdown"`
	Partial bool   `json:"partial,omitempty" doc:"The scan stopped early; the size is a lower bound"`
	Error   string `json:"error,omitempty"`
	paths   []string
	sizes   []int64
	devs    []uint64
	engine  bool
}

type DiskEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Dir     bool   `json:"dir"`
	Mount   bool   `json:"mount,omitempty" doc:"Another filesystem, a bind mount or a btrfs subvolume sits here; its size is not counted in this directory"`
	Size    int64  `json:"size"`
	Partial bool   `json:"partial,omitempty"`
	FS      string `json:"fs,omitempty" doc:"Main mount point of the filesystem a mount point belongs to"`
	FSUsed  int64  `json:"fs_used,omitempty" doc:"Used bytes of that filesystem from the mount table, set when this entry is its main mount point"`
}

type DiskDirs struct {
	Path    string      `json:"path"`
	Size    int64       `json:"size"`
	Entries []DiskEntry `json:"entries" doc:"Largest children first; at most 200, files of the directory itself are listed too"`
	Partial bool        `json:"partial" doc:"The scan hit its time limit; sizes are lower bounds"`
	Other   int64       `json:"other" doc:"Bytes of children beyond the listed ones"`
}

type CleanupItem struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type CleanupTask struct {
	Key   string        `json:"key" enum:"web_logs,container_logs,journal,dangling,build_cache,stopped_containers,recordings,trash,apt_cache"`
	Count int           `json:"count"`
	Size  int64         `json:"size" doc:"Bytes expected to be freed"`
	Items []CleanupItem `json:"items" doc:"Largest items, at most 50"`
	Error string        `json:"error,omitempty"`
}

type CleanupResult struct {
	Freed  int64            `json:"freed"`
	Tasks  map[string]int64 `json:"tasks" doc:"Bytes freed per task"`
	Errors []string         `json:"errors"`
}
