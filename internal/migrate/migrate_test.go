package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type testLog struct{ lines []string }

func (l *testLog) Logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *testLog) Write(p []byte) (int, error) {
	l.lines = append(l.lines, string(p))
	return len(p), nil
}

type fakeData struct {
	latest    []backups.ForeignLatest
	restored  []backups.ForeignInPlace
	fail      map[string]error
	closed    int
	onRestore func(backups.ForeignInPlace)
}

func (d *fakeData) Latest(context.Context) []backups.ForeignLatest { return d.latest }

func (d *fakeData) RestoreInPlace(_ context.Context, _ backups.Logger, r backups.ForeignInPlace, _, _ string) (*backups.BackupRestoreDetails, error) {
	if d.onRestore != nil {
		d.onRestore(r)
	}
	if err := d.fail[r.Items[0]]; err != nil {
		return nil, err
	}
	d.restored = append(d.restored, r)
	return &backups.BackupRestoreDetails{Results: []backups.BackupRestoreResult{{Key: r.Items[0], Target: strings.TrimPrefix(r.Items[0], "path:"), Safety: "abcd1234"}}}, nil
}

func (d *fakeData) Close() { d.closed++ }

type fakeKeys struct {
	data *fakeData
	held map[string]bool
}

func (k *fakeKeys) Open(keys, _ string) (DataSource, error) {
	if keys != "keys" {
		return nil, fielderr.New(ErrInvalid, "keys", "no keys")
	}
	return k.data, nil
}

func (k *fakeKeys) Hold(_ context.Context, _ DataSource, submit func(string) (*jobs.Job, error)) (string, error) {
	id := uuid.Must(uuid.NewV7()).String()
	k.held[id] = true
	j, err := submit(id)
	if err != nil {
		delete(k.held, id)
		return "", err
	}
	return j.ID, nil
}

func (k *fakeKeys) Take(request string) (DataSource, error) {
	if !k.held[request] {
		return nil, backups.ErrRequestGone
	}
	delete(k.held, request)
	return k.data, nil
}

type fakeSites struct {
	list     []sites.Site
	imported []sites.ImportSite
	fail     map[string]error
	onImport func()
	held     map[string]int
	holdErr  map[string]error
	certs    *fakeCerts
}

func (f *fakeSites) List(context.Context) ([]sites.Site, error) { return slices.Clone(f.list), nil }

func (f *fakeSites) Hold(_ context.Context, name string, _ []string) (func(), error) {
	if err := f.holdErr[name]; err != nil {
		return nil, err
	}
	if slices.ContainsFunc(f.list, func(s sites.Site) bool { return s.Name == name }) || f.held[name] > 0 {
		return nil, sites.ErrNameTaken
	}
	f.held[name]++
	done := false
	return func() {
		if !done {
			done = true
			f.held[name]--
		}
	}, nil
}

func (f *fakeSites) Import(_ context.Context, in sites.ImportSite, _ string, opts sites.Options) (*sites.Imported, error) {
	if !opts.Sudo {
		return nil, sites.ErrSudoRequired
	}
	if err := errors.Join(sites.ValidName(in.Name), sites.Reserved(in.Name)); err != nil {
		return nil, err
	}
	if err := f.fail[in.Name]; err != nil {
		return nil, err
	}
	if f.held[in.Name] != 1 {
		return nil, fmt.Errorf("site %s imported without its hold", in.Name)
	}
	if f.onImport != nil {
		f.onImport()
	}
	for _, s := range f.list {
		if s.Name == in.Name && s.ID == in.ID {
			return &sites.Imported{ID: in.ID}, sites.ErrImported
		}
		if s.Name == in.Name {
			return nil, sites.ErrNameTaken
		}
	}
	var sp sites.Spec
	if err := json.Unmarshal(in.Spec, &sp); err != nil {
		return nil, err
	}
	if sp.TLS != nil && !slices.ContainsFunc(f.certs.certs, func(c certs.Certificate) bool { return c.ID == sp.TLS.Certificate }) {
		return nil, fmt.Errorf("spec.tls.certificate: unknown certificate %q", sp.TLS.Certificate)
	}
	id := in.ID
	if _, err := uuid.Parse(id); err != nil || slices.ContainsFunc(f.list, func(s sites.Site) bool { return s.ID == id }) {
		id = uuid.Must(uuid.NewV7()).String()
	}
	f.imported = append(f.imported, in)
	f.list = append(f.list, sites.Site{ID: id, Name: in.Name, Spec: sp})
	return &sites.Imported{ID: id}, nil
}

type fakeCerts struct {
	listErr  error
	certs    []certs.Certificate
	creds    []certs.Credential
	settings certs.Settings
	imports  []certs.CertImport
	credIn   []certs.CredentialImport
}

func (f *fakeCerts) List(context.Context) ([]certs.Certificate, error) {
	return slices.Clone(f.certs), f.listErr
}

func (f *fakeCerts) Credentials(context.Context) ([]certs.Credential, error) {
	return slices.Clone(f.creds), nil
}

func (f *fakeCerts) Settings(context.Context) (certs.Settings, error) { return f.settings, nil }

func (f *fakeCerts) Import(_ context.Context, in certs.CertImport) (*certs.Certificate, error) {
	if slices.ContainsFunc(f.certs, func(c certs.Certificate) bool { return c.ID == in.ID }) {
		return nil, certs.ErrIDTaken
	}
	f.imports = append(f.imports, in)
	c := certs.Certificate{ID: in.ID, Name: in.Name, Source: in.Source, Spec: in.Spec, Subjects: in.Spec.Domains}
	f.certs = append(f.certs, c)
	return &c, nil
}

func (f *fakeCerts) ImportCredential(_ context.Context, in certs.CredentialImport) (*certs.Credential, error) {
	if slices.ContainsFunc(f.creds, func(c certs.Credential) bool { return c.ID == in.ID }) {
		return nil, certs.ErrIDTaken
	}
	f.credIn = append(f.credIn, in)
	c := certs.Credential{ID: in.ID, Name: in.Name, Provider: in.Provider}
	f.creds = append(f.creds, c)
	return &c, nil
}

type fakePG struct {
	list    []postgres.PgInstance
	listErr error
	dbs     map[string][]string
	dbErr   map[string]error
	roles   map[string]map[string]string
	created []string
	failNew error
}

func (f *fakePG) List(context.Context) ([]postgres.PgInstance, error) {
	return slices.Clone(f.list), f.listErr
}

func (f *fakePG) Databases(_ context.Context, id string) ([]postgres.PgDatabase, error) {
	if err := f.dbErr[id]; err != nil {
		return nil, err
	}
	var out []postgres.PgDatabase
	for _, n := range f.dbs[id] {
		out = append(out, postgres.PgDatabase{Name: n})
	}
	return out, nil
}

