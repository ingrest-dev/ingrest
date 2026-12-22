package migrate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobImport = backups.JobMigrateImport
	maxPEM    = 1 << 20
	idsKey    = "migrate.ids"
)

var ErrInvalid = errors.New("invalid move")

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type Staged struct {
	ID       string
	Report   backups.PanelRestoreReport
	Config   *config.Config
	Key      []byte
	Open     func(context.Context) (*store.Store, error)
	ReadFile func(path string, limit int64) ([]byte, error)
	Close    func()
}

type DataSource interface {
	Latest(ctx context.Context) []backups.ForeignLatest
	RestoreInPlace(ctx context.Context, log backups.Logger, r backups.ForeignInPlace, runID, actor string) (*backups.BackupRestoreDetails, error)
	Close()
}

type Keys interface {
	Open(keys, access string) (DataSource, error)
	Hold(ctx context.Context, src DataSource, submit func(request string) (*jobs.Job, error)) (string, error)
	Take(request string) (DataSource, error)
}

type Sites interface {
	List(ctx context.Context) ([]sites.Site, error)
	Import(ctx context.Context, in sites.ImportSite, saveDir string, opts sites.Options) (*sites.Imported, error)
	Hold(ctx context.Context, name string, domains []string) (func(), error)
}

type Certs interface {
	List(ctx context.Context) ([]certs.Certificate, error)
	Credentials(ctx context.Context) ([]certs.Credential, error)
	Settings(ctx context.Context) (certs.Settings, error)
	Import(ctx context.Context, in certs.CertImport) (*certs.Certificate, error)
	ImportCredential(ctx context.Context, in certs.CredentialImport) (*certs.Credential, error)
}

type Shield interface {
	SetSiteMode(ctx context.Context, opts shield.Options, site, mode string) (*shield.Result, error)
	SetSiteWAF(ctx context.Context, opts shield.Options, id string, in shield.SiteWAF) (*shield.Result, error)
}

type Deps struct {
	Stage      func() (*Staged, error)
	Submit     func(ctx context.Context, stage string, spec jobs.Spec) (*jobs.Job, error)
	Keys       Keys
	Sites      Sites
	Certs      Certs
	Shield     Shield
	PG         PG
	Apps       Apps
	Registries Registries
	Volumes    Volumes
	AppsDir    string
	CreatePG   func(ctx context.Context, log backups.Logger, name string, major int) (*postgres.PgInstance, error)
	Store      *store.Store
	Data       string
	SitesDir   string
}

type Service struct{ deps Deps }

func NewService(d Deps) *Service { return &Service{deps: d} }

type MigrateData struct {
	Source   string    `json:"source" doc:"Source id from inspectPanelRestore"`
	Set      string    `json:"set"`
	Storage  string    `json:"storage"`
	Snapshot string    `json:"snapshot"`
	Time     time.Time `json:"time"`
	Item     string    `json:"item" doc:"Folder item of the snapshot that holds the site folder"`
	Subpath  string    `json:"subpath,omitempty" doc:"The site folder inside the item, when the item is a parent folder"`
}

type MigrateSite struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Type        string        `json:"type"`
	Domains     []string      `json:"domains"`
	Enabled     bool          `json:"enabled"`
	Certificate string        `json:"certificate,omitempty" doc:"Name of the site's certificate in the backup"`
	Folder      string        `json:"folder" doc:"Site folder on the other server"`
	Blocker     string        `json:"blocker,omitempty" doc:"Why the site cannot move here; nothing is renamed on its own"`
	Imported    bool          `json:"imported,omitempty" doc:"The site was moved here already"`
	Notes       []string      `json:"notes"`
	Data        []MigrateData `json:"data" doc:"Sets in the keys whose newest snapshot holds the site folder, newest first"`
}

type MigrateCertificate struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Source        string     `json:"source"`
	Subjects      []string   `json:"subjects"`
	NotAfter      *time.Time `json:"not_after,omitempty"`
	DNSCredential string     `json:"dns_credential,omitempty" doc:"Name of its DNS credential in the backup"`
	Sites         []string   `json:"sites" doc:"Sites of the backup that use it"`
	Notes         []string   `json:"notes"`
}

type MigrateOwned struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type MigrateInventory struct {
	Stage        string               `json:"stage" doc:"Pass it to importMigration: a stage prepared again meanwhile is refused"`
	Set          string               `json:"set"`
	Snapshot     string               `json:"snapshot"`
	Taken        time.Time            `json:"taken"`
	Sites        []MigrateSite        `json:"sites"`
	Certificates []MigrateCertificate `json:"certificates"`
	Owned        []MigrateOwned       `json:"owned" doc:"Sites that belong to apps or library apps; they move with their app"`
	Databases    []MigrateDatabase    `json:"databases" doc:"Databases of managed PostgreSQL instances found in the newest snapshots of the keys"`
	Apps         []MigrateApp         `json:"apps" doc:"Git and compose apps; previews, releases and library apps do not move"`
	Notes        []string             `json:"notes"`
}

