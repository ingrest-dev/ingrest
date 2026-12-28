package updates

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

const (
	JobCheck  = "updates.check"
	JobPolicy = "updates.policy"

	GroupPanel  = "panel"
	GroupDeps   = "deps"
	GroupTools  = "tools"
	GroupSystem = "system"

	KindComponent = updlog.KindComponent

	StateCurrent   = "current"
	StateAvailable = "available"
	StateRunning   = "running"
	StateStuck     = "stuck"

	ActionUpdate   = "update"
	ActionRollback = "rollback"

	historyScan = 300
)

type UpdateStuck struct {
	Error string    `json:"error"`
	JobID string    `json:"job_id,omitempty"`
	Since time.Time `json:"since"`
}

type UpdateOS struct {
	Manager        string                `json:"manager" enum:"apt,dnf,none"`
	Total          int                   `json:"total"`
	Security       int                   `json:"security"`
	RebootRequired bool                  `json:"reboot_required"`
	Packages       []osupdates.OSPackage `json:"packages"`
	Auto           bool                  `json:"auto" doc:"apt runs unattended-upgrades"`
	AutoSupported  bool                  `json:"auto_supported"`
	LastRun        *time.Time            `json:"last_run,omitempty"`
	NextRun        *time.Time            `json:"next_run,omitempty"`
}

type UpdateItem struct {
	Key          string                 `json:"key" doc:"Stable id of the row: panel, edge, docker, os, postgres:<id>, pooler:<id> or the component name"`
	Group        string                 `json:"group" enum:"panel,deps,tools,system"`
	Kind         string                 `json:"kind" enum:"panel,edge,postgres,pooler,docker,os,component" doc:"History kind of the row; component rows install from the signed components channel"`
	Name         string                 `json:"name"`
	ID           string                 `json:"id,omitempty" doc:"Instance id of postgres and pooler rows"`
	Current      string                 `json:"current,omitempty"`
	Available    string                 `json:"available,omitempty" doc:"Version an update installs; empty when up to date"`
	Previous     string                 `json:"previous,omitempty" doc:"Version a rollback returns to"`
	Security     bool                   `json:"security" doc:"The available update carries security fixes"`
	Rebuild      bool                   `json:"rebuild,omitempty" doc:"The available update is a rebuilt image of the same version (base layer fixes)"`
	Held         bool                   `json:"held,omitempty" doc:"Automatic updates skip this version: it failed or was rolled back here; installing it by hand still works"`
	HeldBy       *panel.PanelUpdateHold `json:"held_by,omitempty" doc:"Panel row: automatic updates wait until this controller of the server is updated; installing by hand still works"`
	WaitingNodes int                    `json:"waiting_nodes,omitempty" doc:"Panel row: connected nodes whose automatic update waits until this server installs the available version; nodes that do not report it are not counted"`
	State        string                 `json:"state" enum:"current,available,running,stuck"`
	JobID        string                 `json:"job_id,omitempty" doc:"Update job that is running now"`
	Stuck        *UpdateStuck           `json:"stuck,omitempty" doc:"The last attempt to install the available update failed"`
	CheckedAt    *time.Time             `json:"checked_at,omitempty"`
	Error        string                 `json:"error,omitempty" doc:"The last check failed"`
	Actions      []string               `json:"actions" doc:"update, rollback: what the owning endpoint can do now"`
	OS           *UpdateOS              `json:"os,omitempty"`

	attempt string
}

type UpdatesSummary struct {
	CheckedAt *time.Time   `json:"checked_at,omitempty" doc:"Oldest last check among the sources"`
	Checking  bool         `json:"checking" doc:"An updates.check job is running"`
	CheckJob  string       `json:"check_job,omitempty"`
	Items     []UpdateItem `json:"items"`
}

type PanelSource interface {
	UpdateStatus(ctx context.Context) (*panel.PanelUpdate, error)
	CheckUpdate(ctx context.Context) (*panel.PanelUpdate, error)
	Installable(st *panel.PanelUpdate, k updpolicy.KindPolicy) bool
	SubmitUpdate(ctx context.Context, actor, want string) (string, error)
}

type EdgeSource interface {
	ImageStatus(ctx context.Context) (*edge.ImageStatus, error)
	CheckImage(ctx context.Context) (*edge.ImageStatus, error)
	ImageInstallable(ctx context.Context, k updpolicy.KindPolicy) (string, error)
}