func (f *fakePG) ImportRole(_ context.Context, id, name, password string) (bool, error) {
	if f.roles[id] == nil {
		f.roles[id] = map[string]string{}
	}
	if _, ok := f.roles[id][name]; ok {
		return false, nil
	}
	f.roles[id][name] = password
	return true, nil
}

func (f *fakePG) DropRole(_ context.Context, id, role string) error {
	delete(f.roles[id], role)
	return nil
}

func (f *fakePG) Credentials(_ context.Context, id, role string) (string, *time.Time, error) {
	pw, ok := f.roles[id][role]
	if !ok {
		return "", nil, postgres.ErrNotFound
	}
	return pw, nil, nil
}

func (f *fakePG) create(_ context.Context, _ backups.Logger, name string, major int) (*postgres.PgInstance, error) {
	f.created = append(f.created, fmt.Sprintf("%s/%d", name, major))
	if f.failNew != nil {
		return nil, f.failNew
	}
	inst := postgres.PgInstance{ID: uuid.Must(uuid.NewV7()).String(), Name: name, Kind: postgres.KindManaged, Major: major, Port: 5440}
	f.list = append(f.list, inst)
	return &inst, nil
}

type fakeApps struct {
	list     []apps.App
	imported []apps.ImportApp
	deploys  []string
	failNew  error
	failChk  error
	github   []byte
	ghHere   bool
}

func (f *fakeApps) List(context.Context) ([]apps.App, error) { return slices.Clone(f.list), nil }

func (f *fakeApps) CheckImport(context.Context, apps.ImportApp) error { return f.failChk }

func (f *fakeApps) Import(_ context.Context, in apps.ImportApp) (*apps.ImportedApp, error) {
	if f.failNew != nil {
		return nil, f.failNew
	}
	if slices.ContainsFunc(f.list, func(a apps.App) bool { return a.Name == in.Name }) {
		return nil, apps.ErrExists
	}
	f.imported = append(f.imported, in)
	a := apps.App{ID: in.ID, Name: in.Name, Spec: in.Spec, Paused: in.Paused}
	f.list = append(f.list, a)
	return &apps.ImportedApp{App: &a}, nil
}

func (f *fakeApps) Deploy(_ context.Context, id string, req apps.ReleaseRequest) (string, error) {
	f.deploys = append(f.deploys, id+":"+req.Trigger)
	return "job-" + id, nil
}

func (f *fakeApps) ImportGitHubApp(_ context.Context, plain []byte) (bool, error) {
	if f.ghHere {
		return false, nil
	}
	f.github, f.ghHere = plain, true
	return true, nil
}

type fakeRegs struct{ list []registries.Registry }

func (f *fakeRegs) List(context.Context) ([]registries.Registry, error) {
	return slices.Clone(f.list), nil
}

func (f *fakeRegs) Create(_ context.Context, sp registries.Spec) (*registries.Registry, error) {
	reg := registries.Registry{ID: uuid.Must(uuid.NewV7()).String(), Name: sp.Name, Host: sp.Host, Username: sp.Username, HasPassword: sp.Password != nil && *sp.Password != ""}
	f.list = append(f.list, reg)
	return &reg, nil
}

type fakeVolumes struct {
	list  []containers.VolumeItem
	warns []string
}

func (f *fakeVolumes) ListVolumesWarn(context.Context) ([]containers.VolumeItem, []string, error) {
	return slices.Clone(f.list), slices.Clone(f.warns), nil
}

type fakeShield struct {
	modes map[string]string
	waf   map[string]shield.SiteWAF
}

func (f *fakeShield) SetSiteMode(_ context.Context, _ shield.Options, site, mode string) (*shield.Result, error) {
	f.modes[site] = mode
	return &shield.Result{}, nil
}

func (f *fakeShield) SetSiteWAF(_ context.Context, _ shield.Options, id string, in shield.SiteWAF) (*shield.Result, error) {
	f.waf[id] = in
	return &shield.Result{}, nil
}

type rig struct {
	t      *testing.T
	svc    *Service
	st     *store.Store
	box    *secrets.Box
	files  string
	stage  string
	data   *fakeData
	keys   *fakeKeys
	sites  *fakeSites
	certs  *fakeCerts
	shield *fakeShield
	pg     *fakePG
	apps   *fakeApps
	regs   *fakeRegs
	vols   *fakeVolumes
	jobs   []jobs.Spec
	ids    map[string]string
	cfg    *config.Config
	open   int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "staged.db")
	st := storetest.OpenAt(t, path)
	key := make([]byte, secrets.KeySize)
	key[0] = 7
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st, box: box, files: filepath.Join(root, "tree"), stage: uuid.Must(uuid.NewV7()).String(), ids: map[string]string{}}
	r.data = &fakeData{fail: map[string]error{}}
	r.keys = &fakeKeys{data: r.data, held: map[string]bool{}}
	r.sites = &fakeSites{fail: map[string]error{}, held: map[string]int{}, holdErr: map[string]error{}}
	r.certs = &fakeCerts{}
	r.sites.certs = r.certs
	r.shield = &fakeShield{modes: map[string]string{}, waf: map[string]shield.SiteWAF{}}
	r.pg = &fakePG{dbs: map[string][]string{}, dbErr: map[string]error{}, roles: map[string]map[string]string{}}
	r.apps, r.regs, r.vols = &fakeApps{}, &fakeRegs{}, &fakeVolumes{}
	r.cfg = &config.Config{Paths: config.Paths{Edge: "/opt/ingrest/edge", Sites: "/srv/sites", Apps: "/srv/apps"}}
	t.Cleanup(func() {
		if r.open != 0 {
			t.Errorf("stage left open %d times", r.open)
		}
		for name, n := range r.sites.held {
			if n != 0 {
				t.Errorf("site %s left held %d times", name, n)
			}
		}
	})
	r.svc = NewService(Deps{
		Stage: func() (*Staged, error) {
			r.open++
			return &Staged{
				ID: r.stage, Config: r.cfg, Key: key, Close: func() { r.open-- }, Report: backups.PanelRestoreReport{Set: "panel", Notes: []string{"the backup keeps the panel data in /data, this server in /opt/ingrest/data"}},
				Open: func(ctx context.Context) (*store.Store, error) { return store.Open(ctx, path) },
				ReadFile: func(p string, limit int64) ([]byte, error) {
					b, err := os.ReadFile(filepath.Join(r.files, p))
					if err == nil && int64(len(b)) > limit {
						err = errors.New("too large")
					}
					return b, err
				},
			}, nil
		},
		Submit: func(_ context.Context, stage string, spec jobs.Spec) (*jobs.Job, error) {
			if stage != r.stage {
				return nil, backups.ErrStageChanged
			}
			r.jobs = append(r.jobs, spec)
			return &jobs.Job{ID: uuid.Must(uuid.NewV7()).String()}, nil
		},
		Keys: r.keys, Sites: r.sites, Certs: r.certs, Shield: r.shield, PG: r.pg, CreatePG: r.pg.create, Apps: r.apps, Registries: r.regs, Volumes: r.vols, AppsDir: "/srv/apps", Data: root,
		Store: storetest.Open(t), SitesDir: "/srv/sites",
	})
	return r
}

