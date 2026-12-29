package library

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/stacks"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const masked = "********"

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)

type Logger = postgres.Logger

type prepared struct {
	m        *LibraryManifest
	raw      string
	catalog  string
	name     string
	domain   string
	runtime  string
	pg       *postgres.PgInstance
	pooled   bool
	storage  string
	params   map[string]string
	pgDB     string
	appTitle string
}

func normDomain(field, d string) (string, error) {
	d = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
	if d != "" && !domainRe.MatchString(d) {
		return "", invalid(field, "not a valid domain name")
	}
	return d, nil
}

func (s *Service) prepare(ctx context.Context, in LibraryInstallInput) (*prepared, error) {
	m, title, err := s.manifest(ctx, in.Catalog, in.Slug)
	if err != nil {
		return nil, err
	}
	raw, err := s.manifestRaw(ctx, in.Catalog, in.Slug)
	if err != nil {
		return nil, err
	}
	if err := m.Validate(ctx, in.Catalog != CatalogLocal); err != nil {
		return nil, err
	}
	p := &prepared{m: m, raw: raw, catalog: in.Catalog, name: strings.TrimSpace(in.Name), appTitle: title}
	if !slugRe.MatchString(p.name) {
		return nil, invalid("name", "lowercase letters, digits and dashes, up to 40 characters")
	}
	if p.domain, err = normDomain("domain", in.Domain); err != nil {
		return nil, err
	}
	if p.domain != "" && m.Web == nil {
		return nil, invalid("domain", "the app has no web interface")
	}
	if err := s.nameFree(ctx, p.name, p.domain); err != nil {
		return nil, err
	}
	if in.TLS && p.domain == "" {
		return nil, invalid("tls", "a certificate needs a domain")
	}
	if in.Shield && p.domain == "" {
		return nil, invalid("shield", "Shield protects the site of a domain")
	}
	kinds := s.runtimes(ctx)
	if m.NeedsPostgres() {
		if in.Postgres == "" {
			return nil, invalid("postgres", "the app needs a managed PostgreSQL instance")
		}
		inst, err := s.deps.PG.Get(ctx, in.Postgres)
		if err != nil {
			return nil, invalid("postgres", "instance not found")
		}
		if inst.Kind != postgres.KindManaged || inst.Network == "" {
			return nil, invalid("postgres", "choose a managed instance; apps join its container network")
		}
		if inst.State != "running" {
			return nil, invalid("postgres", "instance %s is %s", inst.Name, inst.State)
		}
		if in.Runtime != "" && in.Runtime != inst.Runtime {
			return nil, invalid("runtime", "the app must run on %s like PostgreSQL instance %s", inst.Runtime, inst.Name)
		}
		if in.Pooled {
			if err := s.poolerReady(ctx, inst.ID); err != nil {
				return nil, err
			}
		}
		p.pg, p.runtime, p.pgDB, p.pooled = inst, inst.Runtime, dbName(p.name), in.Pooled
	} else {
		if in.Pooled {
			return nil, invalid("pooled", "the app does not use PostgreSQL")
		}
		p.runtime = in.Runtime
		if p.runtime == "" && len(kinds) > 0 {
			p.runtime = kinds[0]
		}
	}
	if !slices.Contains(kinds, p.runtime) {
		return nil, invalid("runtime", "no %s runtime available", cmp.Or(p.runtime, "container"))
	}
	if in.Storage != "" {
		list, err := s.deps.Backups.Storages(ctx)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(list, func(st backups.BackupStorage) bool { return st.ID == in.Storage }) {
			return nil, invalid("backup_storage", "storage not found")
		}
		p.storage = in.Storage
	}
	if p.params, err = m.ResolveParams(in.Params, nil); err != nil {
		return nil, err
	}
	return p, nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Service) nameFree(ctx context.Context, name, domain string) error {
	rows, err := s.deps.Store.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rows, func(r db.LibraryInstall) bool { return r.Name == name }) {
		return invalid("name", "an app named %s is installed", name)
	}
	if entries, err := filepath.Glob(filepath.Join(s.deps.Stacks.Root(), name, "*")); err == nil && len(entries) > 0 {
		return invalid("name", "stack directory %s exists, kept from an earlier install with its data: remove it or choose another name", filepath.Join(s.deps.Stacks.Root(), name))
	}
	if taken, err := s.siteTaken(ctx, name, domain); err != nil || taken {
		return cmp.Or(err, invalid("name", "a site named %s exists: choose another name", name))
	}
	return nil
}

func (s *Service) newDomain(ctx context.Context, r db.LibraryInstall, m *LibraryManifest, raw string) (string, error) {
	domain, err := normDomain("domain", raw)
	if err != nil {
		return "", err
	}
	if domain != "" && m.Web == nil {
		return "", invalid("domain", "the app has no web interface")
	}
	return domain, s.domainFree(ctx, r, domain)
}

func (s *Service) domainFree(ctx context.Context, r db.LibraryInstall, domain string) error {
	if r.SiteID != "" {
		return nil
	}
	if taken, err := s.siteTaken(ctx, r.Name, domain); err != nil || taken {
		return cmp.Or(err, invalid("domain", "a site named %s exists: rename or remove it to give the app a domain", r.Name))
	}
	return nil
}

func (s *Service) siteTaken(ctx context.Context, name, domain string) (bool, error) {
	if domain == "" || s.deps.SiteFree == nil {
		return false, nil
	}
	err := s.deps.SiteFree(ctx, name)
	if errors.Is(err, ErrSiteTaken) {
		return true, nil
	}
	return false, err
}

