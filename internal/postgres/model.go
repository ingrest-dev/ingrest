package postgres

import (
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrManaged   = errors.New("only available for managed instances")
	ErrExternal  = errors.New("only available for external instances")
	ErrBusy      = errors.New("the database is in use")
	ErrJobActive = errors.New("another job is running for this instance")
	ErrNoRuntime = errors.New("managed instances need Docker")
	ErrMissing   = errors.New("does not exist")
	ErrStopped   = errors.New("the instance is stopped: start it first")

	instanceRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	identRe    = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	settingRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]{0,62}$`)
)

const (
	KindManaged  = "managed"
	KindExternal = "external"
	labelSystem  = "dev.ingrest.system"
	labelComp    = "dev.ingrest.component"
	labelPG      = "dev.ingrest.postgres"
	labelSpec    = "dev.ingrest.postgres.spec"
	specVersion  = "4"
	JobCreate    = "postgres.create"
	JobDelete    = "postgres.delete"
	JobAction    = "postgres.action"
	JobUpgrade   = "postgres.upgrade"
	JobDump      = "postgres.dump"
	JobRestore   = "postgres.restore"
	JobDrop      = "postgres.drop"
	dropKeep     = 30 * 24 * time.Hour
)

var Images = map[int]string{
	18: "docker.io/library/postgres:18.7-alpine3.25@sha256:5a7b763f3942d5a6fb42d1d966db8b86de69dfb6ebe7a95670231bc110622a9d",
	19: "docker.io/library/postgres:19.0-alpine3.25@sha256:c11abae8b93955fd349fc6aa13cb13b950b8dd7a9317ed11d48f87446a2e641b",
}

var Extensions = []string{"pg_trgm", "uuid-ossp", "citext", "pg_stat_statements", "pgcrypto", "hstore", "btree_gin", "btree_gist", "unaccent", "fuzzystrmatch", "tablefunc", "ltree", "intarray", "pg_buffercache"}

func CurrentImage(major int) (string, bool) {
	floor, ok := Images[major]
	if !ok {
		return "", false
	}
	return components.Image("postgres-"+strconv.Itoa(major), floor), true
}

func DefaultMajor() int {
	return slices.Max(Majors())
}

func Majors() []int {
	out := make([]int, 0, len(Images))
	for m := range Images {
		out = append(out, m)
	}
	slices.Sort(out)
	return out
}

func ImageLabel(image string) string {
	v := ImageVersion(image)
	if d := components.Digest(image); len(d) >= 8 && v != "" {
		return v + " · " + d[:8]
	}
	return v
}

func ImageVersion(image string) string {
	_, rest, ok := strings.Cut(image, ":")
	if !ok {
		return ""
	}
	tag, _, _ := strings.Cut(rest, "@")
	v, _, _ := strings.Cut(tag, "-")
	return v
}

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

type PgInstance struct {
	ID                 string         `json:"id"`
	Name               string         `json:"name"`
	Kind               string         `json:"kind" enum:"managed,external"`
	Major              int            `json:"major" doc:"Major version; 0 when an external server was never reached"`
	Version            string         `json:"version,omitempty" doc:"Server version reported by PostgreSQL"`
	Image              string         `json:"image,omitempty"`
	Runtime            string         `json:"runtime,omitempty" enum:"docker,"`
	Container          string         `json:"container,omitempty"`
	Network            string         `json:"network,omitempty" doc:"Bridge network apps join to reach the server by container name"`
	Host               string         `json:"host"`
	Port               int            `json:"port"`
	User               string         `json:"user"`
	SSLMode            string         `json:"sslmode"`
	DBName             string         `json:"dbname"`
	State              string         `json:"state" enum:"running,stopped,missing,unreachable,unknown"`
	Error              string         `json:"error,omitempty"`
	Upgrade            string         `json:"upgrade,omitempty" doc:"Newer minor version available for a managed instance"`
	AuthFailed         bool           `json:"auth_failed,omitempty" doc:"The server rejects the stored admin password"`
	Recreate           bool           `json:"recreate,omitempty" doc:"The container was created with older settings; the upgrade action recreates it on the same image"`
	Majors             []int          `json:"majors,omitempty" doc:"Newer major versions a managed instance can be upgraded to"`
	Previous           *PgPrevious    `json:"previous,omitempty" doc:"Data kept from before the last major upgrade"`
	Interrupted        string         `json:"interrupted,omitempty" doc:"Operation that was cut short and is being undone; recreating or starting the instance finishes that first"`
	InterruptedVolumes []string       `json:"interrupted_volumes,omitempty" doc:"Volumes holding data of the interrupted operation"`
	Pending            []string       `json:"pending_restart,omitempty" doc:"Changed settings that wait for a server restart"`
	Size               int64          `json:"size" doc:"Bytes of all databases"`
	Connections        int            `json:"connections"`
	MaxConn            int            `json:"max_connections"`
	CacheHit           float64        `json:"cache_hit" doc:"Buffer cache hit ratio, 0-1"`
	Databases          int            `json:"databases"`
	StartedAt          *time.Time     `json:"started_at,omitempty"`
	CreatedAt          time.Time      `json:"created_at"`
	Standby            *PgStandbyInfo `json:"standby,omitempty" doc:"Set when the instance is a standby of a primary on another server"`
	Replicas           int            `json:"replicas,omitempty" doc:"Standbys registered on this primary"`
	UnfencedAt         *time.Time     `json:"unfenced_at,omitempty" doc:"When someone last let the instance start again after a fence"`
	Fenced             *PgFence       `json:"fenced,omitempty" doc:"Set when the instance was stopped for good because a standby took over; it does not start until unfenced"`
	Components         *PgComponents  `json:"components,omitempty" doc:"State of PITR and the pooler of a managed instance"`
}

type PgComponents struct {
	Pitr      string `json:"pitr" enum:"off,on,failing" doc:"failing: the last PITR check found a problem"`
	PitrError string `json:"pitr_error,omitempty" doc:"Problem found by the last PITR check"`
	Pooler    string `json:"pooler" enum:"off,running,stopped,missing,unknown"`
}

type PgCreateInput struct {
	Name    string `json:"name" minLength:"1" maxLength:"31" pattern:"^[a-z][a-z0-9-]*$" patternDescription:"lowercase letters, digits and dashes, starting with a letter" doc:"Lowercase letters, digits and dashes; the container is ingrest-pg-<name>"`
	Major   int    `json:"major,omitempty" doc:"Major version; default is the newest supported one"`
	Port    int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Port published on 127.0.0.1; 0 picks a free one from 5432"`
	Runtime string `json:"runtime,omitempty" enum:"docker," doc:"Default: Docker when available"`
}

