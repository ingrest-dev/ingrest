package library

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/stacks"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobInstall   = "library.install"
	JobUpgrade   = "library.upgrade"
	JobUninstall = "library.uninstall"

	StatusInstalling = "installing"
	StatusInstalled  = "installed"
	StatusUpgrading  = "upgrading"
	StatusRemoving   = "removing"
	StatusFailed     = "failed"

	portFirst = 30000
	portLast  = 39999
)

type StackOps interface {
	Create(ctx context.Context, in stacks.StackCreate, actor string) (*stacks.StackDetail, string, error)
	Save(ctx context.Context, id string, in stacks.StackApply, actor string) (string, string, error)
	Files(ctx context.Context, id string) (*stacks.StackFiles, error)
	Plan(ctx context.Context, id string, next stacks.StackBundle) (*stacks.StackPlan, error)
	RunApply(ctx context.Context, out io.Writer, p stacks.JobParams) error
	RunDelete(ctx context.Context, out io.Writer, p stacks.JobParams) error
	Exec(ctx context.Context, out io.Writer, id, service, command string) error
	Hold(ctx context.Context, id string) (func(), error)
	Root() string
}

type PGOps interface {
	Get(ctx context.Context, id string) (*postgres.PgInstance, error)
	CreateDatabase(ctx context.Context, id string, in postgres.PgDatabaseInput) (*postgres.PgCredentials, error)
	PrepareDrop(ctx context.Context, id, database string, dump bool, actor string) (*postgres.DropParams, error)
	RunDrop(ctx context.Context, log postgres.Logger, p postgres.DropParams) error
	DropRole(ctx context.Context, id, role string) error
	PoolerReady(ctx context.Context, id string) error
}

type BackupOps interface {
	Storages(ctx context.Context) ([]backups.BackupStorage, error)
	CreateSet(ctx context.Context, in backups.BackupSetInput) (*backups.BackupSet, error)
	DeleteSet(ctx context.Context, id string) (string, error)
	RunAndWait(ctx context.Context, setID, actor string, out io.Writer) error
}

type SiteRef struct {
	SiteID      string
	Name        string
	Domain      string
	Address     string
	TLS         bool
	MaxBodySize string
	ReadTimeout int
	Actor       string
}

type Deps struct {
	Store      *store.Store
	Box        *secrets.Box
	Stacks     StackOps
	PG         PGOps
	Backups    BackupOps
	Runtimes   func(ctx context.Context) []string
	EnsureSite func(ctx context.Context, ref SiteRef) (string, error)
	SiteFree   func(ctx context.Context, name string) error
	DeleteSite func(ctx context.Context, siteID, actor string) error
	SiteShield func(ctx context.Context, siteID string, on bool) error
	Data       string
	WebLogs    string
	OnChange   func(op, target string)
	PortFree   func(port int) bool
}

type Service struct {
	deps    Deps
	builtin map[string]*LibraryManifest
	mu      sync.Mutex
	pending map[string]bool
	syncMu  sync.Mutex
	fetch   func(ctx context.Context, r db.LibraryCatalog) (string, []fetched, error)
	broken  sync.Map
}

func NewService(deps Deps) (*Service, error) {
	b, err := loadBuiltin()
	if err != nil {
		return nil, fmt.Errorf("builtin library: %w", err)
	}
	if deps.PortFree == nil {
		deps.PortFree = func(port int) bool { return hostres.PortFree(context.Background(), "127.0.0.1", port) }
	}
	s := &Service{deps: deps, builtin: b, pending: map[string]bool{}}
	s.fetch = s.fetchCatalog
	return s, nil
}

func (s *Service) changed(target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange("update", target)
	}
}

type state struct {
	Params     map[string]string `json:"params"`
	PGPassword string            `json:"pg_password,omitempty"`
}

func (s *Service) seal(id string, st state) ([]byte, error) {
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	return s.deps.Box.Seal(raw, "library-install:"+id)
}

func (s *Service) open(r db.LibraryInstall) (state, error) {
	var st state
	if len(r.Params) == 0 {
		return state{Params: map[string]string{}}, nil
	}
	raw, err := s.deps.Box.Open(r.Params, "library-install:"+r.ID)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if st.Params == nil {
		st.Params = map[string]string{}
	}
	return st, nil
}

func (s *Service) row(ctx context.Context, id string) (db.LibraryInstall, error) {
	r, err := s.deps.Store.Q.GetLibraryInstall(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.NodeID != store.LocalNode {
		return r, ErrNotFound
	}
	return r, err
}

func (s *Service) FailStale(ctx context.Context) error {
	return s.deps.Store.Q.FailStaleLibraryInstalls(ctx, store.Now())
}

func (s *Service) setStatus(ctx context.Context, id, status, msg string) {
	ctx = context.WithoutCancel(ctx)
	store.LogErr("library install status", s.deps.Store.Q.SetLibraryInstallStatus(ctx, db.SetLibraryInstallStatusParams{Status: status, Error: msg, UpdatedAt: store.Now(), ID: id}))
	s.changed(id)
}

func (s *Service) begin(ctx context.Context, id string, to string, from ...string) (db.LibraryInstall, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return r, "", err
	}
	if !slices.Contains(from, r.Status) {
		return r, "", ErrBusy
	}
	if err := s.deps.Store.Q.SetLibraryInstallStatus(ctx, db.SetLibraryInstallStatusParams{Status: to, Error: "", UpdatedAt: store.Now(), ID: id}); err != nil {
		return r, "", err
	}
	prev := r.Status
	r.Status = to
	return r, prev, nil
}