func maskedParams(m *LibraryManifest, vals map[string]string) map[string]string {
	sec := secretKeys(m)
	out := make(map[string]string, len(vals))
	for k, v := range vals {
		if sec[k] && v != "" {
			v = masked
		}
		out[k] = v
	}
	return out
}

func (s *Service) Plan(ctx context.Context, in LibraryInstallInput) (*LibraryPlan, error) {
	p, err := s.prepare(ctx, in)
	if err != nil {
		return nil, err
	}
	port, err := s.allocatePort(ctx)
	if err != nil {
		return nil, err
	}
	var pg *PgConn
	if p.pg != nil {
		c := connOf(p.pg, p.pgDB, masked, p.pooled)
		pg = &c
	}
	files := renderFiles(p.m, renderInput{name: p.name, domain: p.domain, tls: in.TLS, port: port, params: maskedParams(p.m, p.params), pg: pg, logs: s.deps.WebLogs})
	plan := &LibraryPlan{Compose: files.Compose, Env: files.Env, Port: port, URL: appURL(p.domain, in.TLS, port), Images: []string{}, Warnings: []string{}}
	real := renderFiles(p.m, renderInput{name: p.name, domain: p.domain, tls: in.TLS, port: port, params: p.params, pg: pg, logs: s.deps.WebLogs})
	if err := cmp.Or(s.checkRendered(ctx, p.m, p.name, real, nil), s.checkSubnets(ctx, p.name, real, nil)); err != nil {
		return nil, err
	}
	if proj, err := stacks.LoadProject(ctx, p.name, filepath.Join(s.deps.Stacks.Root(), p.name), real); err == nil {
		for _, svc := range proj.Services {
			if svc.Image != "" && !slices.Contains(plan.Images, svc.Image) {
				plan.Images = append(plan.Images, svc.Image)
			}
		}
		sort.Strings(plan.Images)
	}
	step := func(kind string, kv ...string) {
		vars := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			vars[kv[i]] = kv[i+1]
		}
		plan.Steps = append(plan.Steps, LibraryStep{Kind: kind, Vars: vars})
	}
	step("pull", "count", strconv.Itoa(len(plan.Images)))
	if p.pg != nil {
		step("postgres", "database", p.pgDB, "instance", p.pg.Name)
		if p.pooled {
			step("pooler", "host", postgres.PoolerName(p.pg.Name), "port", strconv.Itoa(postgres.PoolerPort))
		}
	}
	step("stack", "name", p.name, "dir", filepath.Join(s.deps.Stacks.Root(), p.name), "runtime", p.runtime, "port", strconv.Itoa(port))
	if h := p.m.Hooks.PostInstall; h != nil {
		step("hook", "service", h.Service, "command", h.Command)
	}
	if p.domain != "" {
		step("site", "domain", p.domain, "port", strconv.Itoa(port), "websocket", strconv.FormatBool(p.m.Web.WebSocket))
		if in.TLS {
			step("tls", "domain", p.domain)
		}
		if in.Shield {
			step("shield")
		}
	}
	if p.storage != "" {
		if srcs := p.backupSources(s.deps.Stacks.Root(), nil); len(srcs) > 0 {
			step("backup", "name", "app-"+p.name, "sources", strconv.Itoa(len(srcs)))
		} else {
			plan.Warnings = append(plan.Warnings, "no_backup")
		}
	}
	if p.m.Web == nil {
		plan.Warnings = append(plan.Warnings, "no_web")
	}
	if p.domain == "" && p.m.Web != nil {
		plan.Warnings = append(plan.Warnings, "local_only")
	}
	return plan, nil
}

func (p *prepared) backupSources(root string, volumeNames map[string]string) []backups.BackupSource {
	var out []backups.BackupSource
	for _, v := range p.m.Backup.Volumes {
		name := p.name + "_" + v
		if n := volumeNames[v]; n != "" {
			name = n
		}
		out = append(out, backups.BackupSource{Kind: "volume", Runtime: p.runtime, Volume: name})
	}
	for _, path := range p.m.Backup.Paths {
		out = append(out, backups.BackupSource{Kind: "path", Path: filepath.Join(root, p.name, path)})
	}
	if p.pg != nil {
		out = append(out, backups.BackupSource{Kind: "pg", Instance: p.pg.ID, Database: p.pgDB})
	}
	return out
}

func (s *Service) Install(ctx context.Context, in LibraryInstallInput) (string, jobParams, error) {
	p, err := s.prepare(ctx, in)
	if err != nil {
		return "", jobParams{}, err
	}
	return s.insert(ctx, p, in)
}