type PgConnectInput struct {
	Name     string  `json:"name" minLength:"1" maxLength:"31" pattern:"^[a-z][a-z0-9-]*$" patternDescription:"lowercase letters, digits and dashes, starting with a letter"`
	Host     string  `json:"host" minLength:"1" maxLength:"253"`
	Port     int     `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Default 5432"`
	User     string  `json:"user" minLength:"1" maxLength:"63"`
	Password *string `json:"password,omitempty" maxLength:"1024" doc:"Omit on update to keep the stored password"`
	SSLMode  string  `json:"sslmode,omitempty" enum:"disable,allow,prefer,require,verify-ca,verify-full," doc:"Default prefer"`
	DBName   string  `json:"dbname,omitempty" maxLength:"63" doc:"Maintenance database; default postgres"`
}

type PgDatabase struct {
	Name       string     `json:"name"`
	Owner      string     `json:"owner"`
	Size       int64      `json:"size"`
	Conns      int        `json:"connections"`
	ConnLimit  int        `json:"connection_limit" doc:"-1 means no limit"`
	Encoding   string     `json:"encoding"`
	Collate    string     `json:"collate"`
	Extensions []string   `json:"extensions"`
	System     bool       `json:"system" doc:"The maintenance database"`
	LastDump   *time.Time `json:"last_dump,omitempty"`
	DumpStatus string     `json:"dump_status,omitempty"`
}

type PgDatabaseInput struct {
	Name       string   `json:"name" minLength:"1" maxLength:"63"`
	Owner      string   `json:"owner,omitempty" maxLength:"63" doc:"Existing role; empty creates a role named like the database"`
	Extensions []string `json:"extensions,omitempty" maxItems:"32"`
	ConnLimit  *int     `json:"connection_limit,omitempty" minimum:"-1" maximum:"10000" doc:"-1 or omitted: no limit; 0 blocks connections"`
}

type PgCredentials struct {
	Database string `json:"database"`
	Role     string `json:"role"`
	Warning  string `json:"warning,omitempty" doc:"The object was created but a later step failed"`
	Password string `json:"password,omitempty" doc:"Shown once for a new role"`
}