func (r *rig) site(name string, spec string) string {
	r.t.Helper()
	return r.siteAs(uuid.Must(uuid.NewV7()).String(), name, spec)
}

func (r *rig) siteAs(id, name, spec string) string {
	r.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if err := r.st.Q.InsertSite(r.t.Context(), db.InsertSiteParams{ID: id, NodeID: store.LocalNode, Name: name, Type: "static", Enabled: 1, Spec: spec, CreatedAt: now, UpdatedAt: now}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.Q.UpsertSiteFile(r.t.Context(), db.UpsertSiteFileParams{SiteID: id, Conf: "# " + name, Base: "# " + name, Gen: "g1"}); err != nil {
		r.t.Fatal(err)
	}
	r.ids[name] = id
	return id
}

func (r *rig) credential(name string) string {
	r.t.Helper()
	return r.credentialAs(uuid.Must(uuid.NewV7()).String(), name)
}

func (r *rig) credentialAs(id, name string) string {
	r.t.Helper()
	sealed, err := r.box.Seal([]byte(`{"CLOUDFLARE_DNS_API_TOKEN":"tok-`+name+`"}`), "dns-credential:"+id)
	if err != nil {
		r.t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := r.st.Q.InsertDNSCredential(r.t.Context(), db.InsertDNSCredentialParams{ID: id, Name: name, Provider: "cloudflare", Secrets: sealed, Zones: `["example.com"]`, CreatedAt: now, UpdatedAt: now}); err != nil {
		r.t.Fatal(err)
	}
	r.ids["cred:"+name] = id
	return id
}

func (r *rig) cert(name, cred string, files bool, domains ...string) string {
	r.t.Helper()
	return r.certAs(uuid.Must(uuid.NewV7()).String(), name, cred, files, domains...)
}

func (r *rig) certAs(id, name, cred string, files bool, domains ...string) string {
	r.t.Helper()
	sp, _ := json.Marshal(certs.CertSpec{Domains: domains, CA: "letsencrypt", Challenge: "dns", DNSCredential: cred, Deploy: &certs.Deploy{Export: true}})
	subj, _ := json.Marshal(domains)
	now := time.Now().UTC()
	if err := r.st.Q.InsertCertificate(r.t.Context(), db.InsertCertificateParams{ID: id, NodeID: store.LocalNode, Name: name, Source: "acme", Spec: string(sp), Status: "valid", CreatedAt: now, UpdatedAt: now}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.DB.ExecContext(r.t.Context(), "UPDATE certificates SET subjects = ? WHERE id = ?", string(subj), id); err != nil {
		r.t.Fatal(err)
	}
	if files {
		dir := filepath.Join(r.files, "/opt/ingrest/edge/certs", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			r.t.Fatal(err)
		}
		for f, text := range map[string]string{certs.ChainFile: "chain-" + name, certs.KeyFile: "key-" + name} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	r.ids["cert:"+name] = id
	return id
}

func (r *rig) outcome(res *MigrateResult, kind, name string) MigrateOutcome {
	r.t.Helper()
	i := slices.IndexFunc(res.Outcomes, func(o MigrateOutcome) bool { return o.Kind == kind && o.Name == name })
	if i < 0 {
		r.t.Fatalf("no %s %s in %+v", kind, name, res.Outcomes)
	}
	return res.Outcomes[i]
}

func (r *rig) run(choices ...MigrateSiteChoice) (*MigrateResult, error) {
	r.t.Helper()
	if _, err := r.svc.Import(r.t.Context(), MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: choices}, "admin"); err != nil {
		r.t.Fatal(err)
	}
	spec := r.jobs[len(r.jobs)-1]
	p := spec.Params.(ImportParams)
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), `"keys"`) {
		r.t.Fatalf("job params hold the keys: %s", raw)
	}
	return r.svc.Run(r.t.Context(), &testLog{}, "job1", "admin", p)
}

func fixture(t *testing.T) *rig {
	r := newRig(t)
	ctx := t.Context()
	cred := r.credential("cf")
	shopCert := r.cert("shop", cred, true, "shop.example.com")
	r.cert("unused", "", true, "unused.example.com")
	r.site("shop", `{"domains":["shop.example.com"],"root":"public","tls":{"certificate":"`+shopCert+`","http3":true}}`)
	r.site("blog", `{"domains":["blog.example.com"]}`)
	r.site("app-site", `{"domains":["app.example.com"]}`)
	now := time.Now().UTC()
	if _, err := r.st.DB.ExecContext(ctx, "INSERT INTO apps (id, node_id, name, spec, webhook_secret, site_id, created_at, updated_at) VALUES (?, 'local', 'web', '{}', x'00', ?, ?, ?)", uuid.Must(uuid.NewV7()).String(), r.ids["app-site"], now, now); err != nil {
		t.Fatal(err)
	}
	cfg := shield.Config{
		Sites:   map[string]string{r.ids["shop"]: shield.ModeChallenge},
		Presets: []string{"generic"},
		WAF: shield.WAFConfig{
			Sites:      map[string]shield.WAFSite{r.ids["shop"]: {Mode: "block", Paranoia: 2, Inbound: 5, Outbound: 4}},
			Exclusions: []shield.WAFExclusion{{ID: "e1", Rule: 942100, Sites: []string{r.ids["shop"]}}, {ID: "e2", Rule: 941100, Sites: []string{r.ids["shop"], r.ids["blog"]}}},
		},
	}
	if err := store.SaveJSON(ctx, r.st.Q, "shield.config", cfg); err != nil {
		t.Fatal(err)
	}
	r.data.latest = []backups.ForeignLatest{
		{Source: "s-old", Set: "files", Storage: "far", Snapshot: strings.Repeat("a", 64), Time: now.Add(-time.Hour), Paths: []string{"/srv/sites"}},
		{Source: "s-new", Set: "shop", Storage: "far", Snapshot: strings.Repeat("b", 64), Time: now, Paths: []string{"/srv/sites/shop", "/srv/sites/shop2"}},
		{Source: "s-other", Set: "other", Storage: "far", Snapshot: strings.Repeat("c", 64), Time: now, Paths: []string{"/srv/sites/shop2", "/srv/sites/sho", "/var/www"}},
	}
	return r
}

func TestMigrateInventory(t *testing.T) {
	r := fixture(t)
	r.sites.list = []sites.Site{{ID: uuid.Must(uuid.NewV7()).String(), Name: "blog"}, {ID: uuid.Must(uuid.NewV7()).String(), Name: "news", Spec: sites.Spec{Domains: []string{"x.example.com"}}}}
	inv, err := r.svc.Inventory(t.Context(), "keys", "")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Stage != r.stage || len(inv.Sites) != 2 || len(inv.Owned) != 1 || inv.Owned[0].Name != "app-site" || !strings.Contains(inv.Owned[0].Reason, "web") {
		t.Fatalf("inventory %+v", inv)
	}
	by := map[string]MigrateSite{}
	for _, s := range inv.Sites {
		by[s.Name] = s
	}
	shop, blog := by["shop"], by["blog"]
	if shop.Blocker != "" || shop.Certificate != "shop" || shop.Folder != "/srv/sites/shop" || len(shop.Data) != 2 {
		t.Fatalf("shop %+v", shop)
	}
	if d := shop.Data[0]; d.Source != "s-new" || d.Item != "path:/srv/sites/shop" || d.Subpath != "" {
		t.Fatalf("newest data %+v", d)
	}
	if d := shop.Data[1]; d.Source != "s-old" || d.Item != "path:/srv/sites" || d.Subpath != "shop" {
		t.Fatalf("parent data %+v", d)
	}
	if !strings.Contains(blog.Blocker, "named blog") || len(blog.Data) != 1 {
		t.Fatalf("blog %+v", blog)
	}
	if len(inv.Certificates) != 1 || inv.Certificates[0].Name != "shop" || inv.Certificates[0].DNSCredential != "cf" || len(inv.Certificates[0].Notes) != 1 {
		t.Fatalf("certificates %+v", inv.Certificates)
	}
	if len(inv.Notes) != 2 || !strings.Contains(inv.Notes[1], "Shield rules") {
		t.Fatalf("notes %q", inv.Notes)
	}
	if r.data.closed != 1 {
		t.Fatalf("keys left open: %d", r.data.closed)
	}

	r.sites.list = append(r.sites.list, sites.Site{ID: r.ids["shop"], Name: "shop"})
	inv, err = r.svc.Inventory(t.Context(), "keys", "")
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(inv.Sites, func(s MigrateSite) bool { return s.Name == "shop" }); i < 0 || !inv.Sites[i].Imported || inv.Sites[i].Blocker != "" {
		t.Fatalf("imported shop %+v", inv.Sites)
	}
	r.sites.list = []sites.Site{{ID: uuid.Must(uuid.NewV7()).String(), Name: "news", Spec: sites.Spec{Domains: []string{"shop.example.com"}}}}
	inv, _ = r.svc.Inventory(t.Context(), "keys", "")
	if i := slices.IndexFunc(inv.Sites, func(s MigrateSite) bool { return s.Name == "shop" }); !strings.Contains(inv.Sites[i].Blocker, "news here serves shop.example.com") {
		t.Fatalf("domain blocker %+v", inv.Sites[i])
	}
}

func TestMigrateImportChecks(t *testing.T) {
	r := fixture(t)
	ctx := t.Context()
	shop := r.ids["shop"]
	good := &MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: "path:/srv/sites/shop"}
	for name, c := range map[string]struct {
		in    MigrateImportInput
		field string
	}{
		"twice":         {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop}, {ID: shop}}}, "sites[1].id"},
		"volume item":   {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "volume:docker/x"}}}}, "sites[0].data.item"},
		"abs subpath":   {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/sites", Subpath: "/etc"}}}}, "sites[0].data"},
		"dots subpath":  {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/sites", Subpath: "shop/../.."}}}}, "sites[0].data"},
		"apps root":     {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/apps"}}}}, "sites[0].data"},
		"sites root":    {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/sites"}}}}, "sites[0].data"},
		"other site":    {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/sites/blog"}}}}, "sites[0].data"},
		"other subpath": {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/sites", Subpath: "blog"}}}}, "sites[0].data"},
		"unclean item":  {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/apps/../sites/shop"}}}}, "sites[0].data"},
		"unknown site":  {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: uuid.Must(uuid.NewV7()).String()}}}, "sites[0].id"},
		"app site":      {MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: r.ids["app-site"]}}}, "sites[0].id"},
		"bad keys":      {MigrateImportInput{Keys: "nope", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop}}}, "keys"},
	} {
		_, err := r.svc.Import(ctx, c.in, "admin")
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != c.field {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := r.svc.Import(ctx, MigrateImportInput{Keys: "keys", Stage: uuid.Must(uuid.NewV7()).String(), Sites: []MigrateSiteChoice{{ID: shop}}}, "admin"); !errors.Is(err, backups.ErrStageChanged) {
		t.Fatalf("old stage: %v", err)
	}
	if len(r.jobs) != 0 || len(r.keys.held) != 0 {
		t.Fatalf("refused imports left jobs %d or keys %d", len(r.jobs), len(r.keys.held))
	}
	if _, err := r.svc.Run(ctx, &testLog{}, "j", "admin", ImportParams{Request: "gone", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop}}}); !errors.Is(err, backups.ErrRequestGone) {
		t.Fatalf("lost request: %v", err)
	}
	r.keys.held["crafted"] = true
	res, err := r.svc.Run(ctx, &testLog{}, "j", "admin", ImportParams{Request: "crafted", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/srv/apps"}}}})
	if err == nil || r.outcome(res, "files", "shop").Action != "failed" || r.outcome(res, "site", "shop").Action != "skipped" || len(r.data.restored) != 0 || len(r.sites.imported) != 0 || len(r.certs.imports) != 0 || len(r.certs.credIn) != 0 {
		t.Fatalf("crafted pick in the job: %v %+v restored %+v", err, res, r.data.restored)
	}
	if _, err := r.svc.Import(ctx, MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: good}}}, "admin"); err != nil {
		t.Fatalf("good pick: %v", err)
	}
	r.cfg.Paths.Sites = "/var/www"
	if _, err := r.svc.Import(ctx, MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: shop, Data: &MigratePick{Source: "s", Snapshot: good.Snapshot, Item: "path:/var/www/shop"}}}}, "admin"); fieldOf(err) != "sites[0].data" {
		t.Fatalf("files from another sites folder: %v", err)
	}
	inv, err := r.svc.Inventory(ctx, "keys", "")
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(inv.Sites, func(s MigrateSite) bool { return s.Name == "shop" }); inv.Sites[i].Folder != "/var/www/shop" || len(inv.Sites[i].Data) != 0 || !strings.Contains(strings.Join(inv.Notes, " "), "keeps site folders in /var/www") {
		t.Fatalf("inventory with another sites folder %+v %q", inv.Sites[i], inv.Notes)
	}
}

