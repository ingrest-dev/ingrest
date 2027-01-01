package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/lazyre"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInUse    = errors.New("the storage is used by backup sets or PostgreSQL PITR")
	ErrBusy     = errors.New("a run of this set is already in progress")
	ErrDamaged  = errors.New("the snapshot is damaged")

	ErrSafetyKey = errors.New("the safety repository exists but the panel has no password for it; put the password back from an exported key file, or move the repository directory away")

	nameRe     = lazyre.New(`^[\p{L}\p{N}][\p{L}\p{N} ._:()/+-]{0,63}$`)
	hostRe     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	userRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	bucketRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/[A-Za-z0-9._/-]*)?$`)
	volumeRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	identRe    = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	snapshotRe = regexp.MustCompile(`^([0-9a-f]{8,64}|latest)$`)
)

const (
	KindLocal  = "local"
	KindS3     = "s3"
	KindSFTP   = "sftp"
	KindREST   = "rest"
	KindRclone = "rclone"
	KindDevice = "device"

	SourcePG     = "pg"
	SourceVolume = "volume"
	SourcePath   = "path"
	SourcePanel  = "panel"

	FormatRestic  = "restic"
	FormatArchive = "archive"

	JobBackup  = "backups.run"
	JobCheck   = "backups.check"
	JobTest    = "backups.test"
	JobRestore = "backups.restore"

	checkEvery = 7 * 24 * time.Hour
	testEvery  = 30 * 24 * time.Hour
	keepRuns   = 200
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

const sftpPort = 22

func (c storageConfig) sshPort() int {
	if c.Port == 0 {
		return sftpPort
	}
	return c.Port
}

type storageConfig struct {
	Provider  string            `json:"provider,omitempty"`
	Backend   string            `json:"backend,omitempty"`
	Options   map[string]string `json:"options,omitempty"`
	Encrypt   bool              `json:"encrypt,omitempty"`
	Path      string            `json:"path,omitempty"`
	Endpoint  string            `json:"endpoint,omitempty"`
	Bucket    string            `json:"bucket,omitempty"`
	Region    string            `json:"region,omitempty"`
	VHost     bool              `json:"virtual_host,omitempty"`
	Host      string            `json:"host,omitempty"`
	Port      int               `json:"port,omitempty"`
	User      string            `json:"user,omitempty"`
	Protected bool              `json:"protected,omitempty"`
	Platform  string            `json:"platform,omitempty"`
	KeyHash   string            `json:"key_hash,omitempty"`
}

type storageSecret struct {
	AccessKey  string            `json:"access_key,omitempty"`
	SecretKey  string            `json:"secret_key,omitempty"`
	Password   string            `json:"password,omitempty"`
	PrivateKey string            `json:"private_key,omitempty"`
	Options    map[string]string `json:"options,omitempty"`
	CryptPass  string            `json:"crypt_pass,omitempty"`
	CryptSalt  string            `json:"crypt_salt,omitempty"`
}

func (s storageSecret) isZero() bool {
	return s.AccessKey == "" && s.SecretKey == "" && s.Password == "" && s.PrivateKey == "" && len(s.Options) == 0 && s.CryptPass == "" && s.CryptSalt == ""
}

type BackupStorage struct {
	ID            string                   `json:"id"`
	Name          string                   `json:"name"`
	Kind          string                   `json:"kind" enum:"local,s3,sftp,rest,rclone,device" doc:"device: a computer with Ingrest Desktop, made by the app"`
	Provider      string                   `json:"provider" doc:"Provider id from GET /backups/providers"`
	Backend       string                   `json:"backend,omitempty" doc:"rclone: backend type"`
	Options       map[string]string        `json:"options,omitempty" doc:"rclone: options without secrets"`
	SecretOptions []string                 `json:"secret_options,omitempty" doc:"rclone: names of the stored secret options"`
	Encrypt       bool                     `json:"encrypt,omitempty" doc:"rclone: archive sets are encrypted with rclone crypt"`
	Path          string                   `json:"path,omitempty"`
	Endpoint      string                   `json:"endpoint,omitempty"`
	Bucket        string                   `json:"bucket,omitempty"`
	Region        string                   `json:"region,omitempty"`
	VirtualHost   bool                     `json:"virtual_host,omitempty" doc:"s3: the bucket goes into the host name (virtual-hosted style)"`
	Host          string                   `json:"host,omitempty"`
	Port          int                      `json:"port,omitempty"`
	User          string                   `json:"user,omitempty"`
	AccessKey     string                   `json:"access_key,omitempty" doc:"Shown masked"`
	HasSecret     bool                     `json:"has_secret"`
	PublicKey     string                   `json:"public_key,omitempty" doc:"SFTP: public key the panel generated, add it to authorized_keys"`
	URL           string                   `json:"url" doc:"Display form of the location"`
	Features      BackupStorageFeatures    `json:"features"`
	Size          int64                    `json:"size" doc:"Bytes stored by panel repositories after deduplication"`
	RawSize       int64                    `json:"raw_size" doc:"Bytes of the latest snapshots before deduplication"`
	Sets          int                      `json:"sets"`
	Free          *int64                   `json:"free,omitempty" doc:"Local storages: free bytes on the filesystem"`
	Total         *int64                   `json:"total,omitempty"`
	SameDisk      bool                     `json:"same_disk,omitempty" doc:"Local storage on the filesystem of the panel data"`
	Quota         *BackupStorageQuota      `json:"quota,omitempty" doc:"rclone storages whose provider reports it: account space at the last check or backup"`
	Auth          *BackupStorageAuth       `json:"auth,omitempty" doc:"Sign-in problem of an OAuth or login storage: the token was refused or expired"`
	CheckedAt     *time.Time               `json:"checked_at,omitempty"`
	CheckError    string                   `json:"check_error,omitempty"`
	Protected     bool                     `json:"protected" doc:"Protected mode: the bucket keeps history the server's key cannot destroy"`
	Protection    *BackupStorageProtection `json:"protection,omitempty" doc:"Protected storages: result of the last protection check"`
	Device        *BackupDeviceState       `json:"device,omitempty" doc:"device: state of the computer"`
	CreatedAt     time.Time                `json:"created_at"`
}

type BackupStorageQuota struct {
	Used      *int64    `json:"used,omitempty" doc:"Bytes used on the account, by anything"`
	Free      *int64    `json:"free,omitempty"`
	Total     *int64    `json:"total,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