type MigratePick struct {
	Source   string `json:"source" minLength:"1" maxLength:"64"`
	Snapshot string `json:"snapshot" minLength:"8" maxLength:"64"`
	Item     string `json:"item" minLength:"1" maxLength:"4200"`
	Subpath  string `json:"subpath,omitempty" maxLength:"4096"`
}

type MigrateSiteChoice struct {
	ID   string       `json:"id" format:"uuid" doc:"Site id from getMigrationInventory"`
	Data *MigratePick `json:"data,omitempty" doc:"Where its files come from; none moves only the settings"`
}

type MigrateImportInput struct {
	Keys      string                  `json:"keys" minLength:"1" maxLength:"262144" doc:"Same keys text as for inspectPanelRestore"`
	Access    string                  `json:"access,omitempty" maxLength:"1048576"`
	Stage     string                  `json:"stage" minLength:"1" maxLength:"64"`
	Sites     []MigrateSiteChoice     `json:"sites" maxItems:"200"`
	Databases []MigrateDatabaseChoice `json:"databases,omitempty" maxItems:"100" doc:"Databases from getMigrationInventory; they move before the sites"`
	Apps      []MigrateAppChoice      `json:"apps,omitempty" maxItems:"100" doc:"Apps from getMigrationInventory; they move after the databases and sites"`
}

type ImportParams struct {
	Request   string                  `json:"request"`
	Stage     string                  `json:"stage"`
	Sites     []MigrateSiteChoice     `json:"sites"`
	Databases []MigrateDatabaseChoice `json:"databases,omitempty"`
	Apps      []MigrateAppChoice      `json:"apps,omitempty"`
}

type MigrateOutcome struct {
	Kind   string   `json:"kind" enum:"dns_credential,certificate,files,site,pg_instance,pg_role,database,app,data,registry,github_app,deploy"`
	Name   string   `json:"name"`
	ID     string   `json:"id,omitempty" doc:"Id on this server"`
	Action string   `json:"action" enum:"imported,reused,skipped,failed,started" doc:"started: a deploy job, its id in id"`
	Notes  []string `json:"notes,omitempty"`
	Error  string   `json:"error,omitempty"`
}

type MigrateResult struct {
	Outcomes []MigrateOutcome `json:"outcomes"`
}

type foreign struct {
	sites   []db.Site
	files   map[string]db.SiteFile
	certs   map[string]db.Certificate
	creds   map[string]db.DnsCredential
	owned   map[string]string
	shield  shield.Config
	pgs     map[string]db.PgInstance
	pgRoles map[string][]db.PgSecret
	apps    []db.App
	keys    map[string]db.AppKey
	regs    []db.Registry
	github  string
}