func fieldOf(err error) string {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestMigrateRerunAfterNewIDs(t *testing.T) {
	r := fixture(t)
	r.siteAs("legacy-1", "legacy", `{"domains":["legacy.example.com"],"tls":{"certificate":"`+r.ids["cert:shop"]+`"}}`)
	other := r.cert("other", r.ids["cred:cf"], true, "other.example.com")
	r.site("shop2", `{"domains":["shop2.example.com"],"tls":{"certificate":"`+other+`"}}`)
	r.site("shop3", `{"domains":["shop3.example.com"],"tls":{"certificate":"`+r.ids["cert:shop"]+`"}}`)
	r.sites.list = []sites.Site{{ID: r.ids["shop"], Name: "older", Spec: sites.Spec{Domains: []string{"older.example.com"}}}}
	r.certs.certs = []certs.Certificate{{ID: r.ids["cert:shop"], Name: "older", Subjects: []string{"older.example.com"}}}
	r.certs.creds = []certs.Credential{{ID: r.ids["cred:cf"], Name: "cf", Provider: "route53"}}
	moved, credID, certID := "", "", ""
	for round := range 3 {
		res, err := r.run(MigrateSiteChoice{ID: "legacy-1"})
		if err != nil {
			t.Fatalf("round %d: %v %+v", round, err, res)
		}
		site := r.outcome(res, "site", "legacy")
		if round == 0 {
			cert, cred := r.outcome(res, "certificate", "shop"), r.outcome(res, "dns_credential", "cf")
			if site.ID == "legacy-1" || cert.ID == r.ids["cert:shop"] || cred.ID == r.ids["cred:cf"] {
				t.Fatalf("kept a taken id: %+v %+v %+v", site, cert, cred)
			}
			if site.Action != "imported" || cert.Action != "imported" || cred.Action != "imported" {
				t.Fatalf("first run: %+v %+v %+v", site, cert, cred)
			}
			moved, credID, certID = site.ID, cred.ID, cert.ID
		} else if site.Action != "reused" || site.ID != moved || len(res.Outcomes) != 1 {
			t.Fatalf("round %d: %+v", round, res.Outcomes)
		}
		if len(r.sites.imported) != 1 || len(r.certs.imports) != 1 || len(r.certs.credIn) != 1 {
			t.Fatalf("round %d repeated work: sites %d certs %d creds %d", round, len(r.sites.imported), len(r.certs.imports), len(r.certs.credIn))
		}
		inv, err := r.svc.Inventory(t.Context(), "keys", "")
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(inv.Sites, func(s MigrateSite) bool { return s.Name == "legacy" }); !inv.Sites[i].Imported || inv.Sites[i].Blocker != "" {
			t.Fatalf("round %d inventory %+v", round, inv.Sites[i])
		}
		if round == 1 {
			i := slices.IndexFunc(r.sites.list, func(s sites.Site) bool { return s.ID == moved })
			r.sites.list[i].Name = "legacy-renamed"
		}
	}
	res, err := r.run(MigrateSiteChoice{ID: r.ids["shop"]})
	if err != nil || r.outcome(res, "site", "shop").Action != "reused" || len(r.sites.imported) != 1 {
		t.Fatalf("a site with the same id under another name: %v %+v", err, res)
	}
	res, err = r.run(MigrateSiteChoice{ID: r.ids["shop2"]})
	if err != nil {
		t.Fatalf("second site: %v %+v", err, res)
	}
	if o := r.outcome(res, "dns_credential", "cf"); o.Action != "reused" || o.ID != credID || len(r.certs.credIn) != 1 {
		t.Fatalf("credential moved under a new id was not reused: %+v", o)
	}
	if c := r.certs.imports[len(r.certs.imports)-1]; c.Spec.DNSCredential != credID {
		t.Fatalf("second certificate kept the old credential id: %+v", c.Spec)
	}
	res, err = r.run(MigrateSiteChoice{ID: r.ids["shop3"]})
	if err != nil {
		t.Fatalf("third site: %v %+v", err, res)
	}
	if o := r.outcome(res, "certificate", "shop"); o.Action != "reused" || o.ID != certID || len(r.certs.imports) != 2 {
		t.Fatalf("certificate moved under a new id was imported again: %+v, imports %d", o, len(r.certs.imports))
	}
	if got := r.sites.imported[len(r.sites.imported)-1]; !strings.Contains(string(got.Spec), certID) {
		t.Fatalf("third site points at the old certificate id: %s", got.Spec)
	}
}

func TestMigrateCredentialByName(t *testing.T) {
	r := fixture(t)
	local := uuid.Must(uuid.NewV7()).String()
	r.certs.creds = []certs.Credential{{ID: local, Name: "cf", Provider: "cloudflare"}}
	res, err := r.run(MigrateSiteChoice{ID: r.ids["shop"]})
	if err != nil || r.outcome(res, "dns_credential", "cf").ID != local {
		t.Fatalf("same name credential: %v %+v", err, res)
	}
	r.certs.creds[0].Name = "cf-main"
	other := r.cert("other", r.ids["cred:cf"], true, "other.example.com")
	r.site("shop2", `{"domains":["shop2.example.com"],"tls":{"certificate":"`+other+`"}}`)
	res, err = r.run(MigrateSiteChoice{ID: r.ids["shop2"]})
	if err != nil {
		t.Fatalf("second run: %v %+v", err, res)
	}
	if o := r.outcome(res, "dns_credential", "cf"); o.Action != "reused" || o.ID != local || len(r.certs.credIn) != 0 {
		t.Fatalf("a renamed credential was imported again: %+v, imports %d", o, len(r.certs.credIn))
	}
}

func TestMigrateKeepsOtherIDLinks(t *testing.T) {
	r := fixture(t)
	r.siteAs("legacy-1", "legacy", `{"domains":["legacy.example.com"]}`)
	r.sites.onImport = func() {
		if err := store.SaveJSON(t.Context(), r.svc.deps.Store.Q, idsKey, map[string]string{"site:elsewhere": "x"}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := r.run(MigrateSiteChoice{ID: "legacy-1"})
	if err != nil {
		t.Fatalf("run: %v %+v", err, res)
	}
	got, err := r.svc.ids(t.Context())
	if err != nil || got["site:elsewhere"] != "x" || got["site:legacy-1"] != r.outcome(res, "site", "legacy").ID {
		t.Fatalf("id links %v %v", got, err)
	}
}

func TestMigrateRunOrder(t *testing.T) {
	r := fixture(t)
	parent := func(name string) *MigratePick {
		return &MigratePick{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "path:/srv/sites", Subpath: name}
	}
	r.certs.listErr = errors.New("database is locked")
	r.keys.held["early"] = true
	if _, err := r.svc.Run(t.Context(), &testLog{}, "j", "admin", ImportParams{Request: "early", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: r.ids["shop"], Data: parent("shop")}}}); err == nil || len(r.data.restored) != 0 {
		t.Fatalf("a failed read before the run wrote files: %v %+v", err, r.data.restored)
	}
	r.certs.listErr = nil

	r.sites.onImport = func() {
		if !slices.ContainsFunc(r.sites.list, func(s sites.Site) bool { return s.Name == "blog" }) {
			r.sites.list = append(r.sites.list, sites.Site{ID: uuid.Must(uuid.NewV7()).String(), Name: "blog"})
		}
	}
	res, err := r.run(MigrateSiteChoice{ID: r.ids["shop"], Data: parent("shop")}, MigrateSiteChoice{ID: r.ids["blog"], Data: parent("blog")})
	if err == nil || r.outcome(res, "site", "shop").Action != "imported" || !strings.Contains(r.outcome(res, "site", "blog").Error, "named blog exists") {
		t.Fatalf("site created during the run: %v %+v", err, res)
	}
	if len(r.data.restored) != 1 || r.data.restored[0].Subpaths["path:/srv/sites"][0] != "shop" {
		t.Fatalf("files of a site created during the run were replaced: %+v", r.data.restored)
	}
	kinds := []string{}
	for _, o := range res.Outcomes {
		kinds = append(kinds, o.Kind+":"+o.Name)
	}
	if want := []string{"files:shop", "dns_credential:cf", "certificate:shop", "site:shop", "site:blog"}; !slices.Equal(kinds, want) {
		t.Fatalf("order %v, want %v", kinds, want)
	}

	r.sites.onImport = nil
	r.site("dupa", `{"domains":["dupab.example.com"]}`)
	r.site("dupb", `{"domains":["dupab.example.com"]}`)
	r.data.fail["path:/srv/sites/dupa"] = errors.New("storage unreachable")
	res, err = r.run(MigrateSiteChoice{ID: r.ids["dupa"], Data: &MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: "path:/srv/sites/dupa"}}, MigrateSiteChoice{ID: r.ids["dupb"]})
	if err == nil || r.outcome(res, "site", "dupa").Action != "skipped" || r.outcome(res, "site", "dupb").Action != "imported" {
		t.Fatalf("a failed site blocked another one with its domain: %v %+v", err, res)
	}
}