type storageStatus struct {
	UsedAt     *time.Time               `json:"used_at,omitempty"`
	Auth       *BackupStorageAuth       `json:"auth,omitempty"`
	Quota      *BackupStorageQuota      `json:"quota,omitempty"`
	Stages     map[string]WalStageState `json:"stages,omitempty"`
	Protection *BackupStorageProtection `json:"protection,omitempty"`
}

type BackupStorageFeatures struct {
	Restic     bool `json:"restic" doc:"Restic format sets"`
	Archive    bool `json:"archive" doc:"Archive format sets"`
	Pitr       bool `json:"pitr" doc:"PostgreSQL PITR through WAL-G"`
	FreeSpace  bool `json:"free_space" doc:"Free and total bytes are reported"`
	Protection bool `json:"protection" doc:"The storage can be protected: the server's key cannot destroy history"`
}

func storageFeatures(kind string) BackupStorageFeatures {
	native := kind == KindLocal || kind == KindS3 || kind == KindSFTP
	return BackupStorageFeatures{
		Restic:     kind != KindDevice,
		Archive:    native || kind == KindRclone,
		Pitr:       native || kind == KindRclone,
		FreeSpace:  kind == KindLocal,
		Protection: kind == KindS3,
	}
}

type BackupStorageInput struct {
	Name          string            `json:"name" minLength:"1" maxLength:"64"`
	Kind          string            `json:"kind" enum:"local,s3,sftp,rest,rclone"`
	Provider      string            `json:"provider,omitempty" maxLength:"64" doc:"Provider id from GET /backups/providers; required for rclone, set at creation"`
	Options       map[string]string `json:"options,omitempty" maxProperties:"32" doc:"rclone: provider fields without secrets"`
	SecretOptions map[string]string `json:"secret_options,omitempty" maxProperties:"16" doc:"rclone: secret provider fields; an omitted name keeps the stored value, an empty value removes it"`
	Encrypt       *bool             `json:"encrypt,omitempty" doc:"rclone: encrypt archive sets with rclone crypt; set at creation, default from the provider"`
	Path          string            `json:"path,omitempty" maxLength:"1024" doc:"local: directory; sftp: remote directory; rest: path below the server URL; rclone: path on the remote (bucket/prefix, share/folder, folder)"`
	Endpoint      string            `json:"endpoint,omitempty" maxLength:"512" doc:"s3: https URL of the endpoint; rest: server URL"`
	Bucket        string            `json:"bucket,omitempty" maxLength:"512" doc:"s3: bucket with an optional prefix, bucket/prefix"`
	Region        string            `json:"region,omitempty" maxLength:"64"`
	VirtualHost   *bool             `json:"virtual_host,omitempty" doc:"s3: put the bucket into the host name (virtual-hosted style), needed by some S3-compatible providers; omit on update to keep"`
	Host          string            `json:"host,omitempty" maxLength:"253"`
	Port          int               `json:"port,omitempty" minimum:"0" maximum:"65535"`
	User          string            `json:"user,omitempty" maxLength:"64"`
	AccessKey     *string           `json:"access_key,omitempty" maxLength:"256" doc:"Omit on update to keep the stored value"`
	SecretKey     *string           `json:"secret_key,omitempty" maxLength:"1024"`
	Password      *string           `json:"password,omitempty" maxLength:"1024" doc:"rest: HTTP basic auth password"`
	PrivateKey    *string           `json:"private_key,omitempty" maxLength:"16384" doc:"sftp: private key in OpenSSH format; empty generates an ed25519 key"`
	Protected     *bool             `json:"protected,omitempty" doc:"s3: protected mode, the bucket must keep history the key cannot destroy (checked on test, check, save and after a backup at most once a day); omit on update to keep"`
	Connect       string            `json:"connect,omitempty" maxLength:"64" doc:"rclone OAuth and login providers: session of a finished POST /backups/storages/connect; needed on create and when the account changes"`
}