type ComponentsSource interface {
	Status(ctx context.Context) ([]components.Status, error)
	Check(ctx context.Context) (*components.State, error)
	Candidates(ctx context.Context) ([]components.Candidate, error)
	SubmitUpdate(ctx context.Context, runner *jobs.Runner, name, want, actor string) (string, error)
	Security(name, ref string) bool
}

type ContainersSource interface {
	WindowUpdates(ctx context.Context, runner *jobs.Runner) ([]string, error)
}

type PostgresSource interface {
	List(ctx context.Context) ([]postgres.PgInstance, error)
	Pooler(ctx context.Context, id string) (*postgres.PgPooler, error)
	SubmitUpgrade(ctx context.Context, id, actor string) (string, error)
	SubmitPoolerUpgrade(ctx context.Context, id, actor string) (string, error)
}

type RuntimesSource interface {
	Status(ctx context.Context) (*runtimes.RuntimesStatus, error)
	Check(ctx context.Context) (*runtimes.RuntimesStatus, error)
}

type OSSource interface {
	Status(ctx context.Context) (*osupdates.OSUpdates, error)
	Check(ctx context.Context) (*osupdates.OSUpdates, error)
	AutoStatus(ctx context.Context) (*osupdates.OSAutoStatus, error)
	SaveAuto(ctx context.Context, w io.Writer, in osupdates.OSAutoSettings) error
}

type PanelSettingsSource interface {
	UpdateSettings(ctx context.Context) (panel.UpdateSettings, error)
	SaveUpdateSettings(ctx context.Context, in panel.UpdateSettings) error
}

type JobLister interface {
	List(ctx context.Context, f jobs.ListFilter) ([]*jobs.Job, error)
	Get(ctx context.Context, id string) (*jobs.Job, error)
}

type Deps struct {
	Store         *store.Store
	History       *updlog.Log
	Jobs          JobLister
	Runner        *jobs.Runner
	Containers    ContainersSource
	Components    ComponentsSource
	PanelSettings PanelSettingsSource
	Panel         PanelSource
	Edge          EdgeSource
	Postgres      PostgresSource
	Runtimes      RuntimesSource
	OS            OSSource
	Nodes         func() []NodePanel
	OnChange      func()
}

type Service struct {
	d      Deps
	window *windowRunner
}

func New(d Deps) *Service {
	s := &Service{d: d}
	s.window = &windowRunner{st: d.Store, done: s.jobDone}
	s.window.steps = s.steps()
	return s
}

var componentGroups = map[string]string{
	"tetragon": GroupDeps, "buildkit": GroupDeps, "railpack": GroupDeps, "trivy": GroupDeps,
	"restic": GroupTools, "rclone": GroupTools, "wal-g": GroupTools,
}

var componentOrder = []string{"tetragon", "buildkit", "railpack", "trivy", "restic", "rclone", "wal-g"}