func (s *Service) restore(ctx context.Context, p jobParams, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[p.ID] {
		delete(s.pending, p.ID)
		msg = strings.TrimSuffix(errPasswordPending.Error()+": "+msg, ": ")
	}
	s.setStatus(ctx, p.ID, cmp.Or(p.Prev, StatusInstalled), msg)
}

func (s *Service) canceled(ctx context.Context, j *jobs.Job) {
	var p jobParams
	if err := json.Unmarshal(j.Params, &p); err != nil || p.ID == "" {
		return
	}
	if p.Prev == "" {
		if r, err := s.row(ctx, p.ID); j.Kind == JobInstall || err == nil && r.StackID == "" {
			p.Prev = StatusFailed
		}
	}
	msg := ""
	if p.Prev == StatusFailed {
		msg = j.Error
	}
	s.restore(ctx, p, msg)
}

func (s *Service) SetJob(ctx context.Context, id, jobID string) {
	store.LogErr("library install job", s.deps.Store.Q.SetLibraryInstallJob(context.WithoutCancel(ctx), db.SetLibraryInstallJobParams{JobID: jobID, UpdatedAt: store.Now(), ID: id}))
	s.changed(id)
}

func (s *Service) allocatePort(ctx context.Context) (int, error) {
	rows, err := s.deps.Store.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, r := range rows {
		used[int(r.Port)] = true
	}
	for p := portFirst; p <= portLast; p++ {
		if !used[p] && s.deps.PortFree(p) {
			return p, nil
		}
	}
	return 0, errors.New("no free port in 30000-39999")
}

func dbName(name string) string { return strings.ReplaceAll(name, "-", "_") }

func appURL(domain string, tls bool, port int) string {
	switch {
	case domain != "" && tls:
		return "https://" + domain
	case domain != "":
		return "http://" + domain
	}
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

func (s *Service) pgConn(ctx context.Context, instance, database, password string, pooled bool) (PgConn, error) {
	inst, err := s.deps.PG.Get(ctx, instance)
	if err != nil {
		return PgConn{}, err
	}
	return connOf(inst, database, password, pooled), nil
}

func connOf(inst *postgres.PgInstance, database, password string, pooled bool) PgConn {
	c := PgConn{Host: inst.Container, Database: database, User: database, Password: password, Network: inst.Network}
	if pooled {
		c.Pooler = postgres.PoolerName(inst.Name)
	}
	return c
}

func (s *Service) poolerReady(ctx context.Context, instance string) error {
	if err := s.deps.PG.PoolerReady(ctx, instance); err != nil {
		return invalid("pooled", "%s", err.Error())
	}
	return nil
}

type renderInput struct {
	name, domain string
	tls          bool
	port         int
	params       map[string]string
	pg           *PgConn
	logs         string
}

func renderFiles(m *LibraryManifest, in renderInput) stacks.Files {
	vals := map[string]string{}
	for k, v := range in.params {
		vals[k] = v
	}
	vals["INGREST_APP"] = in.name
	vals["INGREST_DOMAIN"] = in.domain
	vals["INGREST_URL"] = appURL(in.domain, in.tls, in.port)
	vals["INGREST_PORT"] = strconv.Itoa(in.port)
	if m.WebLogs {
		vals["INGREST_WEB_LOGS"] = in.logs
	}
	for k, v := range resourceEnv(m, hostres.ReadMemory(), hostres.CPUs()) {
		vals[k] = v
	}
	if in.pg != nil {
		for k, v := range pgEnv(*in.pg) {
			vals[k] = v
		}
	}
	return stacks.Files{Compose: m.Compose, Env: renderEnv(vals)}
}

func (s *Service) runtimes(ctx context.Context) []string {
	if s.deps.Runtimes == nil {
		return nil
	}
	return s.deps.Runtimes(ctx)
}

func resourceEnv(m *LibraryManifest, mem hostres.Memory, cpus int) map[string]string {
	floor := int64(m.Requirements.Memory) * hostres.MiB
	if floor == 0 {
		floor = 256 * hostres.MiB
	}
	limit := floor
	if mem.Total > 0 {
		limit = max(min(mem.Total/4, 4096*hostres.MiB), floor)
	}
	return map[string]string{
		"INGREST_CPUS":   strconv.FormatFloat(float64(hostres.CPUShare(cpus, 0.5, 0.5))/1e9, 'f', -1, 64),
		"INGREST_MEMORY": strconv.FormatInt(limit/hostres.MiB, 10) + "m",
	}
}