func TestMigrateHoldsSite(t *testing.T) {
	r := fixture(t)
	pick := func(name string) *MigratePick {
		return &MigratePick{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "path:/srv/sites", Subpath: name}
	}
	r.data.onRestore = func(in backups.ForeignInPlace) {
		if name := in.Subpaths["path:/srv/sites"][0]; r.sites.held[name] != 1 {
			t.Errorf("files of %s restored without its hold: %v", name, r.sites.held)
		}
	}
	r.sites.holdErr["blog"] = errors.New("a site named blog is being created")
	res, err := r.run(MigrateSiteChoice{ID: r.ids["blog"], Data: pick("blog")}, MigrateSiteChoice{ID: r.ids["shop"], Data: pick("shop")})
	if err == nil || r.outcome(res, "site", "blog").Action != "skipped" || !strings.Contains(r.outcome(res, "site", "blog").Error, "being created") {
		t.Fatalf("a refused hold: %v %+v", err, res)
	}
	if len(r.data.restored) != 1 || r.data.restored[0].Subpaths["path:/srv/sites"][0] != "shop" || r.outcome(res, "site", "shop").Action != "imported" {
		t.Fatalf("files of a site without a hold: %+v %+v", r.data.restored, res)
	}
	if r.sites.held["shop"] != 0 || r.sites.held["blog"] != 0 {
		t.Fatalf("holds kept after the run: %v", r.sites.held)
	}
	delete(r.sites.holdErr, "blog")
	r.sites.fail["blog"] = errors.New("nginx -t failed")
	if res, err = r.run(MigrateSiteChoice{ID: r.ids["blog"], Data: pick("blog")}); err == nil || r.outcome(res, "site", "blog").Action != "failed" || r.sites.held["blog"] != 0 {
		t.Fatalf("a failed import kept its hold: %v %+v %v", err, res, r.sites.held)
	}
}