type BackupSource struct {
	Kind     string `json:"kind" enum:"pg,volume,path,panel"`
	Instance string `json:"instance,omitempty" doc:"pg: PostgreSQL instance id"`
	Database string `json:"database,omitempty" doc:"pg: database name"`
	Runtime  string `json:"runtime,omitempty" enum:"docker," doc:"volume: runtime"`
	Volume   string `json:"volume,omitempty" doc:"volume: name"`
	Pause    bool   `json:"pause,omitempty" doc:"volume: pause containers using it while the snapshot is taken"`
	Path     string `json:"path,omitempty" doc:"path: absolute host path"`
	Optional bool   `json:"optional,omitempty" doc:"volume, path: a missing source is only a warning; without it the run is partial and retention is skipped"`
}

type BackupKeep struct {
	Hourly  int `json:"hourly" required:"false" minimum:"0" maximum:"1000"`
	Daily   int `json:"daily" required:"false" minimum:"0" maximum:"1000"`
	Weekly  int `json:"weekly" required:"false" minimum:"0" maximum:"1000"`
	Monthly int `json:"monthly" required:"false" minimum:"0" maximum:"1000"`
	Yearly  int `json:"yearly" required:"false" minimum:"0" maximum:"100"`
}

func (k BackupKeep) fill(in *BackupKeep, omitted []string) {
	for _, f := range omitted {
		switch f {
		case "hourly":
			in.Hourly = k.Hourly
		case "daily":
			in.Daily = k.Daily
		case "weekly":
			in.Weekly = k.Weekly
		case "monthly":
			in.Monthly = k.Monthly
		case "yearly":
			in.Yearly = k.Yearly
		}
	}
}

