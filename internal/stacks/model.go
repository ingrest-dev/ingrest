package stacks

import (
	"errors"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	LabelProject     = "com.docker.compose.project"
	LabelService     = "com.docker.compose.service"
	LabelWorkdir     = "com.docker.compose.project.working_dir"
	LabelConfigFiles = "com.docker.compose.project.config_files"
	LabelEnvFiles    = "com.docker.compose.project.environment_file"
	LabelConfigHash  = "com.docker.compose.config-hash"
	LabelOneoff      = "com.docker.compose.oneoff"
	LabelApp         = "dev.ingrest.app"
	appProjectPrefix = "ingrest-app-"

	JobApply    = "stacks.apply"
	JobPull     = "stacks.pull"
	JobDown     = "stacks.down"
	JobDelete   = "stacks.delete"
	JobSeparate = "stacks.separate"

	keepVersions = 50
	maxFileSize  = 512 << 10
)

var (
	ErrNotFound  = errors.New("stack not found")
	ErrInvalid   = errors.New("invalid request")
	ErrConflict  = errors.New("stack files changed since they were loaded")
	ErrExists    = errors.New("stack already exists")
	ErrUnapplied = errors.New("the stack has changes that are not applied")
	ErrJoint     = errors.New("the stack shares its compose project with other directories")
	ErrChanged   = errors.New("the stack changed during the update")
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type Files struct {
	Compose string `json:"compose" maxLength:"524288"`
	Env     string `json:"env" maxLength:"131072"`
}

type StackContainer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`
	Health string `json:"health,omitempty" enum:"starting,healthy,unhealthy"`
	Image  string `json:"image"`
	oneoff bool
	nets   []string
}

type StackServiceItem struct {
	Name       string           `json:"name"`
	Image      string           `json:"image"`
	State      string           `json:"state" enum:"running,partial,stopped,missing,orphan" doc:"orphan: containers of a service no longer in the compose file"`
	Containers []StackContainer `json:"containers"`
}

type StackSummary struct {
	ID         string     `json:"id,omitempty" doc:"Empty for compose projects not managed by the panel"`
	Name       string     `json:"name"`
	Project    string     `json:"project" doc:"Compose project name; differs from name when the stack is one directory of a shared project"`
	SharedWith []string   `json:"shared_with,omitempty" doc:"Other directories that run containers under the same compose project name"`
	Shared     bool       `json:"shared,omitempty" doc:"The stack still runs under a compose project shared with other directories: the panel reads and syncs it but changes its containers only after it is separated"`
	Runtime    string     `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Dir        string     `json:"dir"`
	File       string     `json:"file"`
	Source     string     `json:"source" enum:"manual,import,external" doc:"external: found on the runtime, read-only until imported"`
	Managed    bool       `json:"managed"`
	Services   int        `json:"services"`
	Running    int        `json:"running" doc:"Services with all containers running"`
	State      string     `json:"state" enum:"running,partial,stopped,down"`
	Error      string     `json:"error,omitempty" doc:"Why the compose file could not be read or parsed"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

type StackDetail struct {
	StackSummary
	Setup     *StackSetup        `json:"setup,omitempty" doc:"Files and profiles compose runs with; managed stacks only"`
	Unapplied bool               `json:"unapplied" doc:"The files on disk differ from what the containers run; apply runs docker compose up"`
	Items     []StackServiceItem `json:"items"`
}

type StackFiles struct {
	StackBundle
	Setup StackSetup `json:"setup"`
	Hash  string     `json:"hash" doc:"Pass as base when applying to detect concurrent edits"`
}

type StackServiceChange struct {
	Name   string   `json:"name"`
	Image  string   `json:"image"`
	Action string   `json:"action" enum:"create,update,remove,unchanged"`
	Fields []string `json:"fields" doc:"Top-level service keys that changed"`
}

type StackPlan struct {
	Valid    bool                 `json:"valid"`
	Field    string               `json:"field,omitempty" doc:"Path of the file with the error, or files"`
	Error    string               `json:"error,omitempty"`
	Services []StackServiceChange `json:"services"`
	Diff     string               `json:"diff" doc:"Unified diff of the stack files; env values are masked"`
	Changes  int                  `json:"changes" doc:"Changed lines"`
	Images   []string             `json:"images"`
	Warnings []string             `json:"warnings"`
	Owners   []StackVolumeOwner   `json:"owners" doc:"Bind volumes inside the stack directory that get the numeric user of their service as owner before compose up"`
	Base     string               `json:"base"`
}

type StackVersionItem struct {
	ID        string    `json:"id"`
	Actor     string    `json:"actor"`
	Note      string    `json:"note"`
	Status    string    `json:"status" enum:"pending,applied,failed,saved"`
	CreatedAt time.Time `json:"created_at"`
}

type StackVersion struct {
	StackVersionItem
	StackBundle
}

type StackCreate struct {
	Name    string `json:"name" minLength:"1" maxLength:"63" pattern:"^[a-z0-9][a-z0-9_-]*$"`
	Runtime string `json:"runtime,omitempty" pattern:"^docker(@[a-z_][a-z0-9_-]{0,31})?$" doc:"docker or docker@<user>; defaults to the only available runtime"`
	Files
	Git    map[string]any `json:"git,omitempty" doc:"Refused: git repositories deploy as Compose apps in Deploy"`
	Deploy bool           `json:"deploy" doc:"Run docker compose up after saving"`
}

type StackApply struct {
	StackBundle
	Base     string `json:"base,omitempty" maxLength:"64" doc:"Hash from GET files or plan; the apply fails with 409 when the files changed meanwhile"`
	Note     string `json:"note,omitempty" maxLength:"200"`
	Snapshot bool   `json:"snapshot,omitempty" doc:"Snapshot the stack volumes into the local safety repository before compose up"`
}

type StackImport struct {
	Name      string `json:"name" minLength:"1" maxLength:"63" doc:"Compose project name"`
	Runtime   string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Dir       string `json:"dir,omitempty" maxLength:"4096" doc:"Working directory to import; required when the project runs from several directories"`
	StackName string `json:"stack_name,omitempty" maxLength:"63" doc:"Name of the new stack; required for a directory of a shared project and becomes its project name when it is separated, else the project name"`
}

type StackSeparation struct {
	Project string   `json:"project" doc:"Compose project the stack runs under now"`
	Name    string   `json:"name" doc:"Compose project of the stack after the separation: the stack name, written to the compose file as name:"`
	Diff    string   `json:"diff" doc:"Unified diff of the compose files"`
	Volumes []string `json:"volumes" doc:"Named volumes kept with their data: the compose file names them explicitly"`
	Notes   []string `json:"notes"`
}

type JobParams struct {
	StackID   string `json:"stack_id"`
	VersionID string `json:"version_id,omitempty"`
	Volumes   bool   `json:"volumes,omitempty"`
	Purge     bool   `json:"purge,omitempty"`
	Snapshot  bool   `json:"snapshot,omitempty"`
	Actor     string `json:"actor,omitempty"`

	Mounts []string `json:"-"`
}