func (s *Service) insert(ctx context.Context, p *prepared, in LibraryInstallInput) (string, jobParams, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.catalog == CatalogLocal {
		if _, err := s.LocalManifest(ctx, p.m.Slug); err != nil {
			return "", jobParams{}, err
		}
	}
	port, err := s.allocatePort(ctx)
	if err != nil {
		return "", jobParams{}, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	sealed, err := s.seal(id, state{Params: p.params})
	if err != nil {
		return "", jobParams{}, err
	}
	pgID := ""
	if p.pg != nil {
		pgID = p.pg.ID
	}
	now := store.Now()
	err = s.deps.Store.Q.InsertLibraryInstall(ctx, db.InsertLibraryInstallParams{
		ID: id, NodeID: store.LocalNode, Name: p.name, CatalogID: p.catalog, Slug: p.m.Slug, Version: p.m.Version, Manifest: p.raw,
		Params: sealed, Domain: p.domain, Port: int64(port), Runtime: p.runtime, PgInstance: pgID, PgPooled: boolInt(p.pooled), Status: StatusInstalling, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			return "", jobParams{}, invalid("name", "an app named %s is installed", p.name)
		}
		return "", jobParams{}, err
	}
	s.changed(id)
	return p.name, jobParams{ID: id, Prev: StatusFailed, TLS: in.TLS, Shield: in.Shield, Storage: p.storage}, nil
}

type resources struct {
	stack, site, pgDB, backup string
}

func (s *Service) saveResources(ctx context.Context, id string, r resources) error {
	return s.deps.Store.Q.SetLibraryInstallResources(ctx, db.SetLibraryInstallResourcesParams{StackID: r.stack, SiteID: r.site, PgDatabase: r.pgDB, BackupSet: r.backup, UpdatedAt: store.Now(), ID: id})
}

func (s *Service) RunInstall(ctx context.Context, log Logger, actor string, p jobParams) (err error) {
	r, err := s.row(ctx, p.ID)
	if err != nil {
		return err
	}
	var res resources
	defer func() {
		if err == nil {
			return
		}
		cctx := context.WithoutCancel(ctx)
		log.Logf("Install failed: %v", err)
		kept, cerr := s.cleanup(cctx, log, actor, r, res, removal{volumes: true, database: true, backups: true})
		if cerr != nil {
			err = fmt.Errorf("%w; not removed: %w", err, cerr)
		}
		if rerr := s.saveResources(cctx, r.ID, kept); rerr != nil {
			err = errors.Join(err, rerr)
		}
		s.setStatus(cctx, r.ID, StatusFailed, err.Error())
	}()
	m, err := ParseManifest([]byte(r.Manifest))
	if err != nil {
		return err
	}
	st, err := s.open(r)
	if err != nil {
		return err
	}
	var pg *PgConn
	if r.PgInstance != "" {
		name := dbName(r.Name)
		log.Logf("Creating database and role %s", name)
		creds, err := s.deps.PG.CreateDatabase(ctx, r.PgInstance, postgres.PgDatabaseInput{Name: name})
		if err != nil {
			return fmt.Errorf("database: %w", err)
		}
		res.pgDB = name
		if err := s.saveResources(ctx, r.ID, res); err != nil {
			return err
		}
		if st.PGPassword, err = s.firstPassword(ctx, r.ID, creds.Password); err != nil {
			return err
		}
		c, err := s.pgConn(ctx, r.PgInstance, name, st.PGPassword, r.PgPooled != 0)
		if err != nil {
			return err
		}
		pg = &c
	}
	files := renderFiles(m, renderInput{name: r.Name, domain: r.Domain, tls: p.TLS, port: int(r.Port), params: st.Params, pg: pg, logs: s.deps.WebLogs})
	if err := cmp.Or(s.checkRendered(ctx, m, r.Name, files, nil), s.checkSubnets(ctx, r.Name, files, nil)); err != nil {
		return err
	}
	log.Logf("Creating stack %s", r.Name)
	d, vid, err := s.deps.Stacks.Create(ctx, stacks.StackCreate{Name: r.Name, Runtime: r.Runtime, Files: files}, actor)
	if err != nil {
		return fmt.Errorf("stack: %w", err)
	}
	res.stack = d.ID
	if err := s.saveResources(ctx, r.ID, res); err != nil {
		return err
	}
	if err := s.startStack(ctx, log, d.ID, vid, m.Hooks.PostInstall); err != nil {
		return err
	}
	var warns []string
	if r.Domain != "" && m.Web != nil {
		log.Logf("Creating site %s", r.Domain)
		res.site, err = s.deps.EnsureSite(ctx, SiteRef{Name: r.Name, Domain: r.Domain, Address: fmt.Sprintf("127.0.0.1:%d", r.Port), TLS: p.TLS, MaxBodySize: m.Web.MaxBodySize, ReadTimeout: m.Web.ReadTimeout, Actor: actor})
		if err != nil {
			return fmt.Errorf("site: %w", err)
		}
		if err := s.saveResources(ctx, r.ID, res); err != nil {
			return err
		}
		if p.Shield && s.deps.SiteShield != nil {
			if err := s.deps.SiteShield(ctx, res.site, true); err != nil {
				warns = append(warns, "Shield was not turned on: "+err.Error())
			}
		}
	}
	if p.Storage != "" {
		res.backup, err = s.createBackupSet(ctx, log, r, m, res.pgDB, files, p.Storage)
		if err != nil {
			warns = append(warns, "the backup set was not created: "+err.Error())
		}
	}
	if err := s.saveResources(ctx, r.ID, res); err != nil {
		return err
	}
	if pg != nil {
		if _, now, err := s.state(ctx, r.ID); err == nil && now.PGPassword != st.PGPassword {
			warns = append(warns, "the database password changed during the install: run configure to apply it")
		}
	}
	msg := ""
	if len(warns) > 0 {
		msg = "installed, but " + strings.Join(warns, "; ")
		log.Logf("%s", msg)
	}
	s.setStatus(ctx, r.ID, StatusInstalled, msg)
	log.Logf("Installed %s %s", m.Name, m.Version)
	return nil
}

func (s *Service) createBackupSet(ctx context.Context, log Logger, r db.LibraryInstall, m *LibraryManifest, pgDB string, files stacks.Files, storage string) (string, error) {
	prep := &prepared{m: m, name: r.Name, runtime: r.Runtime, pgDB: pgDB}
	if r.PgInstance != "" {
		prep.pg = &postgres.PgInstance{ID: r.PgInstance}
	}
	srcs := prep.backupSources(s.deps.Stacks.Root(), volumeNames(ctx, r.Name, filepath.Join(s.deps.Stacks.Root(), r.Name), files))
	if len(srcs) == 0 {
		return "", nil
	}
	set, err := s.deps.Backups.CreateSet(ctx, backups.BackupSetInput{Name: "app-" + r.Name, Spec: backups.BackupSetSpec{
		Sources: srcs, Storages: []string{storage}, Schedule: "@daily", Keep: backups.BackupKeep{Daily: 7, Weekly: 4, Monthly: 3},
	}})
	if err != nil {
		return "", err
	}
	log.Logf("Backup set %s created", set.Name)
	return set.ID, nil
}

func (s *Service) startStack(ctx context.Context, log Logger, id, vid string, hook *LibraryHook) error {
	release, err := s.deps.Stacks.Hold(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	if err := s.deps.Stacks.RunApply(ctx, log, stacks.JobParams{StackID: id, VersionID: vid}); err != nil {
		return fmt.Errorf("compose up: %w", err)
	}
	if hook != nil {
		log.Logf("Post-install hook in %s", hook.Service)
		if err := s.deps.Stacks.Exec(ctx, log, id, hook.Service, hook.Command); err != nil {
			return fmt.Errorf("post-install hook: %w", err)
		}
	}
	return nil
}

func volumeNames(ctx context.Context, name, dir string, f stacks.Files) map[string]string {
	out := map[string]string{}
	proj, err := stacks.LoadProject(ctx, name, dir, f)
	if err != nil {
		return out
	}
	for k, v := range proj.Volumes {
		if v.Name != "" && !bool(v.External) {
			out[k] = v.Name
		}
	}
	return out
}

type removal struct{ volumes, database, backups bool }

func (s *Service) cleanup(ctx context.Context, log Logger, actor string, r db.LibraryInstall, res resources, rm removal) (resources, error) {
	kept := res
	var failed error
	gone := func(what string, err error) bool {
		if err == nil {
			return true
		}
		log.Logf("%s kept: %v", what, err)
		if failed == nil {
			failed = fmt.Errorf("%s: %w", strings.ToLower(what), err)
		} else {
			failed = fmt.Errorf("%w; %s: %w", failed, strings.ToLower(what), err)
		}
		return false
	}
	if res.backup != "" && rm.backups && gone("Backup set", s.deleteSet(ctx, res.backup)) {
		kept.backup = ""
	}
	if res.site != "" && gone("Site", s.deps.DeleteSite(ctx, res.site, actor)) {
		kept.site = ""
	}
	if res.pgDB != "" && rm.database && r.PgInstance != "" && gone("Database", s.dropDatabase(ctx, log, actor, r.PgInstance, res.pgDB)) {
		kept.pgDB = ""
	}
	if res.stack == "" {
		return kept, failed
	}
	if failed != nil {
		log.Logf("Stack %s kept until the rest is removed", r.Name)
		return kept, failed
	}
	if gone("Stack", s.removeStack(ctx, log, res.stack, rm.volumes)) {
		kept.stack = ""
		if !rm.volumes {
			log.Logf("Stack directory %s kept with its data", filepath.Join(s.deps.Stacks.Root(), r.Name))
		}
	}
	return kept, failed
}

func (s *Service) deleteSet(ctx context.Context, id string) error {
	if _, err := s.deps.Backups.DeleteSet(ctx, id); err != nil && !errors.Is(err, backups.ErrNotFound) {
		return err
	}
	return nil
}

func (s *Service) removeStack(ctx context.Context, log Logger, id string, volumes bool) error {
	release, err := s.deps.Stacks.Hold(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	if err := s.deps.Stacks.RunDelete(ctx, log, stacks.JobParams{StackID: id, Volumes: volumes, Purge: volumes}); err != nil && !errors.Is(err, stacks.ErrNotFound) {
		return err
	}
	return nil
}

func pgGone(err error) bool {
	return errors.Is(err, postgres.ErrNotFound) || errors.Is(err, postgres.ErrMissing)
}

func (s *Service) dropDatabase(ctx context.Context, log Logger, actor, instance, name string) error {
	dp, err := s.deps.PG.PrepareDrop(ctx, instance, name, false, actor)
	if err == nil {
		err = s.deps.PG.RunDrop(ctx, log, *dp)
	}
	if err != nil && !pgGone(err) {
		return err
	}
	if err := s.deps.PG.DropRole(ctx, instance, name); err != nil && !pgGone(err) {
		return fmt.Errorf("role: %w", err)
	}
	return nil
}

func (s *Service) PrepareUninstall(ctx context.Context, id string, in LibraryUninstall) (string, jobParams, error) {
	r, prev, err := s.begin(ctx, id, StatusRemoving, StatusInstalled, StatusFailed)
	if err != nil {
		return "", jobParams{}, err
	}
	s.changed(id)
	return r.Name, jobParams{ID: id, Prev: prev, Volumes: in.Volumes, Database: in.Database, Backups: in.Backups}, nil
}

func (s *Service) RunUninstall(ctx context.Context, log Logger, actor string, p jobParams) error {
	r, err := s.row(ctx, p.ID)
	if err != nil {
		return err
	}
	res := resources{stack: r.StackID, site: r.SiteID, pgDB: r.PgDatabase, backup: r.BackupSet}
	log.Logf("Uninstalling %s", r.Name)
	kept, err := s.cleanup(ctx, log, actor, r, res, removal{volumes: p.Volumes, database: p.Database, backups: p.Backups})
	if err != nil {
		err = fmt.Errorf("not removed: %w", err)
		if serr := s.saveResources(context.WithoutCancel(ctx), r.ID, kept); serr != nil {
			err = errors.Join(err, serr)
		}
		s.setStatus(ctx, r.ID, StatusFailed, err.Error())
		return err
	}
	if err := s.deps.Store.Q.DeleteLibraryInstall(context.WithoutCancel(ctx), r.ID); err != nil {
		s.setStatus(ctx, r.ID, StatusFailed, err.Error())
		return err
	}
	s.changed(r.ID)
	return nil
}

type nextState struct {
	Manifest string            `json:"manifest"`
	Prev     string            `json:"prev"`
	Params   map[string]string `json:"params"`
	Domain   string            `json:"domain"`
	Pooled   bool              `json:"pooled"`
}

func (s *Service) sealNext(id string, n nextState) ([]byte, error) {
	raw, err := json.Marshal(n)
	if err != nil {
		return nil, err
	}
	return s.deps.Box.Seal(raw, "library-next:"+id)
}

func (s *Service) openNext(id string, b []byte) (nextState, error) {
	var n nextState
	raw, err := s.deps.Box.Open(b, "library-next:"+id)
	if err != nil {
		return n, err
	}
	return n, json.Unmarshal(raw, &n)
}

func (s *Service) next(ctx context.Context, r db.LibraryInstall, mode string, cfg *LibraryConfigure) (nextState, *LibraryManifest, error) {
	st, err := s.open(r)
	if err != nil {
		return nextState{}, nil, err
	}
	n := nextState{Manifest: r.Manifest, Prev: r.PrevManifest, Domain: r.Domain, Pooled: r.PgPooled != 0}
	switch mode {
	case "upgrade":
		raw, err := s.manifestRaw(ctx, r.CatalogID, r.Slug)
		if errors.Is(err, ErrNotFound) {
			return n, nil, invalid("version", "the app is no longer in its catalog")
		}
		if err != nil {
			return n, nil, err
		}
		n.Manifest, n.Prev = raw, r.Manifest
	case "rollback":
		if r.PrevManifest == "" {
			return n, nil, invalid("version", "no previous version to roll back to")
		}
		n.Manifest, n.Prev = r.PrevManifest, r.Manifest
	}
	m, err := ParseManifest([]byte(n.Manifest))
	if err != nil {
		return n, nil, err
	}
	if mode == "upgrade" && !versionLess(r.Version, m.Version) {
		return n, nil, invalid("version", "already at %s, the catalog offers %s", r.Version, m.Version)
	}
	if mode == "upgrade" {
		if err := m.Validate(ctx, r.CatalogID != CatalogLocal); err != nil {
			return n, nil, err
		}
	}
	var in map[string]any
	if cfg != nil {
		in = cfg.Params
		if cfg.Domain != nil {
			if n.Domain, err = s.newDomain(ctx, r, m, *cfg.Domain); err != nil {
				return n, nil, err
			}
		}
		if cfg.Pooled != nil {
			if *cfg.Pooled && r.PgDatabase == "" {
				return n, nil, invalid("pooled", "the app does not use PostgreSQL")
			}
			n.Pooled = *cfg.Pooled
		}
	}
	if n.Pooled {
		if err := s.poolerReady(ctx, r.PgInstance); err != nil {
			return n, nil, err
		}
	}
	if n.Params, err = m.ResolveParams(in, st.Params); err != nil {
		return n, nil, err
	}
	return n, m, nil
}

func (s *Service) files(ctx context.Context, r db.LibraryInstall, m *LibraryManifest, n nextState) (stacks.Files, error) {
	st, err := s.open(r)
	if err != nil {
		return stacks.Files{}, err
	}
	var pg *PgConn
	if r.PgInstance != "" && r.PgDatabase != "" {
		c, err := s.pgConn(ctx, r.PgInstance, r.PgDatabase, st.PGPassword, n.Pooled)
		if err != nil {
			return stacks.Files{}, err
		}
		pg = &c
	}
	files := renderFiles(m, renderInput{name: r.Name, domain: n.Domain, tls: s.siteTLS(ctx, r), port: int(r.Port), params: n.Params, pg: pg, logs: s.deps.WebLogs})
	var deployed *stacks.StackFiles
	if r.StackID != "" {
		if deployed, err = s.deps.Stacks.Files(ctx, r.StackID); err != nil {
			return stacks.Files{}, err
		}
	}
	if err := s.checkRendered(ctx, m, r.Name, files, deployed); err != nil {
		return stacks.Files{}, err
	}
	if n.Manifest != r.PrevManifest {
		if err := s.checkSubnets(ctx, r.Name, files, deployed); err != nil {
			return stacks.Files{}, err
		}
	}
	return files, nil
}

func (s *Service) checkSubnets(ctx context.Context, name string, files stacks.Files, deployed *stacks.StackFiles) error {
	dir := filepath.Join(s.deps.Stacks.Root(), name)
	proj, err := stacks.LoadProject(ctx, name, dir, files)
	if err != nil {
		return invalid("compose", "%s", err.Error())
	}
	var old *types.Project
	if deployed != nil {
		if old, err = stacks.LoadStack(ctx, name, dir, deployed); err != nil {
			return invalid("compose", "%s", err.Error())
		}
	}
	return subnetPolicy(proj, old)
}

func (s *Service) checkRendered(ctx context.Context, m *LibraryManifest, name string, files stacks.Files, deployed *stacks.StackFiles) error {
	return m.CheckRendered(ctx, name, filepath.Join(s.deps.Stacks.Root(), name), s.deps.WebLogs, files, deployed)
}

func (s *Service) siteTLS(ctx context.Context, r db.LibraryInstall) bool {
	f, err := s.deps.Stacks.Files(ctx, r.StackID)
	if err != nil {
		return false
	}
	vals, err := stacks.ParseEnv(f.Simple().Env)
	return err == nil && strings.HasPrefix(vals["INGREST_URL"], "https://")
}

func (s *Service) Change(ctx context.Context, id, mode string, cfg *LibraryConfigure) (*LibraryChange, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.StackID == "" {
		return nil, invalid("status", "the app is not installed")
	}
	n, m, err := s.next(ctx, r, mode, cfg)
	if err != nil {
		return nil, err
	}
	files, err := s.files(ctx, r, m, n)
	if err != nil {
		return nil, err
	}
	_, next, err := s.withSimple(ctx, r.StackID, files)
	if err != nil {
		return nil, err
	}
	plan, err := s.deps.Stacks.Plan(ctx, r.StackID, next)
	if err != nil {
		return nil, err
	}
	out := &LibraryChange{From: r.Version, To: m.Version, Services: plan.Services, Diff: plan.Diff, Changes: plan.Changes, Valid: plan.Valid, Error: plan.Error, Backup: r.BackupSet != ""}
	if h := m.Hooks.PreUpgrade; h != nil && mode == "upgrade" {
		out.LibraryHook = h.Service + ": " + h.Command
	}
	return out, nil
}

func (s *Service) withSimple(ctx context.Context, id string, files stacks.Files) (*stacks.StackFiles, stacks.StackBundle, error) {
	cur, err := s.deps.Stacks.Files(ctx, id)
	if err != nil {
		return nil, stacks.StackBundle{}, err
	}
	next, err := cur.WithSimple(files)
	return cur, next, err
}

func (s *Service) PrepareChange(ctx context.Context, id, mode string, cfg *LibraryConfigure, backup bool) (string, jobParams, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", jobParams{}, err
	}
	if r.Status != StatusInstalled || r.StackID == "" {
		return "", jobParams{}, ErrBusy
	}
	n, _, err := s.next(ctx, r, mode, cfg)
	if err != nil {
		return "", jobParams{}, err
	}
	sealed, err := s.sealNext(id, n)
	if err != nil {
		return "", jobParams{}, err
	}
	_, prev, err := s.begin(ctx, id, StatusUpgrading, StatusInstalled)
	if err != nil {
		return "", jobParams{}, err
	}
	s.changed(id)
	return r.Name, jobParams{ID: id, Prev: prev, Mode: mode, Next: sealed, Backup: backup && r.BackupSet != ""}, nil
}

func (s *Service) RunChange(ctx context.Context, log Logger, actor string, p jobParams) (err error) {
	r, err := s.row(ctx, p.ID)
	if err != nil {
		return err
	}
	used := r
	defer func() {
		if err != nil {
			s.fail(context.WithoutCancel(ctx), r.ID, used, err)
		}
	}()
	n, err := s.openNext(r.ID, p.Next)
	if err != nil {
		return err
	}
	m, err := ParseManifest([]byte(n.Manifest))
	if err != nil {
		return err
	}
	release, err := s.deps.Stacks.Hold(ctx, r.StackID)
	if err != nil {
		return err
	}
	defer release()
	files, err := s.files(ctx, r, m, n)
	if err != nil {
		return err
	}
	if _, _, err := s.withSimple(ctx, r.StackID, files); err != nil {
		return err
	}
	if h := m.Hooks.PreUpgrade; h != nil && p.Mode == "upgrade" {
		log.Logf("Pre-upgrade hook in %s", h.Service)
		if err := s.deps.Stacks.Exec(ctx, log, r.StackID, h.Service, h.Command); err != nil {
			return fmt.Errorf("pre-upgrade hook: %w", err)
		}
	}
	if p.Backup {
		log.Logf("Backing up before the change")
		if err := s.deps.Backups.RunAndWait(ctx, r.BackupSet, actor, log); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	}
	if err := s.applyFiles(ctx, log, r, n, files, fmt.Sprintf("library %s %s", p.Mode, m.Version), actor); err != nil {
		return err
	}
	applied := n
	applied.Domain = r.Domain
	if err := s.commitRelease(ctx, r.ID, m.Version, applied); err != nil {
		return err
	}
	if err := s.moveSite(ctx, r, m, n, actor); err != nil {
		return err
	}
	used, err = s.settle(ctx, log, r.ID, used, m, n, actor)
	if err == nil {
		log.Logf("%s is at %s", r.Name, m.Version)
	}
	return err
}

func (s *Service) moveSite(ctx context.Context, r db.LibraryInstall, m *LibraryManifest, n nextState, actor string) error {
	if n.Domain == r.Domain {
		return nil
	}
	site := r.SiteID
	var err error
	switch {
	case n.Domain == "" && site != "":
		if err := s.deps.DeleteSite(ctx, site, actor); err != nil {
			return fmt.Errorf("site: %w", err)
		}
		site = ""
	case n.Domain != "" && m.Web != nil:
		if site, err = s.deps.EnsureSite(ctx, SiteRef{SiteID: site, Name: r.Name, Domain: n.Domain, Address: fmt.Sprintf("127.0.0.1:%d", r.Port), MaxBodySize: m.Web.MaxBodySize, ReadTimeout: m.Web.ReadTimeout, Actor: actor}); err != nil {
			return fmt.Errorf("site: %w", err)
		}
	}
	if err := s.saveResources(ctx, r.ID, resources{stack: r.StackID, site: site, pgDB: r.PgDatabase, backup: r.BackupSet}); err != nil {
		return err
	}
	return s.commitRelease(ctx, r.ID, m.Version, n)
}

func (s *Service) settle(ctx context.Context, log Logger, id string, used db.LibraryInstall, m *LibraryManifest, n nextState, actor string) (db.LibraryInstall, error) {
	for attempt := 0; ; attempt++ {
		fresh, done, err := s.finish(ctx, id, used)
		if err != nil || done {
			return used, err
		}
		if attempt == maxPasswordReapply {
			return used, fmt.Errorf("%w: the password keeps changing, run configure again", errPasswordPending)
		}
		log.Logf("The database password changed during the change, applying it")
		files, err := s.files(ctx, fresh, m, n)
		if err != nil {
			return used, err
		}
		if err := s.applyFiles(ctx, log, fresh, n, files, "library database password", actor); err != nil {
			return used, err
		}
		used = fresh
	}
}

func (s *Service) applyFiles(ctx context.Context, log Logger, r db.LibraryInstall, n nextState, files stacks.Files, note, actor string) error {
	cur, next, err := s.withSimple(ctx, r.StackID, files)
	if err != nil {
		return err
	}
	_, vid, err := s.deps.Stacks.Save(ctx, r.StackID, stacks.StackApply{StackBundle: next, Base: cur.Hash, Note: note}, actor)
	if err != nil {
		return err
	}
	if vid == "" {
		log.Logf("Stack files unchanged")
		return nil
	}
	if err := s.applyVersion(ctx, log, r, vid, next); err != nil {
		log.Logf("Apply failed, restoring the previous files: %v", err)
		cctx := context.WithoutCancel(ctx)
		if _, rvid, rerr := s.deps.Stacks.Save(cctx, r.StackID, stacks.StackApply{StackBundle: cur.StackBundle, Base: next.Hash(), Note: "library revert"}, actor); rerr != nil {
			err = errors.Join(err, rerr, s.keepPooled(cctx, r, n))
		} else if rvid != "" {
			err = errors.Join(err, s.applyVersion(cctx, log, r, rvid, cur.StackBundle))
		}
		return err
	}
	return nil
}

func (s *Service) applyVersion(ctx context.Context, log Logger, r db.LibraryInstall, vid string, b stacks.StackBundle) error {
	mounts, err := s.mountPaths(ctx, r.Name, b.Simple())
	if err != nil {
		return err
	}
	return s.deps.Stacks.RunApply(ctx, log, stacks.JobParams{StackID: r.StackID, VersionID: vid, Mounts: mounts})
}

var errPasswordPending = errors.New("the new database password is stored, the stack is not updated yet")

const maxPasswordReapply = 3

func (s *Service) fail(ctx context.Context, id string, used db.LibraryInstall, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, moved, perr := s.passwordChanged(ctx, used)
	if perr != nil {
		slog.Warn("library password check", "install", id, "err", perr)
	}
	if (moved || s.pending[id]) && !errors.Is(err, errPasswordPending) {
		err = fmt.Errorf("%w: %w", errPasswordPending, err)
	}
	delete(s.pending, id)
	s.setStatus(ctx, id, StatusInstalled, err.Error())
}

func (s *Service) passwordChanged(ctx context.Context, used db.LibraryInstall) (db.LibraryInstall, bool, error) {
	r, now, err := s.state(ctx, used.ID)
	if err != nil {
		return r, false, err
	}
	was, err := s.open(used)
	if err != nil {
		return r, false, err
	}
	return r, now.PGPassword != was.PGPassword, nil
}

func (s *Service) finish(ctx context.Context, id string, used db.LibraryInstall) (db.LibraryInstall, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, moved, err := s.passwordChanged(ctx, used)
	if err != nil || moved {
		return r, false, err
	}
	delete(s.pending, id)
	s.setStatus(ctx, r.ID, StatusInstalled, "")
	return r, true, nil
}

func (s *Service) state(ctx context.Context, id string) (db.LibraryInstall, state, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return r, state{}, err
	}
	st, err := s.open(r)
	return r, st, err
}

func (s *Service) commitRelease(ctx context.Context, id, version string, n nextState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, st, err := s.state(ctx, id)
	if err != nil {
		return err
	}
	st.Params = n.Params
	sealed, err := s.seal(r.ID, st)
	if err != nil {
		return err
	}
	return s.deps.Store.Q.SetLibraryInstallRelease(ctx, db.SetLibraryInstallReleaseParams{Version: version, Manifest: n.Manifest, PrevManifest: n.Prev, Params: sealed, Domain: n.Domain, PgPooled: boolInt(n.Pooled), UpdatedAt: store.Now(), ID: r.ID})
}

func (s *Service) firstPassword(ctx context.Context, id, password string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, st, err := s.state(ctx, id)
	if err != nil || st.PGPassword != "" {
		return st.PGPassword, err
	}
	st.PGPassword = password
	sealed, err := s.seal(r.ID, st)
	if err != nil {
		return "", err
	}
	return password, s.deps.Store.Q.SetLibraryInstallParams(ctx, db.SetLibraryInstallParamsParams{Params: sealed, UpdatedAt: store.Now(), ID: r.ID})
}

func (s *Service) setPassword(ctx context.Context, id, password string) (busy bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, st, err := s.state(ctx, id)
	if err != nil {
		return false, err
	}
	st.PGPassword = password
	sealed, err := s.seal(r.ID, st)
	if err != nil {
		return false, err
	}
	if err := s.deps.Store.Q.SetLibraryInstallParams(ctx, db.SetLibraryInstallParamsParams{Params: sealed, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
		return false, err
	}
	if r.Status == StatusUpgrading {
		s.pending[id] = true
		return true, nil
	}
	return false, nil
}

func (s *Service) keepPooled(ctx context.Context, r db.LibraryInstall, n nextState) error {
	if !n.Pooled || r.PgPooled != 0 {
		return nil
	}
	return s.deps.Store.Q.SetLibraryInstallPooled(ctx, db.SetLibraryInstallPooledParams{PgPooled: 1, UpdatedAt: store.Now(), ID: r.ID})
}

func (s *Service) view(ctx context.Context, r db.LibraryInstall, latest map[string]string, catalogs map[string]string) LibraryInstall {
	v := LibraryInstall{
		ID: r.ID, Name: r.Name, Catalog: r.CatalogID, CatalogName: catalogs[r.CatalogID], Slug: r.Slug, Version: r.Version, Domain: r.Domain, Port: int(r.Port), Runtime: r.Runtime,
		StackID: r.StackID, SiteID: r.SiteID, PgInstance: r.PgInstance, PgDatabase: r.PgDatabase, PgPooled: r.PgPooled != 0, BackupSet: r.BackupSet, Status: r.Status, Error: r.Error, JobID: r.JobID,
		Params: map[string]string{}, Secrets: []string{}, Schema: []LibraryParam{}, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	if m, err := ParseManifest([]byte(r.Manifest)); err == nil {
		v.AppName, v.Icon, v.Category, v.Notes, v.Schema, v.Pooler = m.Name, m.Icon, m.Category, m.Notes, m.ParamList(), m.Pooler
		if m.Web != nil {
			v.Path = m.Web.Path
		}
		if st, err := s.open(r); err == nil {
			v.Params = describeParams(m, st.Params)
			for k, val := range st.Params {
				if _, ok := v.Params[k]; !ok && val != "" {
					v.Secrets = append(v.Secrets, k)
				}
			}
			sort.Strings(v.Secrets)
		}
	}
	if pm, err := ParseManifest([]byte(r.PrevManifest)); err == nil && r.PrevManifest != "" {
		v.Previous = pm.Version
	}
	if l := latest[r.CatalogID+"/"+r.Slug]; l != "" && l != r.Version && versionLess(r.Version, l) {
		v.Latest = l
	}
	tls := false
	if r.StackID != "" && r.Status == StatusInstalled {
		tls = s.siteTLS(ctx, r)
	}
	v.URL = appURL(r.Domain, tls, int(r.Port))
	return v
}

func (s *Service) Installs(ctx context.Context) ([]LibraryInstall, error) {
	rows, err := s.deps.Store.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	latest, catalogs, err := s.latest(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]LibraryInstall, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.view(ctx, r, latest, catalogs))
	}
	return out, nil
}

func (s *Service) Updates(ctx context.Context) ([]LibraryInstall, error) {
	list, err := s.Installs(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(i LibraryInstall) bool {
		return i.Latest == "" || i.Status != StatusInstalled
	}), nil
}

func (s *Service) Installed(ctx context.Context, id string) (*LibraryInstall, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	latest, catalogs, err := s.latest(ctx)
	if err != nil {
		return nil, err
	}
	v := s.view(ctx, r, latest, catalogs)
	return &v, nil
}

func (s *Service) latest(ctx context.Context) (map[string]string, map[string]string, error) {
	latest := map[string]string{}
	for slug, m := range s.builtin {
		latest[CatalogBuiltin+"/"+slug] = m.Version
	}
	rows, err := s.deps.Store.Q.ListLibraryApps(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		latest[r.CatalogID+"/"+r.Slug] = r.Version
	}
	cats, err := s.deps.Store.Q.ListLibraryCatalogs(ctx, store.LocalNode)
	if err != nil {
		return nil, nil, err
	}
	names := map[string]string{CatalogBuiltin: "Ingrest", CatalogLocal: "Local"}
	for _, c := range cats {
		names[c.ID] = c.Name
	}
	return latest, names, nil
}

type PgUser struct {
	ID, Name, Database string
	Pooled             bool
}

func (s *Service) PgUsers(ctx context.Context, instance string) ([]PgUser, error) {
	rows, err := s.deps.Store.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	var out []PgUser
	for _, r := range rows {
		if r.PgInstance == instance && r.PgDatabase != "" {
			out = append(out, PgUser{ID: r.ID, Name: r.Name, Database: r.PgDatabase, Pooled: r.PgPooled != 0})
		}
	}
	return out, nil
}

func (s *Service) RotatePg(ctx context.Context, runner *jobs.Runner, id, password, actor string) (string, error) {
	busy, err := s.setPassword(ctx, id, password)
	if err != nil {
		return "", err
	}
	if busy {
		return "", fmt.Errorf("%w: the change in progress applies it; if it is canceled or fails, run configure", errPasswordPending)
	}
	name, p, err := s.PrepareChange(ctx, id, "configure", nil, false)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errPasswordPending, err)
	}
	j, err := runner.Submit(ctx, jobs.Spec{Kind: JobUpgrade, Target: name, LockKey: "library:" + id, Params: p, Actor: actor})
	if err != nil {
		s.restore(ctx, p, err.Error())
		return "", err
	}
	s.SetJob(ctx, id, j.ID)
	return j.ID, nil
}