func omittedKeep(raw []byte) []string {
	var body struct {
		Spec struct {
			Keep map[string]json.RawMessage `json:"keep"`
		} `json:"spec"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	var out []string
	for _, f := range []string{"hourly", "daily", "weekly", "monthly", "yearly"} {
		if _, ok := body.Spec.Keep[f]; !ok {
			out = append(out, f)
		}
	}
	return out
}

type BackupSetSpec struct {
	Format      string         `json:"format,omitempty" enum:"restic,archive" doc:"restic (default): deduplicated, encrypted restic repositories. archive: a full copy per run as plain files, tar.zst per folder or volume and .sql.zst per database, readable without restic; local, S3 and SFTP storages. Set at creation"`
	Sources     []BackupSource `json:"sources" maxItems:"100"`
	Storages    []string       `json:"storages" maxItems:"8" doc:"Storage ids; each gets its own restic repository or archive folder"`
	Schedule    string         `json:"schedule" maxLength:"128" doc:"Five cron fields or @hourly/@daily/@weekly in the server time zone"`
	Keep        BackupKeep     `json:"keep" doc:"Omitted periods are 0 on create and keep their stored values on update"`
	Excludes    []string       `json:"excludes,omitempty" maxItems:"64" doc:"Exclude patterns: a pattern without / matches a file or folder name at any depth, one with / matches the whole path; * and ? as in shell globs"`
	PreCommand  string         `json:"pre_command,omitempty" maxLength:"4096" doc:"Shell command run before the snapshot; a failure aborts the run"`
	PostCommand string         `json:"post_command,omitempty" maxLength:"4096" doc:"Shell command run after the snapshot, also after failures"`
	Check       bool           `json:"check" doc:"Weekly restic check reading 5% of the data"`
	TestRestore bool           `json:"test_restore" doc:"Monthly restore of the latest snapshot into a temporary directory"`
	Notify      bool           `json:"notify" doc:"Alert on failures (alerts step)"`
}

type BackupSetInput struct {
	Name    string        `json:"name" minLength:"1" maxLength:"64"`
	Enabled *bool         `json:"enabled,omitempty"`
	Spec    BackupSetSpec `json:"spec"`
	keepOld []string
}

type BackupRepo struct {
	StorageID        string     `json:"storage_id"`
	StorageName      string     `json:"storage_name"`
	StorageKind      string     `json:"storage_kind"`
	History          bool       `json:"history,omitempty" doc:"The storage keeps earlier versions: snapshots can be read as of a past time (at)"`
	Snapshots        int        `json:"snapshots"`
	Size             int64      `json:"size"`
	RawSize          int64      `json:"raw_size"`
	CheckedAt        *time.Time `json:"checked_at,omitempty"`
	CheckError       string     `json:"check_error,omitempty"`
	VerifiedSnapshot string     `json:"verified_snapshot,omitempty"`
	VerifiedAt       *time.Time `json:"verified_at,omitempty"`
}

type BackupSet struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Enabled   bool          `json:"enabled"`
	Spec      BackupSetSpec `json:"spec"`
	NextRun   *time.Time    `json:"next_run,omitempty" doc:"Empty while backups are paused after a panel restore"`
	LastRun   *BackupRun    `json:"last_run,omitempty"`
	Running   *BackupRun    `json:"running,omitempty"`
	Repos     []BackupRepo  `json:"repos"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

type BackupRun struct {
	ID         string                `json:"id"`
	SetID      string                `json:"set_id"`
	Kind       string                `json:"kind" enum:"backup,check,test,restore"`
	Trigger    string                `json:"trigger" enum:"schedule,manual"`
	Actor      string                `json:"actor,omitempty"`
	Status     string                `json:"status" enum:"running,succeeded,partial,failed"`
	JobID      string                `json:"job_id,omitempty"`
	Snapshot   string                `json:"snapshot,omitempty"`
	Added      int64                 `json:"added" doc:"Bytes added to the repository"`
	Total      int64                 `json:"total" doc:"Bytes processed"`
	Files      int64                 `json:"files"`
	Warnings   []string              `json:"warnings"`
	Error      string                `json:"error,omitempty"`
	Reason     string                `json:"reason,omitempty" enum:"canceled,device_offline,device_full" doc:"Why the run stopped, when it is one of the known cases"`
	StartedAt  time.Time             `json:"started_at"`
	FinishedAt *time.Time            `json:"finished_at,omitempty"`
	Duration   float64               `json:"duration" doc:"Seconds"`
	Restore    *BackupRestoreDetails `json:"restore,omitempty" doc:"Restore runs: what was asked and what each item became"`
}

type BackupSnapshot struct {
	ID        string    `json:"id"`
	ShortID   string    `json:"short_id"`
	Time      time.Time `json:"time"`
	StorageID string    `json:"storage_id"`
	Tags      []string  `json:"tags"`
	Paths     []string  `json:"paths"`
	Added     int64     `json:"added"`
	Total     int64     `json:"total"`
	Files     int64     `json:"files"`
	Verified  bool      `json:"verified"`
}

type BackupItem struct {
	Key    string   `json:"key" doc:"Identifier used in restore requests"`
	Kind   string   `json:"kind" enum:"pg,volume,path,panel"`
	Label  string   `json:"label"`
	Paths  []string `json:"paths"`
	File   string   `json:"file,omitempty" doc:"Archive sets: file of the item in the snapshot folder"`
	Size   int64    `json:"size,omitempty" doc:"Archive sets: bytes of the file"`
	SHA256 string   `json:"sha256,omitempty" doc:"Archive sets: SHA-256 of the file"`

	Outside bool `json:"outside,omitempty" doc:"Archive sets: not a source of the set now"`

	chunk int
	sums  []byte
}

type manifest struct {
	Set     string         `json:"set"`
	Created time.Time      `json:"created"`
	Items   []BackupItem   `json:"items"`
	Sources []BackupSource `json:"sources"`

	SetID     string             `json:"set_id,omitempty"`
	Snapshot  string             `json:"snapshot,omitempty"`
	Digests   *manifestDigests   `json:"digests,omitempty"`
	Signature *manifestSignature `json:"signature,omitempty"`

	unsigned bool
}

const panelLabel = "Ingrest"

var errNoSource = errors.New("source not found in the manifest")

func (m *manifest) check() error {
	for i, it := range m.Items {
		if err := it.check(); err != nil {
			return fmt.Errorf("%w: manifest: item %d (%q): %w", ErrDamaged, i, it.Key, err)
		}
	}
	return nil
}

func (it BackupItem) check() error {
	kind, _, _ := strings.Cut(it.Key, ":")
	if kind != it.Kind {
		return errors.New("its kind does not match its key")
	}
	if len(it.Paths) == 0 || it.Kind != SourcePanel && len(it.Paths) != 1 {
		return errors.New("wrong number of paths")
	}
	for _, p := range it.Paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
			return fmt.Errorf("path %q is not a clean absolute path", p)
		}
	}
	if it.Kind == SourcePath && it.Key != "path:"+it.Paths[0] {
		return errors.New("its path does not match its key")
	}
	if it.File == "" {
		return nil
	}
	dir, ext := map[string]string{SourcePG: "postgres/", SourceVolume: "volumes/", SourcePath: "paths/", SourcePanel: ""}[it.Kind], ".tar.zst"
	if it.Kind == SourcePG {
		ext = ".sql.zst"
	}
	if path.Clean(it.File) != it.File || strings.ContainsAny(it.File, "\x00\\") ||
		!strings.HasPrefix(it.File, dir) || !strings.HasSuffix(it.File, ext) || dir == "" && strings.Contains(it.File, "/") {
		return fmt.Errorf("file %q is not where this kind of item is stored", it.File)
	}
	return nil
}