func load(ctx context.Context, st *store.Store) (*foreign, error) {
	f := &foreign{files: map[string]db.SiteFile{}, certs: map[string]db.Certificate{}, creds: map[string]db.DnsCredential{}, owned: map[string]string{}, pgs: map[string]db.PgInstance{}, pgRoles: map[string][]db.PgSecret{}, keys: map[string]db.AppKey{}}
	var err error
	if f.sites, err = st.Q.ListSites(ctx, store.LocalNode); err != nil {
		return nil, err
	}
	files, err := st.Q.ListSiteFiles(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, x := range files {
		f.files[x.SiteID] = x
	}
	cs, err := st.Q.ListCertificates(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		f.certs[c.ID] = c
	}
	creds, err := st.Q.ListDNSCredentials(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range creds {
		f.creds[c.ID] = c
	}
	if _, err := store.LoadJSON(ctx, st.Q, "shield.config", &f.shield); err != nil {
		return nil, err
	}
	pgs, err := st.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, p := range pgs {
		f.pgs[p.ID] = p
		if f.pgRoles[p.ID], err = st.Q.ListPgSecrets(ctx, p.ID); err != nil {
			return nil, err
		}
		slices.SortFunc(f.pgRoles[p.ID], func(a, b db.PgSecret) int { return cmp.Compare(a.Role, b.Role) })
	}
	if err := loadApps(ctx, st, f); err != nil {
		return nil, err
	}
	return f, nil
}

type siteSpec struct {
	Domains []string `json:"domains"`
	TLS     *struct {
		Certificate string `json:"certificate"`
	} `json:"tls"`
}

func specOf(row db.Site) siteSpec {
	var sp siteSpec
	_ = json.Unmarshal([]byte(row.Spec), &sp)
	return sp
}

func (sp siteSpec) cert() string {
	if sp.TLS == nil {
		return ""
	}
	return sp.TLS.Certificate
}

func (s *Service) stage(ctx context.Context) (*Staged, *foreign, func(), error) {
	st, err := s.deps.Stage()
	if err != nil {
		return nil, nil, nil, err
	}
	fst, err := st.Open(ctx)
	if err != nil {
		st.Close()
		return nil, nil, nil, fmt.Errorf("the panel database in the backup: %w", err)
	}
	f, err := load(ctx, fst)
	_ = fst.Close()
	if err != nil {
		st.Close()
		return nil, nil, nil, fmt.Errorf("the panel database in the backup: %w", err)
	}
	return st, f, st.Close, nil
}

func (s *Service) ids(ctx context.Context) (map[string]string, error) {
	m := map[string]string{}
	_, err := store.LoadJSON(ctx, s.deps.Store.Q, idsKey, &m)
	return m, err
}

func (s *Service) siteFolder(name string) string { return filepath.Join(s.deps.SitesDir, name) }

func checkPick(folder string, p MigratePick) error {
	item := strings.TrimPrefix(p.Item, backups.SourcePath+":")
	if !filepath.IsAbs(item) || filepath.Clean(item) != item {
		return errors.New("a folder item of the snapshot")
	}
	if p.Subpath != "" && (filepath.IsAbs(p.Subpath) || filepath.Clean(p.Subpath) != p.Subpath || p.Subpath == "." || p.Subpath == ".." || strings.HasPrefix(p.Subpath, "../")) {
		return errors.New("a relative path inside the item")
	}
	if filepath.Join(item, p.Subpath) != folder {
		return fmt.Errorf("the snapshot folder must be the site folder %s", folder)
	}
	return nil
}

func (s *Service) Inventory(ctx context.Context, keys, access string) (*MigrateInventory, error) {
	st, f, done, err := s.stage(ctx)
	if err != nil {
		return nil, err
	}
	certDir := edge.PathsFor(st.Config).Certs
	noFiles := map[string]bool{}
	for id := range f.certs {
		_, cerr := st.ReadFile(filepath.Join(certDir, id, certs.ChainFile), maxPEM)
		_, kerr := st.ReadFile(filepath.Join(certDir, id, certs.KeyFile), maxPEM)
		noFiles[id] = cerr != nil || kerr != nil
	}
	sitesDir, appsDir := st.Config.Paths.Sites, st.Config.Paths.Apps
	done()
	src, err := s.deps.Keys.Open(keys, access)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	latest := src.Latest(ctx)
	local, err := s.deps.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	ids, err := s.ids(ctx)
	if err != nil {
		return nil, err
	}
	out := &MigrateInventory{Stage: st.ID, Set: st.Report.Set, Snapshot: st.Report.Snapshot, Taken: st.Report.Taken, Sites: []MigrateSite{}, Certificates: []MigrateCertificate{}, Owned: []MigrateOwned{}, Notes: slices.Clone(st.Report.Notes)}
	if out.Notes == nil {
		out.Notes = []string{}
	}
	sameDir := filepath.Clean(sitesDir) == filepath.Clean(s.deps.SitesDir)
	if !sameDir {
		out.Notes = append(out.Notes, fmt.Sprintf("the other server keeps site folders in %s, this one in %s: site files do not move here; restore them with Restore data", sitesDir, s.deps.SitesDir))
	}
	used := map[string][]string{}
	for _, row := range f.sites {
		if why, ok := f.owned[row.ID]; ok {
			out.Owned = append(out.Owned, MigrateOwned{Name: row.Name, Reason: why})
			continue
		}
		sp := specOf(row)
		ms := MigrateSite{ID: row.ID, Name: row.Name, Type: row.Type, Domains: sp.Domains, Enabled: row.Enabled != 0, Notes: []string{}, Data: []MigrateData{}}
		if ms.Domains == nil {
			ms.Domains = []string{}
		}
		ms.Folder = filepath.Join(sitesDir, row.Name)
		if c, ok := f.certs[sp.cert()]; ok {
			ms.Certificate = c.Name
			used[c.ID] = append(used[c.ID], row.Name)
		}
		ms.Blocker, ms.Imported = blocker(local, row, sp, ids)
		if sameDir && row.Type != string(sites.TypeStream) && row.Type != string(sites.TypeRedirect) {
			ms.Data = dataFor(latest, ms.Folder)
		}
		out.Sites = append(out.Sites, ms)
	}
	for id, names := range used {
		c := f.certs[id]
		mc := MigrateCertificate{ID: c.ID, Name: c.Name, Source: c.Source, Sites: names, Notes: []string{}}
		_ = json.Unmarshal([]byte(c.Subjects), &mc.Subjects)
		if c.NotAfter.Valid {
			t := c.NotAfter.Time.UTC()
			mc.NotAfter = &t
		}
		var sp certs.CertSpec
		_ = json.Unmarshal([]byte(c.Spec), &sp)
		if cr, ok := f.creds[sp.DNSCredential]; ok {
			mc.DNSCredential = cr.Name
		}
		if sp.Deploy != nil {
			mc.Notes = append(mc.Notes, "its export and container hooks stay behind: set them again here")
		}
		if noFiles[id] {
			mc.Notes = append(mc.Notes, "the backup holds no files of it: sites that use it move without TLS")
		}
		out.Certificates = append(out.Certificates, mc)
	}
	slices.SortFunc(out.Certificates, func(a, b MigrateCertificate) int { return cmp.Compare(a.Name, b.Name) })
	var dbNotes []string
	out.Databases, dbNotes = s.databases(ctx, f, latest, ids)
	out.Notes = append(out.Notes, dbNotes...)
	var appNotes []string
	out.Apps, appNotes = s.inventoryApps(ctx, f, latest, appsDir, ids)
	out.Notes = append(out.Notes, appNotes...)
	if len(f.shield.Rules) > 0 || len(f.shield.Presets) > 0 {
		out.Notes = append(out.Notes, "Shield rules and presets of the other server stay there; each moved site keeps its Shield mode and WAF profile")
	}
	return out, nil
}

func badName(name string) string {
	if sites.ValidName(name) != nil {
		return fmt.Sprintf("%q is not a site name this server takes", name)
	}
	if sites.Reserved(name) != nil {
		return name + " is reserved for the panel"
	}
	return ""
}

func blocker(local []sites.Site, row db.Site, sp siteSpec, ids map[string]string) (string, bool) {
	if why := badName(row.Name); why != "" {
		return why, false
	}
	for _, l := range local {
		if l.ID == row.ID || l.ID == ids["site:"+row.ID] {
			return "", true
		}
	}
	for _, l := range local {
		if l.Name == row.Name {
			return "a site named " + row.Name + " exists here", false
		}
	}
	for _, l := range local {
		for _, d := range sp.Domains {
			if slices.Contains(l.Spec.Domains, d) {
				return fmt.Sprintf("the site %s here serves %s", l.Name, d), false
			}
		}
	}
	return "", false
}

func dataFor(latest []backups.ForeignLatest, folder string) []MigrateData {
	out := []MigrateData{}
	for _, l := range latest {
		best := ""
		for _, p := range l.Paths {
			if filepath.Clean(p) == p && fsutil.Within(p, folder) && len(p) > len(best) {
				best = p
			}
		}
		if best == "" {
			continue
		}
		d := MigrateData{Source: l.Source, Set: l.Set, Storage: l.Storage, Snapshot: l.Snapshot, Time: l.Time, Item: backups.SourcePath + ":" + best}
		if best != folder {
			d.Subpath, _ = filepath.Rel(best, folder)
		}
		out = append(out, d)
	}
	slices.SortStableFunc(out, func(a, b MigrateData) int { return b.Time.Compare(a.Time) })
	return out
}

func (s *Service) Import(ctx context.Context, in MigrateImportInput, actor string) (string, error) {
	if len(in.Sites) == 0 && len(in.Databases) == 0 && len(in.Apps) == 0 {
		return "", invalid("sites", "choose a site, a database or an app")
	}
	seen := map[string]bool{}
	for i, c := range in.Sites {
		if seen[c.ID] {
			return "", invalid(fmt.Sprintf("sites[%d].id", i), "chosen twice")
		}
		seen[c.ID] = true
		if c.Data != nil && !strings.HasPrefix(c.Data.Item, backups.SourcePath+":") {
			return "", invalid(fmt.Sprintf("sites[%d].data.item", i), "a folder item of the snapshot")
		}
	}
	st, f, done, err := s.stage(ctx)
	if err != nil {
		return "", err
	}
	sitesDir, appsDir := st.Config.Paths.Sites, st.Config.Paths.Apps
	done()
	if err := s.checkAppChoices(f, appsDir, in.Apps); err != nil {
		return "", err
	}
	for i, c := range in.Sites {
		idx := slices.IndexFunc(f.sites, func(r db.Site) bool { return r.ID == c.ID })
		if idx < 0 {
			return "", invalid(fmt.Sprintf("sites[%d].id", i), "not a site of the backup")
		}
		row := f.sites[idx]
		if why, ok := f.owned[c.ID]; ok {
			return "", invalid(fmt.Sprintf("sites[%d].id", i), "%s %s", row.Name, why)
		}
		if why := badName(row.Name); why != "" {
			return "", invalid(fmt.Sprintf("sites[%d].id", i), "%s", why)
		}
		if c.Data == nil {
			continue
		}
		folder := filepath.Join(sitesDir, row.Name)
		if folder != s.siteFolder(row.Name) {
			return "", invalid(fmt.Sprintf("sites[%d].data", i), "the other server keeps site folders in %s: the files of %s do not move here", sitesDir, row.Name)
		}
		if err := checkPick(folder, *c.Data); err != nil {
			return "", invalid(fmt.Sprintf("sites[%d].data", i), "%s", err.Error())
		}
	}
	keys := map[string]bool{}
	for i, c := range in.Databases {
		if keys[c.Key] {
			return "", invalid(fmt.Sprintf("databases[%d].key", i), "chosen twice")
		}
		keys[c.Key] = true
		if _, _, ok := f.managedPG(c.Key); !ok {
			return "", invalid(fmt.Sprintf("databases[%d].key", i), "not a database of a managed instance in the backup")
		}
		if c.Data.Item != c.Key || c.Data.Subpath != "" {
			return "", invalid(fmt.Sprintf("databases[%d].data.item", i), "the database item itself")
		}
	}
	src, err := s.deps.Keys.Open(in.Keys, in.Access)
	if err != nil {
		return "", err
	}
	id, err := s.deps.Keys.Hold(ctx, src, func(request string) (*jobs.Job, error) {
		return s.deps.Submit(ctx, in.Stage, jobs.Spec{Kind: JobImport, Target: "move", Actor: actor, Params: ImportParams{Request: request, Stage: in.Stage, Sites: in.Sites, Databases: in.Databases, Apps: in.Apps}})
	})
	if err != nil {
		src.Close()
	}
	return id, err
}

type run struct {
	ctx       context.Context
	s         *Service
	log       backups.Logger
	runID     string
	actor     string
	st        *Staged
	f         *foreign
	box       *secrets.Box
	out       *MigrateResult
	ids       map[string]string
	certs     []certs.Certificate
	creds     []certs.Credential
	settings  certs.Settings
	credMap   map[string]string
	certMap   map[string]string
	credTried map[string]bool
	certTried map[string]bool
	pgMap     map[string]string
	pgTried   map[string]bool
	pgMajor   map[string]int
	roleDone  map[string]bool
	regMap    map[string]string
	ghDone    bool
}

func (r *run) mapID(kind, old, id string) []string {
	if old == id {
		return nil
	}
	key := kind + ":" + old
	r.ids[key] = id
	ctx, q := context.WithoutCancel(r.ctx), r.s.deps.Store.Q
	cur := map[string]string{}
	_, err := store.LoadJSON(ctx, q, idsKey, &cur)
	if err == nil {
		cur[key] = id
		err = store.SaveJSON(ctx, q, idsKey, cur)
	}
	if err != nil {
		return []string{"the link to its id on the other server was not saved (" + err.Error() + "): a later move does not see it as moved"}
	}
	return nil
}

func (r *run) dropLinks(kind, id string) []string {
	drop := func(m map[string]string) {
		for k, v := range m {
			if v == id && strings.HasPrefix(k, kind+":") {
				delete(m, k)
			}
		}
	}
	drop(r.ids)
	ctx, q := context.WithoutCancel(r.ctx), r.s.deps.Store.Q
	cur := map[string]string{}
	_, err := store.LoadJSON(ctx, q, idsKey, &cur)
	if err == nil {
		drop(cur)
		err = store.SaveJSON(ctx, q, idsKey, cur)
	}
	if err != nil {
		return []string{"the links of its restored data were not cleared (" + err.Error() + ")"}
	}
	return nil
}

func (r *run) add(o MigrateOutcome) {
	r.out.Outcomes = append(r.out.Outcomes, o)
	switch o.Action {
	case "failed":
		r.log.Logf("%s %s: %s", o.Kind, o.Name, o.Error)
	default:
		r.log.Logf("%s %s: %s", o.Kind, o.Name, o.Action)
	}
	for _, n := range o.Notes {
		r.log.Logf("  note: %s", n)
	}
}

func (s *Service) Run(ctx context.Context, log backups.Logger, runID, actor string, p ImportParams) (*MigrateResult, error) {
	src, err := s.deps.Keys.Take(p.Request)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	st, f, done, err := s.stage(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if st.ID != p.Stage {
		return nil, backups.ErrStageChanged
	}
	box, err := secrets.New(st.Key)
	if err != nil {
		return nil, fmt.Errorf("the master key in the backup: %w", err)
	}
	r := &run{
		ctx: ctx, s: s, log: log, runID: runID, actor: actor, st: st, f: f, box: box, out: &MigrateResult{Outcomes: []MigrateOutcome{}},
		credMap: map[string]string{}, certMap: map[string]string{}, credTried: map[string]bool{}, certTried: map[string]bool{},
		pgMap: map[string]string{}, pgTried: map[string]bool{}, pgMajor: map[string]int{}, roleDone: map[string]bool{}, regMap: map[string]string{},
	}
	if r.ids, err = s.ids(ctx); err != nil {
		return nil, err
	}
	if r.certs, err = s.deps.Certs.List(ctx); err != nil {
		return nil, err
	}
	if r.creds, err = s.deps.Certs.Credentials(ctx); err != nil {
		return nil, err
	}
	if r.settings, err = s.deps.Certs.Settings(ctx); err != nil {
		return nil, err
	}
	for _, c := range p.Databases {
		if ctx.Err() != nil {
			return r.out, ctx.Err()
		}
		r.database(ctx, src, c)
	}
	for _, c := range p.Sites {
		if ctx.Err() != nil {
			return r.out, ctx.Err()
		}
		i := slices.IndexFunc(f.sites, func(x db.Site) bool { return x.ID == c.ID })
		if i < 0 {
			r.add(MigrateOutcome{Kind: "site", Name: c.ID, Action: "failed", Error: "not a site of the backup"})
			continue
		}
		r.move(ctx, src, f.sites[i], c.Data)
	}
	for _, c := range p.Apps {
		if ctx.Err() != nil {
			return r.out, ctx.Err()
		}
		row, ok := f.app(c.ID)
		if !ok {
			r.add(MigrateOutcome{Kind: "app", Name: c.ID, Action: "failed", Error: "not an app of the backup"})
			continue
		}
		r.app(ctx, src, row, c)
	}
	failed := 0
	for _, o := range r.out.Outcomes {
		if o.Action == "failed" || o.Action == "skipped" && o.Error != "" {
			failed++
		}
	}
	if failed > 0 {
		return r.out, fmt.Errorf("%d of %d steps did not finish: see the summary", failed, len(r.out.Outcomes))
	}
	return r.out, nil
}

func (r *run) move(ctx context.Context, src DataSource, row db.Site, data *MigratePick) {
	skip := func(why string) { r.add(MigrateOutcome{Kind: "site", Name: row.Name, Action: "skipped", Error: why}) }
	if why, ok := r.f.owned[row.ID]; ok {
		skip(why)
		return
	}
	local, err := r.s.deps.Sites.List(ctx)
	if err != nil {
		r.add(MigrateOutcome{Kind: "site", Name: row.Name, Action: "failed", Error: err.Error()})
		return
	}
	if why, imported := blocker(local, row, specOf(row), r.ids); imported {
		r.add(MigrateOutcome{Kind: "site", Name: row.Name, ID: cmp.Or(r.ids["site:"+row.ID], row.ID), Action: "reused", Notes: []string{"moved here already: its files and settings stay as they are"}})
		return
	} else if why != "" {
		skip(why)
		return
	}
	release, err := r.s.deps.Sites.Hold(ctx, row.Name, specOf(row).Domains)
	if err != nil {
		skip(err.Error())
		return
	}
	defer release()
	if data != nil {
		folder := filepath.Join(r.st.Config.Paths.Sites, row.Name)
		err := checkPick(folder, *data)
		if err == nil && folder != r.s.siteFolder(row.Name) {
			err = errors.New("the other server keeps site folders elsewhere: its files do not move here")
		}
		if err != nil {
			r.add(MigrateOutcome{Kind: "files", Name: row.Name, Action: "failed", Error: err.Error()})
			skip("its files were not restored")
			return
		}
		if !r.files(ctx, src, row, *data) {
			skip("its files were not restored")
			return
		}
	}
	r.site(ctx, row)
}

func (r *run) credential(ctx context.Context, id string) (string, bool) {
	if v, ok := r.credMap[id]; ok {
		return v, true
	}
	if r.credTried[id] {
		return "", false
	}
	r.credTried[id] = true
	row, ok := r.f.creds[id]
	if !ok {
		return "", false
	}
	o := MigrateOutcome{Kind: "dns_credential", Name: row.Name}
	if i := slices.IndexFunc(r.creds, func(c certs.Credential) bool {
		return c.ID == r.ids["cred:"+id] || c.ID == id && c.Provider == row.Provider
	}); i >= 0 {
		r.credMap[id], o.ID, o.Action = r.creds[i].ID, r.creds[i].ID, "reused"
		r.add(o)
		return r.creds[i].ID, true
	}
	if i := slices.IndexFunc(r.creds, func(c certs.Credential) bool { return c.Name == row.Name && c.Provider == row.Provider }); i >= 0 {
		r.credMap[id], o.ID, o.Action = r.creds[i].ID, r.creds[i].ID, "reused"
		o.Notes = append([]string{"this server has a DNS credential with the same name and provider: certificates use it"}, r.mapID("cred", id, r.creds[i].ID)...)
		r.add(o)
		return r.creds[i].ID, true
	}
	raw, err := r.box.Open(row.Secrets, "dns-credential:"+row.ID)
	var values map[string]string
	if err == nil {
		err = json.Unmarshal(raw, &values)
	}
	if err != nil {
		o.Action, o.Error = "failed", "its secrets cannot be opened with the backup's master key: "+err.Error()
		r.add(o)
		return "", false
	}
	var zones []string
	_ = json.Unmarshal([]byte(row.Zones), &zones)
	name := freeName(row.Name, func(n string) bool {
		return slices.ContainsFunc(r.creds, func(c certs.Credential) bool { return c.Name == n })
	}, 64)
	in := certs.CredentialImport{ID: id, Name: name, Provider: row.Provider, Values: values, Zones: zones}
	if !store.ValidID(id) {
		in.ID = uuid.Must(uuid.NewV7()).String()
	}
	cr, err := r.s.deps.Certs.ImportCredential(ctx, in)
	if errors.Is(err, certs.ErrIDTaken) && in.ID == id {
		in.ID = uuid.Must(uuid.NewV7()).String()
		cr, err = r.s.deps.Certs.ImportCredential(ctx, in)
	}
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return "", false
	}
	if name != row.Name {
		o.Notes = append(o.Notes, "the name is taken here: it is "+name+" now")
	}
	r.creds = append(r.creds, *cr)
	r.credMap[id], o.ID, o.Action = cr.ID, cr.ID, "imported"
	o.Notes = append(o.Notes, r.mapID("cred", id, cr.ID)...)
	r.add(o)
	return cr.ID, true
}

func (r *run) certificate(ctx context.Context, id string) (string, bool) {
	if v, ok := r.certMap[id]; ok {
		return v, true
	}
	if r.certTried[id] {
		return "", false
	}
	r.certTried[id] = true
	row, ok := r.f.certs[id]
	if !ok {
		return "", false
	}
	o := MigrateOutcome{Kind: "certificate", Name: row.Name}
	var subjects []string
	_ = json.Unmarshal([]byte(row.Subjects), &subjects)
	if i := slices.IndexFunc(r.certs, func(c certs.Certificate) bool {
		return c.ID == r.ids["cert:"+id] || c.ID == id && slices.Equal(c.Subjects, subjects)
	}); i >= 0 {
		r.certMap[id], o.ID, o.Action = r.certs[i].ID, r.certs[i].ID, "reused"
		r.add(o)
		return r.certs[i].ID, true
	}
	var sp certs.CertSpec
	if err := json.Unmarshal([]byte(row.Spec), &sp); err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return "", false
	}
	if sp.DNSCredential != "" {
		mapped, ok := r.credential(ctx, sp.DNSCredential)
		if !ok {
			o.Action, o.Error = "failed", "its DNS credential did not move"
			r.add(o)
			return "", false
		}
		sp.DNSCredential = mapped
	}
	if sp.Deploy != nil {
		o.Notes = append(o.Notes, "export and container hooks stay behind: set them again here")
	}
	if certs.Source(row.Source) == certs.SourceACME && needsEAB(sp, r.settings) {
		o.Notes = append(o.Notes, "its CA needs external account binding: add the EAB keys in Certificates → Settings before it renews")
	}
	dir := edge.PathsFor(r.st.Config).Certs
	chain, cerr := r.st.ReadFile(filepath.Join(dir, row.ID, certs.ChainFile), maxPEM)
	key, kerr := r.st.ReadFile(filepath.Join(dir, row.ID, certs.KeyFile), maxPEM)
	if err := errors.Join(cerr, kerr); err != nil {
		o.Action, o.Error = "failed", "the backup has no certificate files for it: "+err.Error()
		r.add(o)
		return "", false
	}
	name := freeName(row.Name, func(n string) bool {
		return slices.ContainsFunc(r.certs, func(c certs.Certificate) bool { return c.Name == n })
	}, 40)
	in := certs.CertImport{ID: id, Name: name, Source: certs.Source(row.Source), Spec: sp, Chain: chain, Key: key}
	if !store.ValidID(id) || slices.ContainsFunc(r.certs, func(c certs.Certificate) bool { return c.ID == id }) {
		in.ID = uuid.Must(uuid.NewV7()).String()
	}
	c, err := r.s.deps.Certs.Import(ctx, in)
	if errors.Is(err, certs.ErrIDTaken) && in.ID == id {
		in.ID = uuid.Must(uuid.NewV7()).String()
		c, err = r.s.deps.Certs.Import(ctx, in)
	}
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return "", false
	}
	if name != row.Name {
		o.Notes = append(o.Notes, "the name is taken here: it is "+name+" now")
	}
	r.certs = append(r.certs, *c)
	r.certMap[id], o.ID, o.Action = c.ID, c.ID, "imported"
	o.Notes = append(o.Notes, r.mapID("cert", id, c.ID)...)
	r.add(o)
	return c.ID, true
}

