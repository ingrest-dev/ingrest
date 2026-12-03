package library

import (
	"time"

	"github.com/ingrest-dev/ingrest/internal/stacks"
)

type LibraryInstallInput struct {
	Catalog  string         `json:"catalog" minLength:"1" maxLength:"64"`
	Slug     string         `json:"slug" minLength:"1" maxLength:"40"`
	Name     string         `json:"name" minLength:"1" maxLength:"40" pattern:"^[a-z0-9][a-z0-9-]*$" doc:"Stack and site name"`
	Domain   string         `json:"domain,omitempty" maxLength:"253" doc:"Creates a proxy site; empty keeps the app on 127.0.0.1 only"`
	TLS      bool           `json:"tls,omitempty" doc:"Issue an ACME certificate for the domain"`
	Shield   bool           `json:"shield,omitempty" doc:"Turn Shield on for the site"`
	Runtime  string         `json:"runtime,omitempty" enum:"docker," doc:"Defaults to the PostgreSQL instance runtime or the only available runtime"`
	Postgres string         `json:"postgres,omitempty" maxLength:"64" doc:"Managed PostgreSQL instance id; required when the app needs postgres"`
	Pooled   bool           `json:"pooled,omitempty" doc:"Connect through the PgBouncer pooler of the instance; the pooler must be on"`
	Storage  string         `json:"backup_storage,omitempty" maxLength:"64" doc:"Backup storage for a daily set of the app volumes and database; empty skips backups"`
	Params   map[string]any `json:"params,omitempty"`
}

type LibraryStep struct {
	Kind string            `json:"kind" enum:"pull,postgres,pooler,stack,hook,site,tls,shield,backup"`
	Vars map[string]string `json:"vars"`
}

type LibraryPlan struct {
	Steps    []LibraryStep `json:"steps"`
	Compose  string        `json:"compose"`
	Env      string        `json:"env" doc:"Generated .env with secrets masked"`
	Port     int           `json:"port"`
	URL      string        `json:"url"`
	Images   []string      `json:"images"`
	Warnings []string      `json:"warnings" enum:"no_backup,no_web,local_only"`
}

type LibraryInstall struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Catalog     string            `json:"catalog"`
	CatalogName string            `json:"catalog_name"`
	Slug        string            `json:"slug"`
	AppName     string            `json:"app_name"`
	Icon        string            `json:"icon,omitempty"`
	Category    string            `json:"category"`
	Version     string            `json:"version"`
	Latest      string            `json:"latest,omitempty" doc:"Newer version in the catalog"`
	Previous    string            `json:"previous,omitempty" doc:"Version a rollback returns to"`
	Domain      string            `json:"domain,omitempty"`
	URL         string            `json:"url"`
	Path        string            `json:"path,omitempty"`
	Port        int               `json:"port"`
	Runtime     string            `json:"runtime"`
	StackID     string            `json:"stack_id,omitempty"`
	SiteID      string            `json:"site_id,omitempty"`
	PgInstance  string            `json:"pg_instance,omitempty"`
	PgDatabase  string            `json:"pg_database,omitempty"`
	PgPooled    bool              `json:"pg_pooled,omitempty" doc:"Connects through the PgBouncer pooler of the instance"`
	Pooler      string            `json:"pooler,omitempty" enum:"transaction,session,direct" doc:"How the app was checked behind PgBouncer, from its manifest; only a hint"`
	BackupSet   string            `json:"backup_set,omitempty"`
	Status      string            `json:"status" enum:"installing,installed,upgrading,removing,failed"`
	Error       string            `json:"error,omitempty"`
	JobID       string            `json:"job_id,omitempty"`
	Params      map[string]string `json:"params" doc:"Parameter values; secrets are omitted"`
	Secrets     []string          `json:"secrets" doc:"Names of secret parameters that have a value"`
	Schema      []LibraryParam    `json:"schema"`
	Notes       string            `json:"notes,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
}

type LibraryConfigure struct {
	Domain *string        `json:"domain,omitempty" maxLength:"253"`
	Pooled *bool          `json:"pooled,omitempty" doc:"Connect through the PgBouncer pooler of the instance; the pooler must be on"`
	Params map[string]any `json:"params,omitempty" doc:"Changed values; an empty secret keeps the stored one"`
}

type LibraryChange struct {
	From        string                      `json:"from"`
	To          string                      `json:"to"`
	Services    []stacks.StackServiceChange `json:"services"`
	Diff        string                      `json:"diff"`
	Changes     int                         `json:"changes"`
	Valid       bool                        `json:"valid"`
	Error       string                      `json:"error,omitempty"`
	LibraryHook string                      `json:"hook,omitempty" doc:"pre_upgrade command that runs first"`
	Backup      bool                        `json:"backup" doc:"A backup set exists and can run before the change"`
}

type LibraryUninstall struct {
	Volumes  bool `json:"volumes" doc:"Delete the app volumes"`
	Database bool `json:"database" doc:"Drop the PostgreSQL database and role"`
	Backups  bool `json:"backups" doc:"Delete the backup set; snapshots stay in the repositories"`
}

type jobParams struct {
	ID       string `json:"id"`
	Prev     string `json:"prev,omitempty"`
	Mode     string `json:"mode,omitempty"`
	TLS      bool   `json:"tls,omitempty"`
	Shield   bool   `json:"shield,omitempty"`
	Storage  string `json:"storage,omitempty"`
	Next     []byte `json:"next,omitempty"`
	Backup   bool   `json:"backup,omitempty"`
	Volumes  bool   `json:"volumes,omitempty"`
	Database bool   `json:"database,omitempty"`
	Backups  bool   `json:"backups,omitempty"`
}