type PgRole struct {
	Name      string     `json:"name"`
	Superuser bool       `json:"superuser"`
	Login     bool       `json:"login"`
	CreateDB  bool       `json:"createdb"`
	CreateRol bool       `json:"createrole"`
	Repl      bool       `json:"replication"`
	ConnLimit int        `json:"connection_limit"`
	Connects  []string   `json:"connects" doc:"Databases the role was granted CONNECT on, apart from its own"`
	MemberOf  []string   `json:"member_of"`
	Owns      []string   `json:"owns" doc:"Databases owned by the role"`
	Managed   bool       `json:"managed" doc:"The panel stores the password"`
	RotatedAt *time.Time `json:"rotated_at,omitempty"`
	ValidTo   *time.Time `json:"valid_until,omitempty"`
}

type PgRoleInput struct {
	Name      string   `json:"name" minLength:"1" maxLength:"63"`
	Login     *bool    `json:"login,omitempty" doc:"Default true"`
	CreateDB  bool     `json:"createdb,omitempty"`
	ConnLimit *int     `json:"connection_limit,omitempty" minimum:"-1" maximum:"10000" doc:"-1 or omitted: no limit; 0 blocks connections"`
	ReadOnly  []string `json:"read_only,omitempty" maxItems:"32" doc:"Databases where the role gets read access to existing and future tables in schema public"`
}

type PgRoleUpdate struct {
	Login     bool `json:"login"`
	CreateDB  bool `json:"createdb"`
	ConnLimit int  `json:"connection_limit" minimum:"-1" maximum:"10000" doc:"-1: no limit; 0 blocks connections"`
}

type PgExtension struct {
	Name      string `json:"name"`
	Default   string `json:"default_version"`
	Installed string `json:"installed_version,omitempty"`
	Comment   string `json:"comment,omitempty"`
}

type PgActivity struct {
	PID      int        `json:"pid"`
	Database string     `json:"database"`
	User     string     `json:"user"`
	App      string     `json:"application,omitempty"`
	Client   string     `json:"client,omitempty"`
	State    string     `json:"state"`
	Wait     string     `json:"wait,omitempty"`
	Started  *time.Time `json:"query_start,omitempty"`
	Duration float64    `json:"duration" doc:"Seconds since the query or transaction started"`
	Pooled   bool       `json:"pooled,omitempty" doc:"A server connection of the pooler: cancelling or terminating it hits whichever client uses it at the moment"`
}

type PgSetting struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Current     string `json:"current"`
	Unit        string `json:"unit,omitempty"`
	Recommended string `json:"recommended,omitempty"`
	Differs     bool   `json:"differs"`
	Restart     bool   `json:"restart" doc:"Changing it needs a server restart"`
	Pending     bool   `json:"pending_restart"`
}

type PgDump struct {
	ID         string     `json:"id"`
	Database   string     `json:"database"`
	Format     string     `json:"format" enum:"custom,plain"`
	File       string     `json:"file"`
	Size       int64      `json:"size"`
	Status     string     `json:"status" enum:"running,succeeded,failed"`
	Reason     string     `json:"reason,omitempty" enum:"manual,drop,restore,"`
	JobID      string     `json:"job_id,omitempty"`
	Actor      string     `json:"actor,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

func validName(name string) error {
	if !instanceRe.MatchString(name) {
		return invalid("name", "lowercase letters, digits and dashes, starting with a letter")
	}
	return nil
}

func validIdent(field, name string) error {
	if !identRe.MatchString(name) {
		return invalid(field, "lowercase letters, digits and _, starting with a letter or _")
	}
	if strings.HasPrefix(name, "pg_") {
		return invalid(field, "names starting with pg_ are reserved")
	}
	if strings.HasPrefix(name, replRolePrefix) {
		return invalid(field, "names starting with %s are reserved for replicas", replRolePrefix)
	}
	return nil
}

func ValidDatabaseName(name string) error { return validDBName("database", name) }

func validDBName(field, name string) error {
	if err := validIdent(field, name); err != nil {
		return err
	}
	if strings.HasPrefix(name, restoreTmpPrefix) || strings.HasPrefix(name, restoreOldPrefix) {
		return invalid(field, "names starting with %s or %s are reserved for restores", restoreTmpPrefix, restoreOldPrefix)
	}
	return nil
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

func validHost(field, host string) error {
	if net.ParseIP(host) != nil {
		return nil
	}
	if len(host) > 253 || !hostRe.MatchString(host) {
		return invalid(field, "enter a host name or IP address")
	}
	return nil
}

func ContainerName(name string) string { return "ingrest-pg-" + name }