func findSource(sources []BackupSource, key string) (BackupSource, bool) {
	i := slices.IndexFunc(sources, func(src BackupSource) bool { return sourceKey(src) == key })
	if i < 0 {
		return BackupSource{}, false
	}
	return sources[i], true
}

type BackupRestoreInput struct {
	Storage  string              `json:"storage" doc:"Storage id holding the snapshot"`
	Snapshot string              `json:"snapshot" minLength:"8" maxLength:"64"`
	Items    []string            `json:"items" minItems:"1" maxItems:"100" doc:"Item keys from the snapshot contents"`
	Mode     string              `json:"mode" enum:"original,copy,directory" doc:"original: back to the source (databases with pg_restore --clean after a safety dump, a missing database or volume is created); copy: databases into new <name>_restored_<snapshot> databases owned like the source, volumes into new <name>-restored-<snapshot> volumes, other items like directory; directory: files under target"`
	Target   string              `json:"target,omitempty" maxLength:"1024" doc:"directory mode: absolute path; default <data>/backups/restores/<run>"`
	At       *time.Time          `json:"at,omitempty" doc:"Read the storage as it was at this time (protected S3 storages keep earlier versions)"`
	Subpaths map[string][]string `json:"subpaths,omitempty" maxProperties:"100" doc:"Folder and volume items (by key): restore only these paths inside the item, relative to it, up to 100 per item; the rest of the item stays as it is"`

	AcceptUnsigned bool `json:"accept_unsigned,omitempty" doc:"Archive sets: restore although the list of the snapshot is not signed by this server (unsigned in the plan). Check the targets first"`

	foreign *foreignTarget
}