func TestMigratePickPaths(t *testing.T) {
	for _, c := range []struct {
		item, sub string
		ok        bool
	}{
		{"path:/srv/sites/shop", "", true},
		{"path:/srv/sites", "shop", true},
		{"path:/srv/sites/", "shop", false},
		{"path:/srv//sites", "shop", false},
		{"path:/srv/sites", "shop/", false},
		{"path:/srv/sites", "./shop", false},
		{"path:/srv", "sites/shop", true},
		{"path:/srv/sites/shop", "..", false},
		{"path:/srv/sites", "", false},
		{"path:/srv/sites/shop", ".", false},
		{"path:/srv/apps/../sites/shop", "", false},
		{"path:/srv/sites", "shop/../shop", false},
		{"path:/srv/sites", "/shop", false},
		{"path:srv/sites/shop", "", false},
		{"path:/srv/sites", "blog", false},
	} {
		err := checkPick("/srv/sites/shop", MigratePick{Item: c.item, Subpath: c.sub})
		if (err == nil) != c.ok {
			t.Errorf("%s + %q: %v", c.item, c.sub, err)
		}
	}
}

func TestMigrateRunChecksEachSite(t *testing.T) {
	r := fixture(t)
	gone := r.cert("gone", "", false, "gone.example.com")
	r.site("nocert", `{"domains":["nocert.example.com"],"tls":{"certificate":"`+gone+`"}}`)
	r.site("dup1", `{"domains":["dup.example.com"]}`)
	r.site("dup2", `{"domains":["www.example.com","dup.example.com"]}`)
	inv, err := r.svc.Inventory(t.Context(), "keys", "")
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(inv.Certificates, func(c MigrateCertificate) bool { return c.Name == "gone" }); i < 0 || !strings.Contains(strings.Join(inv.Certificates[i].Notes, " "), "no files") {
		t.Fatalf("certificate without files %+v", inv.Certificates)
	}
	if i := slices.IndexFunc(inv.Certificates, func(c MigrateCertificate) bool { return c.Name == "shop" }); strings.Contains(strings.Join(inv.Certificates[i].Notes, " "), "no files") {
		t.Fatalf("certificate with files %+v", inv.Certificates[i])
	}
	ff := r.cert("ff", r.ids["cred:cf"], true, "ff.example.com")
	r.site("ff", `{"domains":["ff.example.com"],"tls":{"certificate":"`+ff+`"}}`)
	r.data.fail["path:/srv/sites/ff"] = errors.New("storage unreachable")
	r.sites.list = []sites.Site{{ID: uuid.Must(uuid.NewV7()).String(), Name: "news", Spec: sites.Spec{Domains: []string{"shop.example.com"}}}}
	res, err := r.run(MigrateSiteChoice{ID: r.ids["shop"]}, MigrateSiteChoice{ID: r.ids["dup1"]}, MigrateSiteChoice{ID: r.ids["dup2"]},
		MigrateSiteChoice{ID: r.ids["ff"], Data: &MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: "path:/srv/sites/ff"}})
	if err == nil {
		t.Fatalf("blocked sites passed: %+v", res)
	}
	if o := r.outcome(res, "site", "shop"); o.Action != "skipped" || !strings.Contains(o.Error, "serves shop.example.com") {
		t.Fatalf("blocked shop %+v", o)
	}
	if o := r.outcome(res, "files", "ff"); o.Action != "failed" || r.outcome(res, "site", "ff").Action != "skipped" {
		t.Fatalf("site whose files failed %+v", res.Outcomes)
	}
	if len(r.certs.imports) != 0 || len(r.certs.credIn) != 0 || slices.ContainsFunc(res.Outcomes, func(o MigrateOutcome) bool { return o.Kind != "site" && o.Kind != "files" }) {
		t.Fatalf("a skipped site left its certificate or credential: %+v", res.Outcomes)
	}
	if o := r.outcome(res, "site", "dup1"); o.Action != "imported" {
		t.Fatalf("dup1 %+v", o)
	}
	if o := r.outcome(res, "site", "dup2"); o.Action != "skipped" || !strings.Contains(o.Error, "the site dup1 here serves dup.example.com") {
		t.Fatalf("second site with the same domain %+v", o)
	}
	if len(r.sites.imported) != 1 {
		t.Fatalf("imported %d", len(r.sites.imported))
	}
}

