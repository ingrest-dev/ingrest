package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/compose-spec/compose-go/v2/dotenv"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/stacks"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeStacks struct {
	root      string
	bundles   map[string]stacks.StackBundle
	onSave    func(id string)
	applyErr  error
	revertErr error
	onApply   func(stacks.Files)
	deleted   []string
	execs     []string
	held      map[string]bool
	unheld    []string
	deleteErr error
	deletes   []stacks.JobParams
	applies   []stacks.JobParams
}

func (f *fakeStacks) Hold(_ context.Context, id string) (func(), error) {
	if f.held == nil {
		f.held = map[string]bool{}
	}
	f.held[id] = true
	return func() { delete(f.held, id) }, nil
}

func (f *fakeStacks) files(id string) stacks.Files { return f.bundles[id].Simple() }

func (f *fakeStacks) Create(_ context.Context, in stacks.StackCreate, _ string) (*stacks.StackDetail, string, error) {
	id := "stack-" + in.Name
	f.bundles[id] = stacks.Simple(in.Files)
	return &stacks.StackDetail{StackSummary: stacks.StackSummary{ID: id, Name: in.Name}}, "v1", nil
}

func (f *fakeStacks) Save(_ context.Context, id string, in stacks.StackApply, _ string) (string, string, error) {
	if !f.held[id] {
		f.unheld = append(f.unheld, "save "+id)
	}
	if in.Note == "library revert" && f.revertErr != nil {
		return "", "", f.revertErr
	}
	cur, ok := f.bundles[id]
	if !ok {
		return "", "", stacks.ErrNotFound
	}
	if in.Base != "" && in.Base != cur.Hash() {
		return "", "", stacks.ErrConflict
	}
	if cur.Hash() == in.Hash() {
		return id, "", nil
	}
	f.bundles[id] = stacks.StackBundle{Files: slices.Clone(in.Files)}
	if f.onSave != nil {
		f.onSave(id)
	}
	return id, "v2", nil
}

func (f *fakeStacks) Files(_ context.Context, id string) (*stacks.StackFiles, error) {
	b, ok := f.bundles[id]
	if !ok {
		return nil, stacks.ErrNotFound
	}
	return &stacks.StackFiles{StackBundle: b, Hash: b.Hash()}, nil
}

func (f *fakeStacks) Plan(_ context.Context, id string, next stacks.StackBundle) (*stacks.StackPlan, error) {
	changes := 0
	if f.bundles[id].Hash() != next.Hash() {
		changes = 1
	}
	return &stacks.StackPlan{Valid: true, Changes: changes}, nil
}

func (f *fakeStacks) RunApply(_ context.Context, _ io.Writer, p stacks.JobParams) error {
	if !f.held[p.StackID] {
		f.unheld = append(f.unheld, "apply "+p.StackID)
	}
	f.applies = append(f.applies, p)
	if f.onApply != nil {
		f.onApply(f.files(p.StackID))
	}
	return f.applyErr
}

func (f *fakeStacks) RunDelete(_ context.Context, _ io.Writer, p stacks.JobParams) error {
	if !f.held[p.StackID] {
		f.unheld = append(f.unheld, "delete "+p.StackID)
	}
	f.deletes = append(f.deletes, p)
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if _, ok := f.bundles[p.StackID]; !ok {
		return stacks.ErrNotFound
	}
	f.deleted = append(f.deleted, p.StackID)
	delete(f.bundles, p.StackID)
	return nil
}

func (f *fakeStacks) Exec(_ context.Context, _ io.Writer, id, service, command string) error {
	if !f.held[id] {
		f.unheld = append(f.unheld, "exec "+id)
	}
	f.execs = append(f.execs, service+": "+command)
	return nil
}

func (f *fakeStacks) Root() string { return f.root }

type fakePG struct {
	dropped  []string
	pooler   bool
	dbs      map[string]bool
	roles    map[string]bool
	dropErr  error
	roleErr  error
	onCreate func(name string)
}

func (f *fakePG) PoolerReady(context.Context, string) error {
	if !f.pooler {
		return errors.New("the pooler of instance main is off")
	}
	return nil
}

func (f *fakePG) Get(_ context.Context, id string) (*postgres.PgInstance, error) {
	if id != "pg1" {
		return nil, postgres.ErrNotFound
	}
	return &postgres.PgInstance{ID: "pg1", Name: "main", Kind: postgres.KindManaged, Runtime: "docker", Container: "ingrest-pg-main", Network: "ingrest-pg-main", State: "running"}, nil
}

func (f *fakePG) CreateDatabase(_ context.Context, _ string, in postgres.PgDatabaseInput) (*postgres.PgCredentials, error) {
	if f.dbs == nil {
		f.dbs, f.roles = map[string]bool{}, map[string]bool{}
	}
	f.dbs[in.Name], f.roles[in.Name] = true, true
	if f.onCreate != nil {
		f.onCreate(in.Name)
	}
	return &postgres.PgCredentials{Database: in.Name, Role: in.Name, Password: "pgsecret"}, nil
}

func (f *fakePG) PrepareDrop(_ context.Context, id, database string, _ bool, _ string) (*postgres.DropParams, error) {
	if !f.dbs[database] {
		return nil, missingDatabase(database)
	}
	return &postgres.DropParams{Instance: id, Database: database}, nil
}

func (f *fakePG) RunDrop(_ context.Context, _ postgres.Logger, p postgres.DropParams) error {
	if f.dropErr != nil {
		return f.dropErr
	}
	f.dropped = append(f.dropped, p.Database)
	delete(f.dbs, p.Database)
	return nil
}

func (f *fakePG) DropRole(_ context.Context, _, role string) error {
	if f.roleErr != nil {
		return f.roleErr
	}
	if !f.roles[role] {
		return missingRole(role)
	}
	delete(f.roles, role)
	return nil
}

type fakeBackups struct {
	sets      []backups.BackupSetInput
	deleted   []string
	onRun     func()
	live      map[string]bool
	deleteErr error
	createErr error
}

func (f *fakeBackups) Storages(context.Context) ([]backups.BackupStorage, error) {
	return []backups.BackupStorage{{ID: "st1", Name: "local"}}, nil
}

func (f *fakeBackups) CreateSet(_ context.Context, in backups.BackupSetInput) (*backups.BackupSet, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.sets = append(f.sets, in)
	id := "set" + strconv.Itoa(len(f.sets))
	if f.live == nil {
		f.live = map[string]bool{}
	}
	f.live[id] = true
	return &backups.BackupSet{ID: id, Name: in.Name}, nil
}