func needsEAB(sp certs.CertSpec, s certs.Settings) bool {
	i := slices.IndexFunc(certs.CAs, func(c certs.CA) bool { return c.Code == sp.CA })
	if i < 0 || !certs.CAs[i].NeedsEAB {
		return false
	}
	return !slices.ContainsFunc(s.EAB, func(e certs.EAB) bool { return e.CA == sp.CA })
}

func freeName(name string, taken func(string) bool, limit int) string {
	if !taken(name) {
		return name
	}
	for i := 2; ; i++ {
		suffix := fmt.Sprintf("-%d", i)
		n := name
		if len(n)+len(suffix) > limit {
			n = n[:limit-len(suffix)]
		}
		if n += suffix; !taken(n) {
			return n
		}
	}
}

func (r *run) files(ctx context.Context, src DataSource, row db.Site, pick MigratePick) bool {
	o := MigrateOutcome{Kind: "files", Name: row.Name}
	if !r.restorePick(ctx, src, pick, &o, "the folder that was here is kept in safety snapshot ") {
		return false
	}
	r.add(o)
	return true
}

func inPlace(p MigratePick) backups.ForeignInPlace {
	in := backups.ForeignInPlace{Source: p.Source, Snapshot: p.Snapshot, Items: []string{p.Item}}
	if p.Subpath != "" {
		in.Subpaths = map[string][]string{p.Item: {p.Subpath}}
	}
	return in
}