type BackupRestorePlan struct {
	Dir      string                  `json:"dir,omitempty" doc:"Folder the files go to in copy and directory modes; the default gets a new folder per restore below it"`
	Items    []BackupRestorePlanItem `json:"items"`
	Blockers []string                `json:"blockers" doc:"Reasons the restore cannot start; items carry their own blocker too"`
	Unsigned bool                    `json:"unsigned,omitempty" doc:"Archive sets: the list of the snapshot is not signed by this server (an older backup, another server or a changed file); restoring it needs accept_unsigned"`
}

type BackupRestorePlanItem struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind" enum:"pg,volume,path,panel"`
	Action   string   `json:"action" enum:"new,replace,files" doc:"new: a new database or volume, or a missing path; replace: the current data is replaced; files: written below the folder"`
	Target   string   `json:"target" doc:"Database, volume or path written; files: the path in the snapshot, written below dir with its layout"`
	Owner    string   `json:"owner,omitempty" doc:"Databases: owner role of the result"`
	Instance string   `json:"instance,omitempty" doc:"Databases: PostgreSQL instance id"`
	Paths    []string `json:"paths,omitempty" doc:"Only these paths inside the item are restored"`
	Keeps    string   `json:"keeps" enum:"safety_snapshot,safety_dump,none" doc:"Copy of the current data taken before it is replaced"`
	Stops    []string `json:"stops,omitempty" doc:"Volumes: containers stopped during the restore"`
	Notes    []string `json:"notes"`
	Blocker  string   `json:"blocker,omitempty"`
}

type BackupRestoreResult struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Kind     string `json:"kind" enum:"pg,volume,path,panel"`
	Action   string `json:"action" enum:"new,replace,files"`
	Target   string `json:"target"`
	Owner    string `json:"owner,omitempty"`
	Instance string `json:"instance,omitempty" doc:"Databases: PostgreSQL instance id"`
	Safety   string `json:"safety,omitempty" doc:"Safety snapshot id or safety dump id kept before the replace"`
	Error    string `json:"error,omitempty"`
}

type BackupRestoreDetails struct {
	Mode     string                `json:"mode" enum:"original,copy,directory"`
	Items    []string              `json:"items"`
	Subpaths map[string][]string   `json:"subpaths,omitempty"`
	Target   string                `json:"target,omitempty" doc:"Folder of copy and directory modes"`
	Results  []BackupRestoreResult `json:"results"`
}

func (in BackupRestoreInput) sourceOf(m *manifest, key string) (BackupSource, bool) {
	src, ok := findSource(m.Sources, key)
	if ok && in.foreign != nil && src.Kind == SourcePG {
		src.Instance = in.foreign.instances[key]
	}
	return src, ok
}