func TestMigrateRun(t *testing.T) {
	r := fixture(t)
	shop, blog := r.ids["shop"], r.ids["blog"]
	pick := &MigratePick{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "path:/srv/sites", Subpath: "shop"}
	res, err := r.run(MigrateSiteChoice{ID: shop, Data: pick}, MigrateSiteChoice{ID: blog})
	if err != nil {
		t.Fatalf("run: %v %+v", err, res)
	}
	if o := r.outcome(res, "dns_credential", "cf"); o.Action != "imported" || o.ID != r.ids["cred:cf"] {
		t.Fatalf("credential %+v", o)
	}
	if in := r.certs.credIn[0]; in.Values["CLOUDFLARE_DNS_API_TOKEN"] != "tok-cf" || in.Provider != "cloudflare" || !slices.Equal(in.Zones, []string{"example.com"}) {
		t.Fatalf("credential import %+v", in)
	}
	if o := r.outcome(res, "certificate", "shop"); o.Action != "imported" || o.ID != r.ids["cert:shop"] || len(o.Notes) != 1 {
		t.Fatalf("certificate %+v", o)
	}
	if in := r.certs.imports[0]; string(in.Chain) != "chain-shop" || string(in.Key) != "key-shop" || in.Spec.DNSCredential != r.ids["cred:cf"] || len(r.certs.imports) != 1 {
		t.Fatalf("certificate import %+v", r.certs.imports)
	}
	if len(r.data.restored) != 1 || !slices.Equal(r.data.restored[0].Subpaths["path:/srv/sites"], []string{"shop"}) {
		t.Fatalf("files %+v", r.data.restored)
	}
	if o := r.outcome(res, "files", "shop"); o.Action != "imported" || len(o.Notes) != 1 {
		t.Fatalf("files outcome %+v", o)
	}
	if o := r.outcome(res, "site", "shop"); o.Action != "imported" || o.ID != shop {
		t.Fatalf("site %+v", o)
	}
	if got := r.sites.imported[0]; got.File == nil || got.File.Conf != "# shop" || !strings.Contains(string(got.Spec), `"http3":true`) {
		t.Fatalf("site import %+v", got)
	}
	if r.shield.modes[shop] != shield.ModeChallenge || r.shield.waf[shop].Profile == nil || r.shield.waf[shop].Profile.Paranoia != 2 || len(r.shield.waf[shop].Exclusions) != 1 || r.shield.waf[shop].Exclusions[0].Rule != 942100 || r.shield.waf[shop].Exclusions[0].ID != "" {
		t.Fatalf("shield %+v %+v", r.shield.modes, r.shield.waf)
	}
	if _, ok := r.shield.modes[blog]; ok {
		t.Fatalf("blog got a Shield mode: %+v", r.shield.modes)
	}

	res, err = r.run(MigrateSiteChoice{ID: shop, Data: pick})
	if err != nil {
		t.Fatalf("rerun: %v %+v", err, res)
	}
	if o := r.outcome(res, "site", "shop"); o.Action != "reused" {
		t.Fatalf("rerun site %+v", o)
	}
	for _, kind := range []string{"dns_credential", "certificate"} {
		if i := slices.IndexFunc(res.Outcomes, func(o MigrateOutcome) bool { return o.Kind == kind && o.Action != "reused" }); i >= 0 {
			t.Fatalf("rerun %s %+v", kind, res.Outcomes[i])
		}
	}
	if len(r.data.restored) != 1 || len(r.sites.imported) != 2 || len(r.certs.imports) != 1 || len(r.certs.credIn) != 1 {
		t.Fatalf("rerun repeated work: files %d sites %d certs %d creds %d", len(r.data.restored), len(r.sites.imported), len(r.certs.imports), len(r.certs.credIn))
	}
}