func (r *run) restorePick(ctx context.Context, src DataSource, p MigratePick, o *MigrateOutcome, kept string) bool {
	d, err := src.RestoreInPlace(ctx, r.log, inPlace(p), r.runID, r.actor)
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(*o)
		return false
	}
	o.Action = "imported"
	for _, res := range d.Results {
		o.ID = cmp.Or(o.ID, res.Target)
		if res.Safety != "" {
			o.Notes = append(o.Notes, kept+res.Safety)
		}
	}
	return true
}

func (r *run) site(ctx context.Context, row db.Site) {
	o := MigrateOutcome{Kind: "site", Name: row.Name}
	if id := specOf(row).cert(); id != "" {
		r.certificate(ctx, id)
	}
	spec, notes, err := r.mapSpec(row)
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return
	}
	in := sites.ImportSite{ID: row.ID, Name: row.Name, Type: sites.Type(row.Type), Enabled: row.Enabled != 0, Spec: spec, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if f, ok := r.f.files[row.ID]; ok {
		in.File = &sites.SiteFile{Conf: f.Conf, Base: f.Base, Gen: f.Gen, GenFrom: f.GenFrom}
	}
	imp, err := r.s.deps.Sites.Import(ctx, in, filepath.Join(r.s.deps.Data, "migrate"), sites.Options{Actor: r.actor, Sudo: true})
	switch {
	case errors.Is(err, sites.ErrImported):
		o.ID, o.Action = imp.ID, "reused"
		r.add(o)
		return
	case err != nil:
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return
	}
	o.ID, o.Action, o.Notes = imp.ID, "imported", slices.Concat(notes, imp.Notes)
	o.Notes = append(o.Notes, r.mapID("site", row.ID, imp.ID)...)
	o.Notes = append(o.Notes, r.shield(ctx, row.ID, imp.ID)...)
	r.add(o)
}