func (in BackupRestoreInput) asOf() time.Time {
	if in.At == nil {
		return time.Time{}
	}
	return *in.At
}

func validName(name string) error {
	if !nameRe().MatchString(name) {
		return invalid("name", "1-64 letters, digits, spaces and . _ : ( ) / + -")
	}
	return nil
}

func validAbs(field, p string) error {
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, "\x00\n") {
		return invalid(field, "enter a clean absolute path")
	}
	return nil
}

func normalizeStorage(in *BackupStorageInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if err := validName(in.Name); err != nil {
		return err
	}
	in.Path = strings.TrimSpace(in.Path)
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Bucket = strings.Trim(strings.TrimSpace(in.Bucket), "/")
	in.Host = strings.TrimSpace(in.Host)
	in.User = strings.TrimSpace(in.User)
	in.Region = strings.TrimSpace(in.Region)
	switch in.Kind {
	case KindLocal:
		if err := validAbs("path", in.Path); err != nil {
			return err
		}
		if in.Path == "/" {
			return invalid("path", "choose a dedicated directory")
		}
	case KindS3:
		u, err := url.Parse(in.Endpoint)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
			return invalid("endpoint", "enter the endpoint URL, e.g. https://s3.eu-central-1.amazonaws.com")
		}
		if !bucketRe.MatchString(in.Bucket) {
			return invalid("bucket", "enter bucket or bucket/prefix")
		}
	case KindSFTP:
		if net.ParseIP(in.Host) == nil && !hostRe.MatchString(in.Host) {
			return invalid("host", "enter a host name or IP address")
		}
		if !userRe.MatchString(in.User) {
			return invalid("user", "enter the SSH user")
		}
		if in.Path == "" || strings.ContainsAny(in.Path, "\x00\n :") {
			return invalid("path", "enter the remote directory")
		}
	case KindREST:
		u, err := url.Parse(in.Endpoint)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return invalid("endpoint", "enter the rest-server URL without credentials")
		}
		in.Path = strings.Trim(in.Path, "/")
	case KindRclone:
		p, ok := providerByID(in.Provider)
		if !ok || p.kind != KindRclone {
			return invalid("provider", "choose a provider from the list")
		}
		in.Path = strings.Trim(in.Path, "/ ")
		if in.Path == "" || strings.ContainsAny(in.Path, "\x00\r\n") || slices.Contains(strings.Split(in.Path, "/"), "..") {
			return invalid("path", "enter the path on the remote, e.g. %s", p.pathHint)
		}
	default:
		return invalid("kind", "local, s3, sftp, rest or rclone")
	}
	if in.Kind != KindRclone {
		if p, ok := providerByID(in.Provider); in.Provider != "" && (!ok || p.kind != in.Kind) {
			return invalid("provider", "choose a provider from the list")
		}
		if len(in.Options) > 0 || len(in.SecretOptions) > 0 {
			return invalid("options", "options are for rclone storages")
		}
	}
	return nil
}