func TestMigrateRunPartial(t *testing.T) {
	r := fixture(t)
	gone := r.cert("gone", "", false, "gone.example.com")
	r.site("nocert", `{"domains":["nocert.example.com"],"tls":{"certificate":"`+gone+`"}}`)
	r.site("nodata", `{"domains":["nodata.example.com"]}`)
	r.certs.certs = []certs.Certificate{{ID: r.ids["cert:shop"], Name: "shop", Subjects: []string{"other.example.com"}}}
	r.certs.creds = []certs.Credential{{ID: uuid.Must(uuid.NewV7()).String(), Name: "cf", Provider: "cloudflare"}}
	r.data.fail["path:/srv/sites/nodata"] = errors.New("storage unreachable")
	res, err := r.run(
		MigrateSiteChoice{ID: r.ids["shop"]},
		MigrateSiteChoice{ID: r.ids["nocert"]},
		MigrateSiteChoice{ID: r.ids["nodata"], Data: &MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: "path:/srv/sites/nodata"}},
	)
	if err == nil {
		t.Fatalf("partial run passed: %+v", res)
	}
	if o := r.outcome(res, "dns_credential", "cf"); o.Action != "reused" || o.ID != r.certs.creds[0].ID {
		t.Fatalf("same name credential %+v", o)
	}
	cert := r.outcome(res, "certificate", "shop")
	if cert.Action != "imported" || cert.ID == r.ids["cert:shop"] || !strings.Contains(strings.Join(cert.Notes, " "), "shop-2") {
		t.Fatalf("taken certificate id %+v", cert)
	}
	if r.certs.imports[0].Spec.DNSCredential != r.certs.creds[0].ID {
		t.Fatalf("certificate kept the old credential id: %+v", r.certs.imports[0].Spec)
	}
	if !strings.Contains(string(r.sites.imported[0].Spec), cert.ID) {
		t.Fatalf("site spec kept the old certificate id: %s", r.sites.imported[0].Spec)
	}
	if o := r.outcome(res, "certificate", "gone"); o.Action != "failed" {
		t.Fatalf("missing certificate files %+v", o)
	}
	nocert := r.outcome(res, "site", "nocert")
	if len(r.sites.imported) != 2 {
		t.Fatalf("imported sites %d: %+v", len(r.sites.imported), res.Outcomes)
	}
	var nocertSpec sites.Spec
	if err := json.Unmarshal(r.sites.imported[1].Spec, &nocertSpec); err != nil || nocertSpec.TLS != nil || len(nocertSpec.Domains) != 1 {
		t.Fatalf("site without its certificate kept TLS: %s %v", r.sites.imported[1].Spec, err)
	}
	if nocert.Action != "imported" || !strings.Contains(strings.Join(nocert.Notes, " "), "did not move") || strings.Contains(string(r.sites.imported[1].Spec), gone) {
		t.Fatalf("site without its certificate %+v %s", nocert, r.sites.imported[1].Spec)
	}
	if o := r.outcome(res, "files", "nodata"); o.Action != "failed" {
		t.Fatalf("failed files %+v", o)
	}
	if o := r.outcome(res, "site", "nodata"); o.Action != "skipped" || len(r.sites.imported) != 2 {
		t.Fatalf("site without files %+v, imported %d", o, len(r.sites.imported))
	}

	r.sites.fail["blog"] = errors.New("nginx -t failed")
	res, err = r.run(MigrateSiteChoice{ID: r.ids["blog"]})
	if err == nil || r.outcome(res, "site", "blog").Action != "failed" {
		t.Fatalf("failed site %+v %v", res, err)
	}
}

func TestMigrateRefusesOddSiteNames(t *testing.T) {
	r := fixture(t)
	ctx := t.Context()
	r.sites.list = []sites.Site{{ID: uuid.Must(uuid.NewV7()).String(), Name: "victim"}}
	r.data.latest = append(r.data.latest, backups.ForeignLatest{Source: "s-apps", Set: "apps", Storage: "far", Snapshot: strings.Repeat("d", 64), Time: time.Now().UTC(), Paths: []string{"/srv/apps"}})
	odd := []string{"../sites/victim", "x/../victim", "../apps/web", "Bad_Name", "ingrest-x"}
	for i, name := range odd {
		r.site(name, fmt.Sprintf(`{"domains":["odd%d.example.com"]}`, i))
	}
	untouched := func(step string) {
		t.Helper()
		if len(r.data.restored) != 0 || len(r.sites.imported) != 0 || len(r.jobs) != 0 {
			t.Fatalf("%s: restored %+v, imported %+v, jobs %d", step, r.data.restored, r.sites.imported, len(r.jobs))
		}
	}
	inv, err := r.svc.Inventory(ctx, "keys", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range odd {
		i := slices.IndexFunc(inv.Sites, func(s MigrateSite) bool { return s.Name == name })
		if i < 0 || inv.Sites[i].Blocker == "" || inv.Sites[i].Imported {
			t.Fatalf("site %q offered: %+v", name, inv.Sites)
		}
	}
	untouched("inventory")
	for _, name := range odd {
		rel, _ := filepath.Rel("/srv/sites", filepath.Join("/srv/sites", name))
		pick := &MigratePick{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "path:/srv/sites", Subpath: rel}
		if strings.HasPrefix(name, "../apps/") {
			pick = &MigratePick{Source: "s-apps", Snapshot: strings.Repeat("d", 64), Item: "path:/srv/apps", Subpath: strings.TrimPrefix(name, "../apps/")}
		}
		if err := checkPick(filepath.Join("/srv/sites", name), *pick); err != nil {
			t.Fatalf("pick for %q: %v", name, err)
		}
		for _, data := range []*MigratePick{nil, pick} {
			_, err := r.svc.Import(ctx, MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: r.ids[name], Data: data}}}, "admin")
			if fieldOf(err) != "sites[0].id" {
				t.Fatalf("import of %q with data %v: %v", name, data != nil, err)
			}
			untouched("import " + name)
		}
		r.keys.held["crafted"] = true
		res, err := r.svc.Run(ctx, &testLog{}, "j", "admin", ImportParams{Request: "crafted", Stage: r.stage, Sites: []MigrateSiteChoice{{ID: r.ids[name], Data: pick}}})
		if o := r.outcome(res, "site", name); err == nil || o.Action != "skipped" || o.Error == "" {
			t.Fatalf("run of %q: %v %+v", name, err, o)
		}
		untouched("run " + name)
	}
}

func TestMigrateNewIDsForOddForeignIDs(t *testing.T) {
	r := newRig(t)
	cred := r.credentialAs("cred-1", "cf")
	odd := "../../../../tmp/zzevil"
	r.certAs(odd, "evil", cred, true, "evil.example.com")
	r.site("evil", `{"domains":["evil.example.com"],"tls":{"certificate":"`+odd+`"}}`)
	for round := range 2 {
		res, err := r.run(MigrateSiteChoice{ID: r.ids["evil"]})
		if err != nil {
			t.Fatalf("round %d: %v %+v", round, err, res)
		}
		if len(r.certs.imports) != 1 || len(r.certs.credIn) != 1 {
			t.Fatalf("round %d: certificates %+v credentials %+v", round, r.certs.imports, r.certs.credIn)
		}
		in, cr := r.certs.imports[0], r.certs.credIn[0]
		if !store.ValidID(in.ID) || !store.ValidID(cr.ID) || in.Spec.DNSCredential != cr.ID {
			t.Fatalf("round %d: ids from the backup reached the import: %q %q %q", round, in.ID, cr.ID, in.Spec.DNSCredential)
		}
		site := r.outcome(res, "site", "evil")
		if round == 0 && (site.Action != "imported" || r.outcome(res, "certificate", "evil").ID != in.ID || r.outcome(res, "dns_credential", "cf").ID != cr.ID) {
			t.Fatalf("first move %+v", res.Outcomes)
		}
		if round == 1 && site.Action != "reused" {
			t.Fatalf("second move %+v", res.Outcomes)
		}
		var sp sites.Spec
		if err := json.Unmarshal(r.sites.imported[0].Spec, &sp); err != nil || sp.TLS == nil || sp.TLS.Certificate != in.ID {
			t.Fatalf("round %d: site spec %s %v", round, r.sites.imported[0].Spec, err)
		}
	}
}