func (r *run) mapSpec(row db.Site) (json.RawMessage, []string, error) {
	old := specOf(row).cert()
	if old == "" {
		return json.RawMessage(row.Spec), nil, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row.Spec), &top); err != nil {
		return nil, nil, err
	}
	var tls map[string]json.RawMessage
	if err := json.Unmarshal(top["tls"], &tls); err != nil {
		return nil, nil, err
	}
	var notes []string
	if id, ok := r.certMap[old]; ok {
		tls["certificate"], _ = json.Marshal(id)
		b, err := json.Marshal(tls)
		if err != nil {
			return nil, nil, err
		}
		top["tls"] = b
	} else {
		delete(top, "tls")
		notes = append(notes, "its certificate did not move: the site answers on plain HTTP until you pick or issue one; set HSTS, HTTP/3 and the TLS profile again then")
	}
	spec, err := json.Marshal(top)
	return spec, notes, err
}

func (r *run) shield(ctx context.Context, old, id string) []string {
	var notes []string
	opts := shield.Options{Actor: r.actor, Sudo: true}
	if mode := r.f.shield.Sites[old]; mode != "" && mode != shield.ModeOff {
		if _, err := r.s.deps.Shield.SetSiteMode(ctx, opts, id, mode); err != nil {
			notes = append(notes, "Shield mode "+mode+" was not set: "+err.Error())
		}
	}
	prof, ok := r.f.shield.WAF.Sites[old]
	var excl []shield.WAFExclusion
	for _, e := range r.f.shield.WAF.Exclusions {
		if slices.Equal(e.Sites, []string{old}) {
			e.ID, e.Sites = "", nil
			excl = append(excl, e)
		}
	}
	if !ok && len(excl) == 0 {
		return notes
	}
	if excl == nil {
		excl = []shield.WAFExclusion{}
	}
	in := shield.SiteWAF{Exclusions: excl}
	if ok {
		in.Profile = &prof
	}
	if _, err := r.s.deps.Shield.SetSiteWAF(ctx, opts, id, in); err != nil {
		notes = append(notes, "the WAF profile was not set: "+err.Error())
	}
	return notes
}