func normalizeSet(in *BackupSetInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if err := validName(in.Name); err != nil {
		return err
	}
	sp := &in.Spec
	switch sp.Format {
	case "", FormatRestic:
		sp.Format = ""
	case FormatArchive:
	default:
		return invalid("spec.format", "restic or archive")
	}
	if len(sp.Sources) == 0 {
		return invalid("spec.sources", "choose at least one source")
	}
	seen := map[string]bool{}
	for i := range sp.Sources {
		src := &sp.Sources[i]
		field := fmt.Sprintf("spec.sources[%d]", i)
		switch src.Kind {
		case SourcePG:
			if src.Instance == "" || !identRe.MatchString(src.Database) {
				return invalid(field, "choose a PostgreSQL database")
			}
			*src = BackupSource{Kind: SourcePG, Instance: src.Instance, Database: src.Database}
		case SourceVolume:
			if !volumeRe.MatchString(src.Volume) || src.Runtime != "docker" {
				return invalid(field, "choose a volume")
			}
			*src = BackupSource{Kind: SourceVolume, Runtime: src.Runtime, Volume: src.Volume, Pause: src.Pause, Optional: src.Optional}
		case SourcePath:
			if err := validAbs(field, src.Path); err != nil {
				return err
			}
			if src.Path == "/" {
				return invalid(field, "back up specific directories, not the whole root")
			}
			*src = BackupSource{Kind: SourcePath, Path: src.Path, Optional: src.Optional}
		case SourcePanel:
			*src = BackupSource{Kind: SourcePanel}
		default:
			return invalid(field, "unknown source kind")
		}
		k := sourceKey(*src)
		if seen[k] {
			return invalid(field, "duplicate source")
		}
		seen[k] = true
	}
	if len(sp.Storages) == 0 {
		return invalid("spec.storages", "choose at least one storage")
	}
	slices.Sort(sp.Storages)
	sp.Storages = slices.Compact(sp.Storages)
	sp.Schedule = strings.Join(strings.Fields(sp.Schedule), " ")
	if sp.Schedule != "" {
		if _, err := cron.NextRuns(sp.Schedule, time.Now(), 1); err != nil {
			return invalid("spec.schedule", "use five cron fields or @hourly, @daily, @weekly, @monthly")
		}
	}
	k := sp.Keep
	if k.Hourly+k.Daily+k.Weekly+k.Monthly+k.Yearly == 0 {
		return invalid("spec.keep", "keep at least one snapshot")
	}
	out := sp.Excludes[:0]
	for _, e := range sp.Excludes {
		if e = strings.TrimSpace(e); e != "" {
			if strings.ContainsAny(e, "\x00\n") {
				return invalid("spec.excludes", "one pattern per line")
			}
			out = append(out, e)
		}
	}
	sp.Excludes = out
	sp.PreCommand = strings.TrimSpace(sp.PreCommand)
	sp.PostCommand = strings.TrimSpace(sp.PostCommand)
	return nil
}

func sourceKey(s BackupSource) string {
	switch s.Kind {
	case SourcePG:
		return "pg:" + s.Instance + "/" + s.Database
	case SourceVolume:
		return "volume:" + s.Runtime + "/" + s.Volume
	case SourcePath:
		return "path:" + s.Path
	}
	return s.Kind
}

func keepArgs(k BackupKeep) []string {
	var out []string
	for _, p := range []struct {
		flag string
		n    int
	}{{"--keep-hourly", k.Hourly}, {"--keep-daily", k.Daily}, {"--keep-weekly", k.Weekly}, {"--keep-monthly", k.Monthly}, {"--keep-yearly", k.Yearly}} {
		if p.n > 0 {
			out = append(out, p.flag, fmt.Sprint(p.n))
		}
	}
	return out
}

type StorageError struct {
	Storage string
	Err     error
}

func (e *StorageError) Error() string { return "storage " + e.Storage + ": " + e.Err.Error() }

func (e *StorageError) Unwrap() error { return e.Err }

func damaged(what string, err error) error {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	if errors.As(err, &se) || errors.As(err, &te) {
		return fmt.Errorf("%w: %s: %w", ErrDamaged, what, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func storageErr(v storageView, err error) error {
	var fe *fielderr.Error
	var re *ResticError
	if errors.As(err, &re) && strings.Contains(re.Stderr, "no space left on device") {
		return fmt.Errorf("%w: %w", syscall.ENOSPC, err)
	}
	switch {
	case err == nil, v.id == "", errors.As(err, &fe), errors.Is(err, syscall.ENOSPC), errors.Is(err, ErrNotFound), errors.Is(err, context.Canceled),
		errors.Is(err, ErrInUse), errors.Is(err, ErrBusy), errors.Is(err, ErrStorageBusy), errors.Is(err, ErrReconnect), errors.Is(err, ErrConnectSession), errors.Is(err, ErrDeviceOffline):
		return err
	}
	name := v.name
	if name == "" {
		name = v.id
	}
	return &StorageError{Storage: name, Err: err}
}