func (f *fakeBackups) DeleteSet(_ context.Context, id string) (string, error) {
	if f.deleteErr != nil {
		return "", f.deleteErr
	}
	if !f.live[id] {
		return "", backups.ErrNotFound
	}
	delete(f.live, id)
	f.deleted = append(f.deleted, id)
	return id, nil
}

func (f *fakeBackups) RunAndWait(context.Context, string, string, io.Writer) error {
	if f.onRun != nil {
		f.onRun()
	}
	return nil
}

type testLog struct{ lines []string }

func (l *testLog) Logf(format string, args ...any) { l.lines = append(l.lines, format) }
func (l *testLog) Write(p []byte) (int, error)     { return len(p), nil }

type env struct {
	svc    *Service
	st     *fakeStacks
	pg     *fakePG
	bk     *fakeBackups
	sites  map[string]SiteRef
	shield []string

	deleteSiteErr error
	shieldErr     error
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: &fakeStacks{root: t.TempDir(), bundles: map[string]stacks.StackBundle{}}, pg: &fakePG{}, bk: &fakeBackups{}, sites: map[string]SiteRef{}}
	e.svc, err = NewService(Deps{
		Store: st, Box: box, Stacks: e.st, PG: e.pg, Backups: e.bk, Data: t.TempDir(),
		Runtimes: func(context.Context) []string { return []string{"docker"} },
		EnsureSite: func(_ context.Context, ref SiteRef) (string, error) {
			id := ref.SiteID
			if id == "" {
				id = "site-" + ref.Name
			}
			e.sites[id] = ref
			return id, nil
		},
		SiteFree: func(_ context.Context, name string) error {
			for _, ref := range e.sites {
				if ref.Name == name {
					return ErrSiteTaken
				}
			}
			return nil
		},
		DeleteSite: func(_ context.Context, id, _ string) error {
			if e.deleteSiteErr != nil {
				return e.deleteSiteErr
			}
			delete(e.sites, id)
			return nil
		},
		SiteShield: func(_ context.Context, id string, on bool) error {
			if e.shieldErr != nil {
				return e.shieldErr
			}
			e.shield = append(e.shield, id)
			return nil
		},
		PortFree: func(p int) bool { return p != portFirst },
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestBuiltinManifests(t *testing.T) {
	b, err := loadBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 20 {
		t.Fatalf("builtin apps: %d", len(b))
	}
	for slug, m := range b {
		if err := m.Validate(t.Context(), true); err != nil {
			t.Errorf("%s: %v", slug, err)
		}
		if _, err := m.ResolveParams(nil, nil); err != nil {
			t.Errorf("%s params: %v", slug, err)
		}
	}
}

func TestValidateRejects(t *testing.T) {
	base := `slug: x
name: X
version: "1"
category: other
description: d
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
`
	cases := map[string]string{
		"privileged":                          strings.Replace(base, "      image:", "      privileged: true\n      image:", 1),
		"host bind":                           strings.Replace(base, "      image:", "      volumes: [\"/etc:/etc\"]\n      image:", 1),
		"no digest":                           strings.Replace(base, "@sha256:"+strings.Repeat("a", 64), "", 1),
		"build":                               strings.Replace(base, "      image:", "      build: .\n      image:", 1),
		"web port":                            base + "web: {service: a, port: 80}\n",
		"bad param":                           base + "params: {type: object, properties: {INGREST_X: {type: string}}}\n",
		"cap_add":                             strings.Replace(base, "      image:", "      cap_add: [SYS_ADMIN]\n      image:", 1),
		"ipc host":                            strings.Replace(base, "      image:", "      ipc: host\n      image:", 1),
		"config file":                         strings.Replace(base, "  services:", "  configs:\n    c:\n      file: /etc/shadow\n  services:", 1),
		"logs rw":                             "web_logs: true\n" + strings.Replace(base, "      image:", "      volumes: [\"${INGREST_WEB_LOGS}:/logs\"]\n      image:", 1),
		"logs undeclared":                     strings.Replace(base, "      image:", "      volumes: [\"${INGREST_WEB_LOGS}:/logs:ro\"]\n      image:", 1),
		"bad charset":                         base + "params: {type: object, properties: {K: {type: string, x-generate: 8, x-generate-charset: b64}}}\n",
		"include":                             strings.Replace(base, "  services:", "  include: [/srv/other/compose.yaml]\n  services:", 1),
		"extends file":                        strings.Replace(base, "      image:", "      extends: {file: /srv/other/compose.yaml, service: b}\n      image:", 1),
		"env_file":                            strings.Replace(base, "      image:", "      env_file: [/etc/hostname]\n      image:", 1),
		"container net":                       strings.Replace(base, "      image:", "      network_mode: \"container:ingrest-edge\"\n      image:", 1),
		"device rules":                        strings.Replace(base, "      image:", "      device_cgroup_rules: [\"b *:* rwm\"]\n      image:", 1),
		"ingrest label":                       strings.Replace(base, "      image:", "      labels: {ingrest.http.upstreams.web_app.port: \"80\"}\n      image:", 1),
		"public port":                         strings.Replace(base, "      image:", "      ports: [\"8080:80\"]\n      image:", 1),
		"bind volume":                         base + "  volumes:\n    d:\n      driver_opts: {type: none, o: bind, device: /}\n",
		"foreign volume":                      base + "  volumes:\n    d:\n      name: other_data\n",
		"external volume":                     base + "  volumes:\n    d:\n      external: true\n",
		"external net":                        base + "  networks:\n    n:\n      external: true\n      name: ingrest-pg-main\n",
		"pooler no pg":                        "pooler: transaction\n" + base,
		"api socket":                          strings.Replace(base, "      image:", "      use_api_socket: true\n      image:", 1),
		"annotations":                         strings.Replace(base, "      image:", "      annotations: {com.example.team: shop}\n      image:", 1),
		"discovery label":                     strings.Replace(base, "      image:", "      labels:\n        ingrest.http.upstreams.shop_app.port: \"80\"\n      image:", 1),
		"pre_start":                           strings.Replace(base, "      image:", "      pre_start: [{privileged: true, command: id}]\n      image:", 1),
		"privileged hook":                     strings.Replace(base, "      image:", "      post_start: [{privileged: true, command: id}]\n      image:", 1),
		"label_file":                          strings.Replace(base, "      image:", "      label_file: [/etc/hostname]\n      image:", 1),
		"stack dir bind":                      strings.Replace(base, "      image:", "      volumes: [\".:/stack\"]\n      image:", 1),
		"privileged service behind a profile": base + "    b:\n      image: nginx:1@sha256:" + strings.Repeat("a", 64) + "\n      profiles: [extra]\n      privileged: true\n",
		"host bind behind a profile":          base + "    b:\n      image: nginx:1@sha256:" + strings.Repeat("a", 64) + "\n      profiles: [extra]\n      volumes: [\"/:/host\"]\n",
		"second yaml document with include":   base + "  ---\n  include: [/srv/other/compose.yaml]\n",
		"second yaml document":                base + "  ---\n  services: {b: {image: nginx, privileged: true}}\n",
		"COMPOSE_PROFILES param":              "params: {type: object, properties: {COMPOSE_PROFILES: {type: string}}}\n" + base,
		"DOCKER_HOST param":                   "params: {type: object, properties: {DOCKER_HOST: {type: string}}}\n" + base,
	}
	for name, raw := range cases {
		m, err := ParseManifest([]byte(raw))
		if err == nil {
			err = m.Validate(t.Context(), true)
		}
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	m, err := ParseManifest([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest([]byte(base + "unknown: 1\n")); err == nil {
		t.Fatal("unknown field accepted")
	}
	stored := strings.Replace(base, "compose: |", "web: {service: a, port: 80, shield: generic}\ncompose: |", 1)
	stored = strings.Replace(stored, "      image:", "      ports: [\"127.0.0.1:${INGREST_PORT}:80\"]\n      image:", 1)
	if m, err = ParseManifest([]byte(stored)); err != nil || m.Web == nil || m.Web.Port != 80 {
		t.Fatalf("stored manifest with web.shield: %v", err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatalf("stored manifest with web.shield: %v", err)
	}
	own := base + "  volumes:\n    d:\n      name: ${INGREST_APP}_data\n"
	if m, err = ParseManifest([]byte(own)); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	logs := "web_logs: true\n" + strings.Replace(base, "      image:", "      volumes: [\"${INGREST_WEB_LOGS}:/logs:ro\"]\n      image:", 1)
	if m, err = ParseManifest([]byte(logs)); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if env := renderFiles(m, renderInput{name: "x", port: 30000, logs: "/opt/ingrest/edge/logs"}).Env; !strings.Contains(env, "INGREST_WEB_LOGS='/opt/ingrest/edge/logs'") {
		t.Fatalf("env %s", env)
	}
}

func TestGeneratedCharset(t *testing.T) {
	v := generated(LibraryParam{Generate: 24, Charset: "hex", Prefix: "GK"})
	if len(v) != 26 || !strings.HasPrefix(v, "GK") || strings.Trim(v[2:], "0123456789abcdef") != "" {
		t.Fatalf("got %q", v)
	}
}

func TestResolveParams(t *testing.T) {
	m := &LibraryManifest{Params: map[string]any{
		"type": "object", "required": []any{"PASS"},
		"properties": map[string]any{
			"PASS":  map[string]any{"type": "string", "x-generate": float64(10)},
			"PORT":  map[string]any{"type": "integer", "default": float64(80), "maximum": float64(1000)},
			"MODE":  map[string]any{"type": "string", "enum": []any{"a", "b"}, "default": "a"},
			"DEBUG": map[string]any{"type": "boolean"},
		},
	}}
	v, err := m.ResolveParams(nil, nil)
	if err != nil || len(v["PASS"]) != 10 || v["PORT"] != "80" || v["MODE"] != "a" {
		t.Fatalf("%v %v", v, err)
	}
	if _, ok := v["DEBUG"]; ok {
		t.Fatal("unset boolean rendered")
	}
	kept, err := m.ResolveParams(map[string]any{"PASS": "", "PORT": "90"}, v)
	if err != nil || kept["PASS"] != v["PASS"] || kept["PORT"] != "90" {
		t.Fatalf("kept %v %v", kept, err)
	}
	var fe *fielderr.Error
	for in, field := range map[string]string{"PORT=abc": "params.PORT", "PORT=5000": "params.PORT", "MODE=c": "params.MODE", "NOPE=1": "params.NOPE"} {
		k, val, _ := strings.Cut(in, "=")
		if _, err := m.ResolveParams(map[string]any{k: val}, nil); !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s: %v", in, err)
		}
	}
	if got := quoteEnv("it's\n$x"); got != `"it's\n\$x"` {
		t.Fatalf("quote %s", got)
	}
	if got := quoteEnv("a b"); got != "'a b'" {
		t.Fatalf("quote %s", got)
	}
}

func TestCatalogDir(t *testing.T) {
	dir := t.TempDir()
	raw, err := builtinFS.ReadFile("builtin/it-tools/app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "apps", "it-tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apps", "it-tools", "app.yaml"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := BuildIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	pk, sk, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, IndexFile), idx, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SignatureFile), []byte(sk.Sign(idx, "timestamp:1")), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	_, apps, err := e.svc.readCatalogDir(t.Context(), dir, pk, "abc")
	if err != nil || len(apps) != 1 || apps[0].m.Slug != "it-tools" {
		t.Fatalf("%v %v", apps, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apps", "it-tools", "app.yaml"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.readCatalogDir(t.Context(), dir, pk, "abc"); err == nil || !strings.Contains(err.Error(), "signed index") {
		t.Fatalf("tampered app accepted: %v", err)
	}
	other, _, _ := minisign.GenerateKey()
	pk2 := &minisign.PublicKey{ID: pk.ID, Key: other.Key}
	if _, _, err := e.svc.readCatalogDir(t.Context(), dir, pk2, "abc"); err == nil {
		t.Fatal("foreign key accepted")
	}
}

const localApp = `slug: notes
name: Notes
version: "%s"
category: productivity
description: test
needs: [postgres]
params:
  type: object
  properties:
    SECRET: {type: string, x-generate: 16}
    TITLE: {type: string, default: Notes}
web: {service: web, port: 80}
backup: {volumes: [data]}
hooks:
  post_install: {service: web, command: init}
compose: |
  services:
    web:
      image: nginx:%s
      ports: ["127.0.0.1:${INGREST_PORT}:80"]
      environment:
        DB: ${DATABASE_URL}
        TITLE: ${TITLE}
      volumes: [data:/data]
      networks: [default, pg]
  volumes:
    data:
  networks:
    pg:
      external: true
      name: ${INGREST_PG_NETWORK}
`

func TestInstallLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	v1 := strings.ReplaceAll(strings.Replace(localApp, "%s", "1.0", 1), "%s", "1.0")
	if _, err := e.svc.SaveLocalApp(ctx, v1, false); err != nil {
		t.Fatal(err)
	}
	in := LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Domain: "Notes.Example.com", TLS: true, Shield: true, Storage: "st1"}
	if _, err := e.svc.Plan(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes"}); err == nil {
		t.Fatal("missing postgres accepted")
	}
	in.Postgres = "pg1"
	plan, err := e.svc.Plan(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Port != portFirst+1 || plan.URL != "https://notes.example.com" || len(plan.Steps) != 8 || strings.Contains(plan.Env, "pgsecret") || !strings.Contains(plan.Env, "SECRET='"+masked+"'") {
		t.Fatalf("plan %+v", plan)
	}
	name, jp, err := e.svc.Install(ctx, in)
	if err != nil || name != "my-notes" {
		t.Fatal(err)
	}
	if _, _, err := e.svc.Install(ctx, in); err == nil {
		t.Fatal("duplicate name accepted")
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	f := e.st.files("stack-my-notes")
	for _, want := range []string{"DB_PASSWORD='pgsecret'", "INGREST_PORT='30001'", "INGREST_PG_NETWORK='ingrest-pg-main'", "DB_HOST='ingrest-pg-main'", "TITLE='Notes'", "INGREST_URL='https://notes.example.com'"} {
		if !strings.Contains(f.Env, want) {
			t.Errorf("env lacks %s:\n%s", want, f.Env)
		}
	}
	if ref := e.sites["site-my-notes"]; ref.Address != "127.0.0.1:30001" || !ref.TLS || ref.Domain != "notes.example.com" {
		t.Fatalf("site %+v", ref)
	}
	if len(e.shield) != 1 || len(e.st.execs) != 1 || len(e.bk.sets) != 1 || len(e.bk.sets[0].Spec.Sources) != 2 || e.bk.sets[0].Spec.Sources[0].Volume != "my-notes_data" {
		t.Fatalf("shield %v execs %v sets %+v", e.shield, e.st.execs, e.bk.sets)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	got := list[0]
	if got.Status != StatusInstalled || got.PgDatabase != "my_notes" || got.Params["TITLE"] != "Notes" || got.Params["SECRET"] != "" || len(got.Secrets) != 1 || got.Latest != "" || got.URL != "https://notes.example.com" {
		t.Fatalf("view %+v", got)
	}

	v2 := strings.ReplaceAll(localApp, "%s", "1.1")
	if _, err := e.svc.SaveLocalApp(ctx, v2, false); err == nil {
		t.Fatal("replace without flag accepted")
	}
	if _, err := e.svc.SaveLocalApp(ctx, v2, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.Installed(ctx, got.ID); got.Latest != "1.1" {
		t.Fatalf("latest %q", got.Latest)
	}
	if updates, err := e.svc.Updates(ctx); err != nil || len(updates) != 1 || updates[0].Version != "1.0" || updates[0].Latest != "1.1" {
		t.Fatalf("updates %+v %v", updates, err)
	}
	ch, err := e.svc.Change(ctx, got.ID, "upgrade", nil)
	if err != nil || ch.From != "1.0" || ch.To != "1.1" || ch.Changes != 1 || !ch.Backup {
		t.Fatalf("change %+v %v", ch, err)
	}
	_, jp, err = e.svc.PrepareChange(ctx, got.ID, "upgrade", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.PrepareChange(ctx, got.ID, "upgrade", nil, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent change: %v", err)
	}
	if err := e.svc.RunChange(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	if updates, err := e.svc.Updates(ctx); err != nil || len(updates) != 0 {
		t.Fatalf("updates after the upgrade %+v %v", updates, err)
	}
	if !strings.Contains(e.st.files("stack-my-notes").Compose, "nginx:1.1") || !strings.Contains(e.st.files("stack-my-notes").Env, "DB_PASSWORD='pgsecret'") {
		t.Fatalf("upgraded files %+v", e.st.files("stack-my-notes"))
	}
	cur, _ := e.svc.Installed(ctx, got.ID)
	if cur.Version != "1.1" || cur.Previous != "1.0" || cur.Status != StatusInstalled {
		t.Fatalf("after upgrade %+v", cur)
	}
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Change(ctx, got.ID, "upgrade", nil); err == nil || !strings.Contains(err.Error(), "the catalog offers 1.0") {
		t.Fatalf("upgrade to an older catalog version: %v", err)
	}
	if _, err := e.svc.SaveLocalApp(ctx, v2, true); err != nil {
		t.Fatal(err)
	}

	e.st.applyErr = errors.New("boom")
	_, jp, err = e.svc.PrepareChange(ctx, got.ID, "rollback", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunChange(ctx, log, "admin", jp); err == nil {
		t.Fatal("failed apply reported success")
	}
	cur, _ = e.svc.Installed(ctx, got.ID)
	if cur.Version != "1.1" || cur.Status != StatusInstalled || cur.Error == "" || !strings.Contains(e.st.files("stack-my-notes").Compose, "nginx:1.1") {
		t.Fatalf("after failed rollback %+v", cur)
	}
	e.st.applyErr = nil

	title := "Wiki"
	domain := "wiki.example.com"
	_, jp, err = e.svc.PrepareChange(ctx, got.ID, "configure", &LibraryConfigure{Domain: &domain, Params: map[string]any{"TITLE": title, "SECRET": ""}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunChange(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	cur, _ = e.svc.Installed(ctx, got.ID)
	if cur.Params["TITLE"] != "Wiki" || cur.Domain != domain || e.sites["site-my-notes"].Domain != domain || !strings.Contains(e.st.files("stack-my-notes").Env, "INGREST_URL='https://wiki.example.com'") {
		t.Fatalf("configure %+v %+v", cur, e.sites)
	}
	odd := `C:\notes\ "x" $HOME\`
	_, jp, err = e.svc.PrepareChange(ctx, got.ID, "configure", &LibraryConfigure{Params: map[string]any{"TITLE": odd, "SECRET": ""}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunChange(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	env, err := dotenv.UnmarshalBytesWithLookup([]byte(e.st.files("stack-my-notes").Env), func(string) (string, bool) { return "", false })
	if err != nil || env["TITLE"] != odd || env["INGREST_URL"] != "https://wiki.example.com" || env["DB_PASSWORD"] != "pgsecret" {
		t.Fatalf("compose reads %q %v from\n%s", env, err, e.st.files("stack-my-notes").Env)
	}
	err = e.svc.DeleteLocalApp(ctx, "notes")
	if ae, ok := errors.AsType[*api.Error](apiErr(err)); !ok || ae.Status != http.StatusConflict {
		t.Fatalf("installed local app deleted: %v", err)
	}

	_, jp, err = e.svc.PrepareUninstall(ctx, got.ID, LibraryUninstall{Volumes: true, Database: true, Backups: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunUninstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	if len(e.sites) != 0 || len(e.st.deleted) != 1 || len(e.pg.dropped) != 1 || len(e.bk.deleted) != 1 {
		t.Fatalf("uninstall sites %v stacks %v db %v sets %v", e.sites, e.st.deleted, e.pg.dropped, e.bk.deleted)
	}
	if list, _ := e.svc.Installs(ctx); len(list) != 0 {
		t.Fatalf("installs left %v", list)
	}
	if len(e.st.unheld) != 0 || len(e.st.held) != 0 {
		t.Fatalf("stack changed without its lock %v, held after the job %v", e.st.unheld, e.st.held)
	}
}

func TestInstallFailureCleansUp(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	e.st.applyErr = errors.New("pull failed")
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "notes", Postgres: "pg1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunInstall(ctx, &testLog{}, "admin", jp); err == nil {
		t.Fatal("failure not reported")
	}
	if len(e.st.deleted) != 1 || len(e.pg.dropped) != 1 {
		t.Fatalf("cleanup stacks %v db %v", e.st.deleted, e.pg.dropped)
	}
	list, _ := e.svc.Installs(ctx)
	if len(list) != 1 || list[0].Status != StatusFailed || list[0].StackID != "" || !strings.Contains(list[0].Error, "pull failed") {
		t.Fatalf("failed install %+v", list)
	}
	_, jp, err = e.svc.PrepareUninstall(ctx, list[0].ID, LibraryUninstall{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunUninstall(ctx, &testLog{}, "admin", jp); err != nil {
		t.Fatal(err)
	}
	if len(e.st.deleted) != 1 {
		t.Fatal("removed stack deleted twice")
	}
}

func TestImport(t *testing.T) {
	e := newEnv(t)
	compose := `services:
  app:
    image: ghost:5
    container_name: ghost
    ports: ["8080:2368"]
    environment:
      url: ${APP_URL}
      SECRET: ${SESSION_SECRET}
      MODE: ${MODE:-production}
      MAIL_KEY: ${MAIL_API_KEY:-changeme}
      TOKEN: ${API_TOKEN:-}
    volumes:
      - /var/lib/ghost:/var/lib/ghost/content
  db:
    image: mysql:8
    ports: ["3306:3306"]
    volumes: [db:/var/lib/mysql]
volumes:
  db:
`
	res, err := e.svc.Import(t.Context(), LibraryImportInput{Kind: "compose", Slug: "ghost", Name: "Ghost", Compose: compose})
	if err != nil {
		t.Fatal(err)
	}
	if res.Error != "" {
		t.Fatalf("%s\n%s", res.Error, res.Manifest)
	}
	m, err := ParseManifest([]byte(res.Manifest))
	if err != nil {
		t.Fatal(err)
	}
	if m.Web == nil || m.Web.Service != "app" || m.Web.Port != 2368 || !strings.Contains(m.Compose, "127.0.0.1:${INGREST_PORT}:2368") || strings.Contains(m.Compose, "3306:3306") || strings.Contains(m.Compose, "container_name") {
		t.Fatalf("manifest:\n%s", res.Manifest)
	}
	ps := map[string]LibraryParam{}
	for _, p := range m.ParamList() {
		ps[p.Name] = p
	}
	if ps["SESSION_SECRET"].Generate != 32 || ps["MODE"].Default != "production" || ps["MODE"].Secret || !ps["MAIL_API_KEY"].Secret || ps["MAIL_API_KEY"].Default != "changeme" || ps["API_TOKEN"].Generate != 32 || ps["API_TOKEN"].Default != nil || len(m.Backup.Volumes) != 2 || len(res.Warnings) < 2 {
		t.Fatalf("params %+v backup %v warnings %v", ps, m.Backup, res.Warnings)
	}
	tpl := `[variables]
main_domain = "${domain}"
secret = "${password:24}"

[config]
[[config.domains]]
serviceName = "web"
port = 3000
host = "${main_domain}"

[config.env]
BASE_URL = "https://${main_domain}"
AUTH_SECRET = "${secret}"
LOG_LEVEL = "info"
`
	dc := `services:
  web:
    image: app:1
    environment:
      - BASE_URL=${BASE_URL}
      - AUTH_SECRET=${AUTH_SECRET}
      - LOG_LEVEL=${LOG_LEVEL}
`
	res, err = e.svc.Import(t.Context(), LibraryImportInput{Kind: "dokploy", Slug: "app", Name: "App", Compose: dc, Template: tpl})
	if err != nil || res.Error != "" {
		t.Fatalf("%v %s\n%s", err, res.Error, res.Manifest)
	}
	m, _ = ParseManifest([]byte(res.Manifest))
	ps = map[string]LibraryParam{}
	for _, p := range m.ParamList() {
		ps[p.Name] = p
	}
	if !strings.Contains(m.Compose, "BASE_URL=https://${INGREST_DOMAIN}") || ps["AUTH_SECRET"].Generate != 24 || ps["LOG_LEVEL"].Default != "info" || m.Web.Port != 3000 {
		t.Fatalf("dokploy:\n%s", res.Manifest)
	}
}

func TestResourceEnv(t *testing.T) {
	m := &LibraryManifest{Requirements: LibraryRequirements{Memory: 512}}
	small := resourceEnv(m, hostres.Memory{Total: 2 << 30}, 1)
	if small["INGREST_CPUS"] != "0.5" || small["INGREST_MEMORY"] != "512m" {
		t.Fatalf("small %v", small)
	}
	big := resourceEnv(m, hostres.Memory{Total: 64 << 30}, 16)
	if big["INGREST_CPUS"] != "8" || big["INGREST_MEMORY"] != "4096m" {
		t.Fatalf("big %v", big)
	}
}

func TestSyncCatalogsReportsFailure(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if err := e.svc.deps.Store.Q.InsertLibraryCatalog(ctx, db.InsertLibraryCatalogParams{ID: "c1", NodeID: store.LocalNode, Name: "broken", Url: filepath.Join(t.TempDir(), "missing"), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	err := e.svc.SyncCatalogs(ctx)
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("a failed sync must fail the task: %v", err)
	}
	row, err := e.svc.deps.Store.Q.GetLibraryCatalog(ctx, "c1")
	if err != nil || row.Error == "" {
		t.Fatalf("%+v %v", row, err)
	}
}

func TestBuildIndexInTheWorkingDir(t *testing.T) {
	raw, err := builtinFS.ReadFile("builtin/it-tools/app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Join("apps", "it-tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("apps", "it-tools", "app.yaml"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", "."} {
		idx, err := BuildIndex(dir)
		if err != nil || !strings.Contains(string(idx), `"it-tools"`) {
			t.Fatalf("%q: %s %v", dir, idx, err)
		}
	}
}

func TestRenderedValuesMeetThePolicy(t *testing.T) {
	base := `slug: x
name: X
version: "1"
category: other
description: d
params: {type: object, properties: {FAST: {type: boolean}, DATA: {type: string}}}
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
      privileged: ${FAST}
      volumes: ["${DATA:-/}:/host"]
`
	m, err := ParseManifest([]byte(strings.Replace(base, `      volumes: ["${DATA:-/}:/host"]`+"\n", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatalf("sample values pass: %v", err)
	}
	dir := "/srv/stacks/x1"
	render := func(params map[string]string) stacks.Files {
		return renderFiles(m, renderInput{name: "x1", port: 30000, params: params})
	}
	if err := m.CheckRendered(t.Context(), "x1", dir, "", render(map[string]string{"FAST": "false"}), nil); err != nil {
		t.Fatalf("install with the safe value: %v", err)
	}
	if err := m.CheckRendered(t.Context(), "x1", dir, "", render(map[string]string{"FAST": "true"}), nil); err == nil {
		t.Fatal("a boolean param turned on privileged mode at install")
	}
	m, err = ParseManifest([]byte(strings.Replace(base, "      privileged: ${FAST}\n", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatalf("sample DATA=x passes: %v", err)
	}
	if err := m.CheckRendered(t.Context(), "x1", dir, "", render(map[string]string{"DATA": "./data"}), nil); err != nil {
		t.Fatalf("a path inside the stack: %v", err)
	}
	if err := m.CheckRendered(t.Context(), "x1", dir, "", render(map[string]string{}), nil); err == nil {
		t.Fatal("an empty param mounted the host root at install")
	}
	for _, c := range []struct {
		env string
		ok  bool
	}{
		{"COMPOSE_PROFILES=extra", false},
		{"DOCKER_HOST=tcp://192.0.2.1:2375", false},
		{"DOCKER_CONTEXT=other", false},
		{"DOCKER_INFLUXDB_INIT_USERNAME=admin", true},
		{"DOCKER_REGISTRY_MIRROR_URL=https://mirror.example", true},
	} {
		files := render(map[string]string{"DATA": "./data"})
		files.Env += c.env + "\n"
		if err := m.CheckRendered(t.Context(), "x1", dir, "", files, nil); (err == nil) != c.ok {
			t.Fatalf("rendered env %s: %v, want accepted %v", c.env, err, c.ok)
		}
	}
	influx, err := ParseManifest([]byte(strings.Replace(strings.Replace(base, "      privileged: ${FAST}\n", "", 1), "DATA: {type: string}", "DATA: {type: string}, DOCKER_INFLUXDB_INIT_USERNAME: {type: string, default: admin}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := influx.Validate(t.Context(), true); err != nil {
		t.Fatalf("an image variable that starts with DOCKER_: %v", err)
	}
}

func TestRenderedObjectsMeetThePolicy(t *testing.T) {
	raw := `slug: x
name: X
version: "1"
category: other
description: d
params: {type: object, properties: {VOL: {type: string, default: x-data}}}
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
      volumes: ["d:/d"]
  volumes:
    d:
      name: ${VOL}
`
	m, err := ParseManifest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatalf("sample values pass: %v", err)
	}
	render := func(name string, params map[string]string) stacks.Files {
		return renderFiles(m, renderInput{name: name, port: 30000, params: params})
	}
	for name, vol := range map[string]string{"x": "x-data", "x2": "x2-data"} {
		if err := m.CheckRendered(t.Context(), name, "/srv/stacks/"+name, "", render(name, map[string]string{"VOL": vol}), nil); err != nil {
			t.Fatalf("%s with %s: %v", name, vol, err)
		}
	}
	for _, vol := range []string{"ingrest-buildkit", "x_d", "x-data"} {
		if err := m.CheckRendered(t.Context(), "x2", "/srv/stacks/x2", "", render("x2", map[string]string{"VOL": vol}), nil); err == nil {
			t.Fatalf("a param named the foreign volume %s at install", vol)
		}
	}
}

func TestNestedBindUnderWritableBind(t *testing.T) {
	base := `slug: x
name: X
version: "1"
category: other
description: d
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
`
	for name, c := range map[string]string{
		"nested":     "      volumes: [\"./data:/data\", \"./data/sub:/sub:ro\"]\n",
		"gpus":       "      gpus: all\n",
		"env":        "      volumes: [\"./data:/data\"]\n      env_file: data/app.env\n",
		"compose rw": "      volumes: [\"./compose.yml:/c\"]\n",
		"env rw":     "      volumes: [\"./.env:/e\"]\n",
		"runtime":    "      runtime: nvidia\n",
		"seccomp":    "      security_opt: [\"seccomp=/srv/allow.json\"]\n",
		"selinux":    "      security_opt: [\"label:type:spc_t\"]\n",
	} {
		m, err := ParseManifest([]byte(base + c))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(t.Context(), true); err == nil {
			t.Fatalf("%s passed", name)
		}
	}
	m, err := ParseManifest([]byte(base + "      volumes: [\"./data:/data\", \"./conf:/conf:ro\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(t.Context(), true); err != nil {
		t.Fatalf("side by side binds: %v", err)
	}
}

func missingDatabase(name string) error {
	return fielderr.New(postgres.ErrMissing, "database", "database %s does not exist", name)
}

func missingRole(name string) error {
	return &postgres.SQLError{Msg: "role \"" + name + "\" does not exist", Code: "42704"}
}

func TestInstallKeepsAPasswordRotatedMeanwhile(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "notes", Postgres: "pg1"})
	if err != nil {
		t.Fatal(err)
	}
	e.pg.onCreate = func(string) {
		if _, err := e.svc.setPassword(ctx, jp.ID, "rotated"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.RunInstall(ctx, &testLog{}, "admin", jp); err != nil {
		t.Fatal(err)
	}
	if env := e.st.files("stack-notes").Env; !strings.Contains(env, "DB_PASSWORD='rotated'") {
		t.Fatalf("the install wrote back the password it created with:\n%s", env)
	}
	if _, st, err := e.svc.state(ctx, jp.ID); err != nil || st.PGPassword != "rotated" {
		t.Fatalf("stored password %q %v", st.PGPassword, err)
	}
}

func TestInstallRefusesALocalAppDeletedMeanwhile(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	in := LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "notes", Postgres: "pg1"}
	p, err := e.svc.prepare(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteLocalApp(ctx, "notes"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.insert(ctx, p, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("install of a deleted local app: %v", err)
	}
	if list, _ := e.svc.Installs(ctx); len(list) != 0 {
		t.Fatalf("installs %+v", list)
	}
}

func TestLocalAppSavesWithoutReplaceDoNotBothWin(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	for i := range 20 {
		raw := strings.ReplaceAll(strings.Replace(localApp, "slug: notes", "slug: race"+strconv.Itoa(i), 1), "%s", "1.0")
		var wg sync.WaitGroup
		var won atomic.Int32
		for range 2 {
			wg.Go(func() {
				if _, err := e.svc.SaveLocalApp(ctx, raw, false); err == nil {
					won.Add(1)
				}
			})
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Fatalf("round %d: %d saves won", i, won.Load())
		}
	}
}

func TestConfigureAuditNamesChangedParams(t *testing.T) {
	domain := "wiki.example.com"
	ctx := audit.WithCollector(t.Context())
	auditConfigure(ctx, LibraryConfigure{Domain: &domain, Pooled: new(true), Params: map[string]any{"TITLE": "x", "SECRET": "hidden"}})
	got := audit.Collected(ctx).Details
	if got["domain"] != domain || got["pooled"] != true || !slices.Equal(got["params"].([]string), []string{"SECRET", "TITLE"}) {
		t.Fatalf("details %v", got)
	}
}

func TestInstallWarnsOfAPasswordRotatedAfterRender(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "notes", Postgres: "pg1"})
	if err != nil {
		t.Fatal(err)
	}
	e.st.onApply = func(stacks.Files) {
		if _, err := e.svc.setPassword(ctx, jp.ID, "rotated"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.RunInstall(ctx, &testLog{}, "admin", jp); err != nil {
		t.Fatal(err)
	}
	r, err := e.svc.row(ctx, jp.ID)
	if err != nil || r.Status != StatusInstalled || !strings.Contains(r.Error, "run configure") {
		t.Fatalf("status %q error %q %v", r.Status, r.Error, err)
	}
}

func TestDokployVariablesStayBounded(t *testing.T) {
	e := newEnv(t)
	var tpl strings.Builder
	tpl.WriteString("[variables]\nv0 = \"" + strings.Repeat("x", 100) + "\"\n")
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&tpl, "v%d = \"%s\"\n", i, strings.Repeat(fmt.Sprintf("${v%d}", i-1), 40))
	}
	tpl.WriteString("\n[config]\n[config.env]\nBIG = \"${v6}\"\nSMALL = \"${v1}\"\n")
	dc := "services:\n  web:\n    image: app:1\n    environment:\n      - BIG=${BIG}\n      - SMALL=${SMALL}\n"
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	res, err := e.svc.Import(t.Context(), LibraryImportInput{Kind: "dokploy", Slug: "app", Name: "App", Compose: dc, Template: tpl.String()})
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 64<<20 {
		t.Fatalf("the import allocated %d MiB", grew>>20)
	}
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, "BIG grows over") }) {
		t.Fatalf("no warning for the growing variable: %v", res.Warnings)
	}
	if !strings.Contains(res.Manifest, strings.Repeat("x", 4000)) {
		t.Fatalf("the small variable was not filled in:\n%.2000s", res.Manifest)
	}
}

func TestRenderedBindsSkipPlantedLinks(t *testing.T) {
	raw := `slug: x
name: X
version: "1"
category: other
description: d
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
      volumes: ["./data/conf:/conf:ro"]
      env_file: [./env/app.env]
`
	m, err := ParseManifest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "x1")
	render := func() stacks.Files { return renderFiles(m, renderInput{name: "x1", port: 30000}) }
	if err := m.CheckRendered(t.Context(), "x1", dir, "", render(), nil); err != nil {
		t.Fatalf("fresh install: %v", err)
	}
	for _, d := range []string{"data/conf", "env"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "env", "app.env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckRendered(t.Context(), "x1", dir, "", render(), nil); err != nil {
		t.Fatalf("plain folders: %v", err)
	}
	for _, c := range []struct{ link, target string }{
		{"data/conf", "/etc"},
		{"data", "/"},
		{"env/app.env", "/etc/shadow"},
		{"env", "/root"},
	} {
		p := filepath.Join(dir, c.link)
		saved := p + ".saved"
		if err := os.Rename(p, saved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(c.target, p); err != nil {
			t.Fatal(err)
		}
		if err := m.CheckRendered(t.Context(), "x1", dir, "", render(), nil); err == nil {
			t.Fatalf("%s -> %s passed", c.link, c.target)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(saved, p); err != nil {
			t.Fatal(err)
		}
		if err := m.CheckRendered(t.Context(), "x1", dir, "", render(), nil); err != nil {
			t.Fatalf("after %s was put back: %v", c.link, err)
		}
	}
}

func TestBindsInsideWritableBindsAreRefused(t *testing.T) {
	manifest := func(volumes, envFile string) *LibraryManifest {
		env := ""
		if envFile != "" {
			env = "\n      env_file: [" + envFile + "]"
		}
		m, err := ParseManifest([]byte(`slug: x
name: X
version: "1"
category: other
description: d
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
      volumes: ` + volumes + env + `
`))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	render := func(m *LibraryManifest) stacks.Files { return renderFiles(m, renderInput{name: "x1", port: 30000}) }
	for _, c := range []struct {
		name     string
		deployed string
		volumes  string
		envFile  string
		ok       bool
	}{
		{"separate folders", "", `["./data:/data", "./conf:/conf:ro"]`, "", true},
		{"same folder twice", "", `["./data:/data", "./data:/backup"]`, "", true},
		{"inside a read-only bind", "", `["./data:/data:ro", "./data/conf:/conf"]`, "", true},
		{"inside a writable bind", "", `["./data:/data", "./data/conf:/conf:ro"]`, "", false},
		{"deeper inside", "", `["./data:/data", "./data/a/b:/b"]`, "", false},
		{"whole stack folder", "", `["./:/app", "./conf:/conf:ro"]`, "", false},
		{"env file inside", "", `["./data:/data"]`, "./data/app.env", false},
		{"env file beside", "", `["./data:/data"]`, "./env/app.env", true},
		{"prefix is not a parent", "", `["./data:/data", "./data2:/d2"]`, "", true},
		{"running stack writes the parent", `["./data:/data"]`, `["./data/conf:/conf:ro"]`, "", false},
		{"running stack reads the parent", `["./data:/data:ro"]`, `["./data/conf:/conf"]`, "", true},
		{"running stack writes the env file folder", `["./env:/env"]`, `["./data:/data"]`, "./env/app.env", false},
		{"same layout again", `["./data:/data"]`, `["./data:/data"]`, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var deployed *stacks.StackFiles
			if c.deployed != "" {
				deployed = &stacks.StackFiles{StackBundle: stacks.Simple(render(manifest(c.deployed, "")))}
			}
			dir := filepath.Join(t.TempDir(), "x1")
			err := manifest(c.volumes, c.envFile).CheckRendered(t.Context(), "x1", dir, "", render(manifest(c.volumes, c.envFile)), deployed)
			if (err == nil) != c.ok {
				t.Fatalf("ok %v, got %v", c.ok, err)
			}
		})
	}
}

func TestRunningStackBundleCountsForBinds(t *testing.T) {
	m, err := ParseManifest([]byte(`slug: x
name: X
version: "1"
category: other
description: d
compose: |
  services:
    a:
      image: nginx:1@sha256:` + strings.Repeat("a", 64) + `
      env_file: [./conf/app.env]
`))
	if err != nil {
		t.Fatal(err)
	}
	files := renderFiles(m, renderInput{name: "x1", port: 30000})
	dir := filepath.Join(t.TempDir(), "x1")
	override := stacks.StackFile{Path: "override.yml", Kind: "compose", Content: "services:\n  a:\n    volumes: [\"./conf:/conf\"]\n"}
	for _, c := range []struct {
		name  string
		files []stacks.StackFile
		ok    bool
	}{
		{"plain stack", stacks.Simple(files).Files, true},
		{"override writes the env file folder", append(stacks.Simple(files).Files, override), false},
		{"stack that does not load", append(stacks.Simple(files).Files, stacks.StackFile{Path: "broken.yml", Kind: "compose", Content: "services: ["}), false},
	} {
		deployed := &stacks.StackFiles{StackBundle: stacks.StackBundle{Files: c.files}}
		err := m.CheckRendered(t.Context(), "x1", dir, "", files, deployed)
		if (err == nil) != c.ok {
			t.Fatalf("%s: ok %v, got %v", c.name, c.ok, err)
		}
	}
}

func TestChangesNameTheirMounts(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	app := func(version, folder string) string {
		return strings.ReplaceAll(strings.Replace(localApp, "[data:/data]", "[data:/data, ./"+folder+":/files]", 1), "%s", version)
	}
	if _, err := e.svc.SaveLocalApp(ctx, app("1.0", "files/sub"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunInstall(ctx, &testLog{}, "admin", jp); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	if _, err := e.svc.SaveLocalApp(ctx, app("1.1", "files"), true); err != nil {
		t.Fatal(err)
	}
	e.st.applies, e.st.applyErr = nil, errors.New("boom")
	_, jp, err = e.svc.PrepareChange(ctx, list[0].ID, "upgrade", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunChange(ctx, &testLog{}, "admin", jp); err == nil {
		t.Fatal("a failed apply passed")
	}
	dir := filepath.Join(e.st.root, "my-notes")
	if len(e.st.applies) != 2 || !slices.Equal(e.st.applies[0].Mounts, []string{filepath.Join(dir, "files")}) || !slices.Equal(e.st.applies[1].Mounts, []string{filepath.Join(dir, "files", "sub")}) {
		t.Fatalf("applies %+v", e.st.applies)
	}
}

func TestInstalledAppKeepsItsAnnotations(t *testing.T) {
	manifest := func(extra string) *LibraryManifest {
		m, err := ParseManifest([]byte("slug: x\nname: X\nversion: \"1\"\ncategory: other\ndescription: d\ncompose: |\n  services:\n    a:\n      image: nginx:1@sha256:" + strings.Repeat("a", 64) + "\n" + extra))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	const team, other = "      annotations: {com.example.team: shop}\n", "      annotations: {com.example.team: other}\n"
	dir := filepath.Join(t.TempDir(), "x1")
	files := func(m *LibraryManifest) stacks.Files { return renderFiles(m, renderInput{name: "x1", port: 30000}) }
	for name, c := range map[string]struct {
		running, next string
		installed, ok bool
	}{
		"new install":      {next: team},
		"same as running":  {running: team, next: team, installed: true, ok: true},
		"changed value":    {running: team, next: other, installed: true},
		"added to a stack": {next: team, installed: true},
		"taken out":        {running: team, installed: true, ok: true},
		"never had any":    {installed: true, ok: true},
	} {
		var deployed *stacks.StackFiles
		if c.installed {
			deployed = &stacks.StackFiles{StackBundle: stacks.Simple(files(manifest(c.running)))}
		}
		m := manifest(c.next)
		if err := m.CheckRendered(t.Context(), "x1", dir, "", files(m), deployed); (err == nil) != c.ok {
			t.Errorf("%s: ok %v, got %v", name, c.ok, err)
		}
	}
}