func (s *Service) componentItems(ctx context.Context, t *tracker) []UpdateItem {
	if s.d.Components == nil {
		return nil
	}
	rows, err := s.d.Components.Status(ctx)
	if err != nil {
		return nil
	}
	byName := map[string]components.Status{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	out := []UpdateItem{}
	for _, name := range componentOrder {
		r, ok := byName[name]
		if !ok || r.Current == "" {
			continue
		}
		it := UpdateItem{Key: name, Group: componentGroups[name], Kind: KindComponent, Name: name, Current: r.Current, CheckedAt: r.CheckedAt, State: StateCurrent, Actions: []string{}}
		if r.Available != "" {
			it.Available, it.Security, it.Rebuild, it.Held, it.attempt = r.Available, r.Security, r.Rebuild, r.Held, r.Attempt
			it.Actions = append(it.Actions, ActionUpdate)
		}
		if r.Previous != "" {
			it.Previous = r.Previous
			it.Actions = append(it.Actions, ActionRollback)
		}
		t.settle(&it, name)
		out = append(out, it)
	}
	return out
}

func (s *Service) security(name, ref string) bool {
	return s.d.Components != nil && s.d.Components.Security(name, ref)
}

type objectKey struct{ kind, object string }

type tracker struct {
	running map[objectKey]string
	last    map[objectKey]updlog.UpdateEntry
}

func (s *Service) tracker(ctx context.Context) (*tracker, string, error) {
	t := &tracker{running: map[objectKey]string{}, last: map[objectKey]updlog.UpdateEntry{}}
	check := ""
	for _, status := range []jobs.Status{jobs.StatusRunning, jobs.StatusQueued} {
		list, err := s.d.Jobs.List(ctx, jobs.ListFilter{Status: string(status), Limit: 200})
		if err != nil {
			return nil, "", err
		}
		for _, j := range list {
			if j.Kind == JobCheck {
				check = j.ID
				continue
			}
			if k, ok := jobObject(j); ok {
				t.running[k] = j.ID
			}
		}
	}
	if s.d.History != nil {
		rows, err := s.d.History.List(ctx, nil, time.Time{}, "", historyScan)
		if err != nil {
			return nil, "", err
		}
		for _, e := range rows {
			k := objectKey{e.Kind, e.Object}
			if _, seen := t.last[k]; !seen {
				t.last[k] = e
			}
		}
	}
	return t, check, nil
}

func jobObject(j *jobs.Job) (objectKey, bool) {
	switch j.Kind {
	case panel.JobUpdate:
		return objectKey{updlog.KindPanel, "ingrest"}, true
	case edge.JobImageUpdate, edge.JobImageRollback:
		return objectKey{updlog.KindEdge, edge.ContainerName}, true
	case runtimes.JobInstall:
		return objectKey{updlog.KindDocker, "docker-ce"}, true
	case osupdates.JobAutoRun:
		return objectKey{updlog.KindOS, "packages"}, true
	case postgres.JobUpgrade:
		return objectKey{updlog.KindPostgres, j.Target}, true
	case postgres.JobPooler:
		return objectKey{updlog.KindPooler, postgres.PoolerName(j.Target)}, true
	case components.JobUpdate, components.JobRollback:
		return objectKey{updlog.KindComponent, j.Target}, true
	}
	return objectKey{}, false
}

func (t *tracker) settle(it *UpdateItem, object string) {
	k := objectKey{it.Kind, object}
	it.State = StateCurrent
	if it.Available != "" {
		it.State = StateAvailable
		if e, ok := t.last[k]; ok && failedAttempt(e, it) {
			it.State = StateStuck
			it.Stuck = &UpdateStuck{Error: e.Error, JobID: e.JobID, Since: e.At}
		}
	}
	if id, ok := t.running[k]; ok {
		it.State, it.JobID, it.Stuck = StateRunning, id, nil
	}
}

func failedAttempt(e updlog.UpdateEntry, it *UpdateItem) bool {
	target := e.To
	switch {
	case e.Result == updlog.ResultRollback && e.Actor == "guard":
		target = e.From
	case e.Result != updlog.ResultFail:
		return false
	}
	if it.attempt != "" {
		return target == "" || target == it.attempt
	}
	return it.Kind == updlog.KindOS || target == "" || target == it.Available
}

func (s *Service) Overview(ctx context.Context) (*UpdatesSummary, error) {
	t, check, err := s.tracker(ctx)
	if err != nil {
		return nil, err
	}
	out := &UpdatesSummary{Items: []UpdateItem{}, Checking: check != "", CheckJob: check}
	seen := func(at *time.Time) {
		if at != nil && (out.CheckedAt == nil || at.Before(*out.CheckedAt)) {
			out.CheckedAt = at
		}
	}
	if it, at := s.panelItem(ctx, t); it != nil {
		seen(at)
		out.Items = append(out.Items, *it)
	}
	if it, at := s.edgeItem(ctx, t); it != nil {
		seen(at)
		out.Items = append(out.Items, *it)
	}
	out.Items = append(out.Items, s.postgresItems(ctx, t)...)
	out.Items = append(out.Items, s.componentItems(ctx, t)...)
	if it, at := s.dockerItem(ctx, t); it != nil {
		seen(at)
		out.Items = append(out.Items, *it)
	}
	if it, at := s.osItem(ctx, t); it != nil {
		seen(at)
		out.Items = append(out.Items, *it)
	}
	return out, nil
}

func (s *Service) panelItem(ctx context.Context, t *tracker) (*UpdateItem, *time.Time) {
	if s.d.Panel == nil {
		return nil, nil
	}
	st, err := s.d.Panel.UpdateStatus(ctx)
	if err != nil {
		return &UpdateItem{Key: "panel", Group: GroupPanel, Kind: updlog.KindPanel, Name: "ingrest", State: StateCurrent, Error: err.Error(), Actions: []string{}}, nil
	}
	it := &UpdateItem{Key: "panel", Group: GroupPanel, Kind: updlog.KindPanel, Name: "ingrest", Current: st.Current, CheckedAt: st.CheckedAt, Error: st.Error, Actions: []string{}}
	if !st.Configured && it.Error == "" {
		it.Error = panel.ErrNotConfigured.Error()
	}
	if st.Available {
		it.Available, it.Security, it.HeldBy = st.Latest.Version, st.Latest.SecurityFor(st.Current), st.HeldBy
		it.WaitingNodes = s.waitingNodes(st)
		it.Actions = append(it.Actions, ActionUpdate)
	}
	if st.Previous != nil {
		it.Previous = st.Previous.Version
		it.Actions = append(it.Actions, ActionRollback)
	}
	t.settle(it, "ingrest")
	return it, st.CheckedAt
}

func (s *Service) edgeItem(ctx context.Context, t *tracker) (*UpdateItem, *time.Time) {
	if s.d.Edge == nil {
		return nil, nil
	}
	st, err := s.d.Edge.ImageStatus(ctx)
	if err != nil {
		return &UpdateItem{Key: "edge", Group: GroupDeps, Kind: updlog.KindEdge, Name: edge.ContainerName, State: StateCurrent, Error: err.Error(), Actions: []string{}}, nil
	}
	if st.Current == "" {
		return nil, nil
	}
	it := &UpdateItem{Key: "edge", Group: GroupDeps, Kind: updlog.KindEdge, Name: edge.ContainerName, Current: st.CurrentVersion, CheckedAt: st.CheckedAt, Error: st.Error, Actions: []string{}}
	if it.Current == "" {
		it.Current = shortDigest(st.Current)
	}
	if st.Available {
		it.Available, it.Security = st.TargetVersion, st.Security
		if it.Available == "" {
			it.Available = shortDigest(st.Target)
		}
		it.attempt = edge.ImageLabel(st.Images, st.Target)
		it.Actions = append(it.Actions, ActionUpdate)
	}
	if st.Previous != "" {
		it.Previous = versionOf(st.Images, st.Previous)
		it.Actions = append(it.Actions, ActionRollback)
	}
	t.settle(it, edge.ContainerName)
	return it, st.CheckedAt
}

func versionOf(entries []edge.ImageEntry, ref string) string {
	for _, e := range entries {
		if e.Image == ref {
			return e.Version
		}
	}
	return shortDigest(ref)
}

func shortDigest(ref string) string {
	if i := len(ref) - 64; i > 0 && ref[i-1] == ':' {
		return ref[i : i+12]
	}
	return ref
}

func (s *Service) postgresItems(ctx context.Context, t *tracker) []UpdateItem {
	if s.d.Postgres == nil {
		return nil
	}
	list, err := s.d.Postgres.List(ctx)
	if err != nil {
		return []UpdateItem{{Key: "postgres", Group: GroupDeps, Kind: updlog.KindPostgres, Name: "postgres", State: StateCurrent, Error: err.Error(), Actions: []string{}}}
	}
	var out []UpdateItem
	for _, inst := range list {
		if inst.Kind != "managed" {
			continue
		}
		it := UpdateItem{Key: "postgres:" + inst.ID, Group: GroupDeps, Kind: updlog.KindPostgres, Name: inst.Name, ID: inst.ID, Current: postgres.ImageVersion(inst.Image), Available: inst.Upgrade, Actions: []string{}}
		if it.Current == "" {
			it.Current = inst.Version
		}
		if it.Available != "" {
			it.Rebuild = components.SameVersion(it.Available, it.Current)
			if want, ok := postgres.CurrentImage(inst.Major); ok {
				it.attempt = postgres.ImageLabel(want)
				it.Security = s.security("postgres-"+strconv.Itoa(inst.Major), want)
			}
			it.Actions = append(it.Actions, ActionUpdate)
		}
		t.settle(&it, inst.Name)
		out = append(out, it)
		if inst.Components == nil || inst.Components.Pooler == "off" {
			continue
		}
		p, err := s.d.Postgres.Pooler(ctx, inst.ID)
		if err != nil || !p.Enabled {
			continue
		}
		name := postgres.PoolerName(inst.Name)
		pi := UpdateItem{Key: "pooler:" + inst.ID, Group: GroupDeps, Kind: updlog.KindPooler, Name: name, ID: inst.ID, Current: postgres.ImageVersion(p.Image), Actions: []string{}}
		if want := postgres.CurrentPooler(); p.Upgrade && components.Outdated(p.Image, want) {
			pi.Available = postgres.ImageVersion(want)
			pi.Rebuild = components.SameVersion(pi.Available, pi.Current)
			pi.attempt = postgres.ImageLabel(want)
			pi.Security = s.security("pgbouncer", want)
			pi.Actions = append(pi.Actions, ActionUpdate)
		}
		t.settle(&pi, name)
		out = append(out, pi)
	}
	return out
}

func (s *Service) dockerItem(ctx context.Context, t *tracker) (*UpdateItem, *time.Time) {
	if s.d.Runtimes == nil {
		return nil, nil
	}
	st, err := s.d.Runtimes.Status(ctx)
	if err != nil {
		return &UpdateItem{Key: "docker", Group: GroupSystem, Kind: updlog.KindDocker, Name: "docker-ce", State: StateCurrent, Error: err.Error(), Actions: []string{}}, nil
	}
	i := slices.IndexFunc(st.Items, func(r runtimes.RuntimeInstall) bool { return r.Kind == runtimes.Docker })
	if i < 0 || !st.Items[i].Installed {
		return nil, nil
	}
	r := st.Items[i]
	it := &UpdateItem{Key: "docker", Group: GroupSystem, Kind: updlog.KindDocker, Name: "docker-ce", Current: r.Version, CheckedAt: st.CheckedAt, Error: st.Error, Actions: []string{}}
	if r.Package != "" {
		it.Name = r.Package
	}
	if r.Action == runtimes.ActionUpdate && r.Latest != "" {
		it.Available = r.Latest
		it.Actions = append(it.Actions, ActionUpdate)
	}
	t.settle(it, "docker-ce")
	return it, st.CheckedAt
}

func (s *Service) osItem(ctx context.Context, t *tracker) (*UpdateItem, *time.Time) {
	if s.d.OS == nil {
		return nil, nil
	}
	st, err := s.d.OS.Status(ctx)
	if err != nil {
		return &UpdateItem{Key: "os", Group: GroupSystem, Kind: updlog.KindOS, Name: "packages", State: StateCurrent, Error: err.Error(), Actions: []string{}}, nil
	}
	if st.Manager == "none" {
		return nil, nil
	}
	it := &UpdateItem{Key: "os", Group: GroupSystem, Kind: updlog.KindOS, Name: "packages", CheckedAt: st.CheckedAt, Error: st.Error, Security: st.Security > 0, Actions: []string{}}
	it.OS = &UpdateOS{Manager: st.Manager, Total: st.Total, Security: st.Security, RebootRequired: st.RebootRequired, Packages: st.Packages}
	if auto, err := s.d.OS.AutoStatus(ctx); err == nil {
		it.OS.Auto, it.OS.AutoSupported, it.OS.LastRun, it.OS.NextRun = auto.Active, auto.Supported, auto.LastRun, auto.NextRun
	}
	if st.Total > 0 {
		it.Available = fmt.Sprint(st.Total)
		if it.OS.Auto && it.OS.AutoSupported {
			it.Actions = append(it.Actions, ActionUpdate)
		}
	}
	t.settle(it, "packages")
	return it, st.CheckedAt
}

type step struct {
	name string
	run  func() error
}

func (s *Service) Check(ctx context.Context, w io.Writer) error {
	var steps []step
	if s.d.Panel != nil {
		steps = append(steps, step{"panel", func() error {
			_, err := s.d.Panel.CheckUpdate(ctx)
			if errors.Is(err, panel.ErrNotConfigured) {
				return nil
			}
			return err
		}})
	}
	if s.d.Edge != nil {
		steps = append(steps, step{"web server image", func() error { _, err := s.d.Edge.CheckImage(ctx); return err }})
	}
	if s.d.Components != nil {
		steps = append(steps, step{"components", func() error {
			st, err := s.d.Components.Check(ctx)
			if err == nil && st.Error != "" {
				err = errors.New(st.Error)
			}
			return err
		}})
	}
	if s.d.Runtimes != nil {
		steps = append(steps, step{"docker", func() error { _, err := s.d.Runtimes.Check(ctx); return err }})
	}
	if s.d.OS != nil {
		steps = append(steps, step{"os packages", func() error {
			_, err := s.d.OS.Check(ctx)
			if errors.Is(err, osupdates.ErrBusy) {
				return nil
			}
			return err
		}})
	}
	failed := 0
	for _, st := range steps {
		fmt.Fprintf(w, "checking %s\n", st.name)
		if err := st.run(); err != nil {
			failed++
			fmt.Fprintf(w, "%s: %v\n", st.name, err)
		}
		if s.d.OnChange != nil {
			s.d.OnChange()
		}
	}
	if failed > 0 && failed == len(steps) {
		return errors.New("every check failed")
	}
	return nil
}
