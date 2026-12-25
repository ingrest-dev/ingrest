package migrate

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (r *rig) seal(text, label string) []byte {
	r.t.Helper()
	b, err := r.box.Seal([]byte(text), label)
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func (r *rig) app(name string, sp apps.AppSpec, site, parent string) string {
	r.t.Helper()
	ctx := r.t.Context()
	id := uuid.Must(uuid.NewV7()).String()
	raw, _ := json.Marshal(sp)
	env, err := secrets.SealList(r.box, []apps.EnvVar{{Key: "SECRET", Value: "v-" + name, Scope: "runtime", Secret: true}}, "app-env:"+id)
	if err != nil {
		r.t.Fatal(err)
	}
	now := time.Now().UTC()
	p := db.InsertAppParams{ID: id, NodeID: store.LocalNode, Name: name, Spec: string(raw), Env: env, WebhookSecret: r.seal("whsec-"+name, "app-webhook:"+id), CreatedAt: now, UpdatedAt: now}
	if sp.Source.Auth == "key" {
		kid := uuid.Must(uuid.NewV7()).String()
		if err := r.st.Q.InsertAppKey(ctx, db.InsertAppKeyParams{ID: kid, NodeID: store.LocalNode, PublicKey: "ssh-ed25519 AAAA " + name, PrivateKey: r.seal("key-"+name, "app-key:"+kid), CreatedAt: now}); err != nil {
			r.t.Fatal(err)
		}
		p.KeyID.String, p.KeyID.Valid = kid, true
	}
	if err := r.st.Q.InsertApp(ctx, p); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE apps SET site_id = ?, parent_id = ? WHERE id = ?", site, parent, id); err != nil {
		r.t.Fatal(err)
	}
	r.ids["app:"+name] = id
	return id
}

func appFixture(t *testing.T) *rig {
	r := fixture(t)
	ctx := t.Context()
	cert := r.cert("shop-app", "", true, "shop-app.example.com")
	site := r.site("shop-app", `{"domains":["shop-app.example.com"],"tls":{"certificate":"`+cert+`"}}`)
	key := apps.AppSpec{Source: apps.AppSource{URL: "git@github.com:acme/shop.git", Auth: "key"}, Build: apps.AppBuild{Builder: "railpack"}, Run: apps.AppRun{Port: 3000, Domain: "shop-app.example.com", Volumes: []apps.AppVolume{{Name: "data", Path: "/data"}}}}
	parent := r.app("shop-app", key, site, "")
	r.app("shop-app-pr-1", key, "", parent)
	r.app("stack", apps.AppSpec{Source: apps.AppSource{URL: "git@github.com:acme/stack.git", Auth: "key"}, Build: apps.AppBuild{Builder: "compose"}, Run: apps.AppRun{Service: "web", Port: 80}}, "", "")
	r.app("img", apps.AppSpec{Build: apps.AppBuild{Builder: "image", Image: "ghcr.io/acme/img:1.4"}, Source: apps.AppSource{Trigger: "manual"}, Run: apps.AppRun{Port: 8080}}, "", "")
	r.app("gh", apps.AppSpec{Source: apps.AppSource{URL: "https://github.com/acme/gh.git", Auth: "github_app"}, Build: apps.AppBuild{Builder: "dockerfile"}, Run: apps.AppRun{Port: 80}}, "", "")
	now := time.Now().UTC()
	rid := uuid.Must(uuid.NewV7()).String()
	if err := r.st.Q.CreateRegistry(ctx, db.CreateRegistryParams{ID: rid, NodeID: store.LocalNode, Name: "ghcr", Host: "ghcr.io", Username: "bot", Password: r.seal("reg-pw", "registry:"+rid), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.Q.SetSetting(ctx, db.SetSettingParams{Key: "apps.github_app", Value: base64.StdEncoding.EncodeToString(r.seal(`{"id":7,"pem":"pem"}`, "apps-github-app")), UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	r.data.latest[0].Items = []backups.BackupItem{{Key: "volume:docker/ingrest-app-shop-app-data", Kind: backups.SourceVolume}, {Key: "volume:docker/ingrest-app-stack_db", Kind: backups.SourceVolume}}
	r.data.latest[0].Paths = append(r.data.latest[0].Paths, "/srv/apps")
	r.data.latest[1].Items = []backups.BackupItem{{Key: "volume:docker/ingrest-app-shop-app-data", Kind: backups.SourceVolume}}
	return r
}

func (r *rig) appsOf() map[string]MigrateApp {
	r.t.Helper()
	out := map[string]MigrateApp{}
	for _, a := range r.inventory().Apps {
		out[a.Name] = a
	}
	return out
}

func (r *rig) appChoice(name string, deploy bool, items ...string) MigrateAppChoice {
	c := MigrateAppChoice{ID: r.ids["app:"+name], Deploy: deploy}
	for _, it := range items {
		p := MigratePick{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: it}
		if it == "path:/srv/apps" {
			p.Subpath = name + "/shared"
		}
		c.Data = append(c.Data, p)
	}
	return c
}

func TestMigrateAppsInventory(t *testing.T) {
	r := appFixture(t)
	got := r.appsOf()
	if len(got) != 5 || got["shop-app-pr-1"].ID != "" {
		t.Fatalf("apps %+v", got)
	}
	shop := got["shop-app"]
	if shop.Blocker != "" || shop.Certificate != "shop-app" || !slices.Equal(shop.Items, []string{"volume:docker/ingrest-app-shop-app-data"}) || len(shop.Data) != 2 || shop.Data[0].Source != "s-new" {
		t.Fatalf("shop-app %+v", shop)
	}
	if !strings.Contains(strings.Join(shop.Notes, " "), "made again by the first deploy") {
		t.Fatalf("site note %q", shop.Notes)
	}
	stack := got["stack"]
	if !slices.Equal(stack.Items, []string{"volume:docker/ingrest-app-stack_db", "path:/srv/apps/stack/shared"}) || len(stack.Data) != 2 {
		t.Fatalf("stack %+v", stack)
	}
	if d := stack.Data[1]; d.Item != "path:/srv/apps" || d.Subpath != "stack/shared" {
		t.Fatalf("shared folder data %+v", stack.Data)
	}
	if gh := got["gh"]; !strings.Contains(strings.Join(gh.Notes, " "), "GitHub App") {
		t.Fatalf("gh %+v", gh)
	}

	r.apps.list = []apps.App{{ID: uuid.Must(uuid.NewV7()).String(), Name: "img"}, {ID: r.ids["app:gh"], Name: "gh"}}
	r.vols.list = []containers.VolumeItem{{Name: "ingrest-app-shop-app-data", Runtime: "docker"}}
	r.sites.list = []sites.Site{{ID: uuid.Must(uuid.NewV7()).String(), Name: "news", Spec: sites.Spec{Domains: []string{"x.example.com"}}}, {ID: uuid.Must(uuid.NewV7()).String(), Name: "stack"}}
	got = r.appsOf()
	if !strings.Contains(got["img"].Blocker, "app named img") || !got["gh"].Imported || got["gh"].Blocker != "" {
		t.Fatalf("apps here %+v %+v", got["img"], got["gh"])
	}
	if !strings.Contains(got["shop-app"].Blocker, "volume ingrest-app-shop-app-data exists") {
		t.Fatalf("volume here %+v", got["shop-app"])
	}
	other, _ := json.Marshal(map[string]string{"data:volume:docker/ingrest-app-shop-app-data": uuid.Must(uuid.NewV7()).String()})
	if err := r.svc.deps.Store.Q.SetSetting(t.Context(), db.SetSettingParams{Key: idsKey, Value: string(other), UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.appsOf()["shop-app"].Blocker, "volume ingrest-app-shop-app-data exists") {
		t.Fatalf("a volume restored for another app did not block")
	}
	if got["stack"].Blocker != "" {
		t.Fatalf("a site named like an app without a domain blocked it: %+v", got["stack"])
	}
	r.vols.list = []containers.VolumeItem{{Name: "ingrest-app-stack_media", Runtime: "docker"}, {Name: "ingrest-app-stack-x", Runtime: "docker"}, {Name: "ingrest-app-stack_old", Runtime: "docker@rl1"}, {Name: "ingrest-app-shop-app-data-old", Runtime: "docker"}}
	if b := r.appsOf()["stack"].Blocker; !strings.Contains(b, "volume ingrest-app-stack_media exists here") {
		t.Fatalf("a compose volume without data did not block: %q", b)
	}
	res, err := r.runApps(r.appChoice("stack", false))
	if err == nil || r.outcome(res, "app", "stack").Action != "skipped" || len(r.apps.imported) != 0 {
		t.Fatalf("run over a compose volume: %v %+v", err, res)
	}
	linked, _ := json.Marshal(map[string]string{"data:volume:docker/ingrest-app-stack_media": r.ids["app:stack"]})
	if err := r.svc.deps.Store.Q.SetSetting(t.Context(), db.SetSettingParams{Key: idsKey, Value: string(linked), UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if got := r.appsOf(); got["stack"].Blocker != "" || got["shop-app"].Blocker != "" {
		t.Fatalf("its own restored compose volume or a longer volume name blocked: %q %q", got["stack"].Blocker, got["shop-app"].Blocker)
	}
	if err := r.svc.deps.Store.Q.DeleteSetting(t.Context(), idsKey); err != nil {
		t.Fatal(err)
	}
	r.vols.list, r.vols.warns = nil, []string{"docker@rl1: daemon down", "docker: Cannot connect to the Docker daemon"}
	if b := r.appsOf()["shop-app"].Blocker; !strings.Contains(b, "volumes of docker cannot be read here: Cannot connect") {
		t.Fatalf("unread runtime %q", b)
	}
	r.vols.warns = []string{"docker@rl1: daemon down"}
	r.sites.list[0].Spec.Domains = []string{"shop-app.example.com"}
	if b := r.appsOf()["shop-app"].Blocker; !strings.Contains(b, "news here serves shop-app.example.com") {
		t.Fatalf("domain here %q", b)
	}

	note := func() bool {
		return strings.Contains(strings.Join(r.appsOf()["stack"].Notes, " "), "outside the app")
	}
	if !note() {
		t.Fatal("no note about names outside the app from an older panel")
	}
	decide := func(list string) {
		if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE apps SET spec = json_set(spec, '$.run."+list+"', json('[]')) WHERE name = 'stack'"); err != nil {
			t.Fatal(err)
		}
	}
	decide("external_volumes")
	if !note() {
		t.Fatal("no note while the networks are undecided")
	}
	decide("external_networks")
	if note() {
		t.Fatal("a note for a panel that keeps the names")
	}

	r.cfg.Paths.Apps = "/var/apps"
	inv := r.inventory()
	if i := slices.IndexFunc(inv.Apps, func(a MigrateApp) bool { return a.Name == "stack" }); i < 0 || slices.Contains(inv.Apps[i].Items, "path:/srv/apps/stack/shared") {
		t.Fatalf("shared folder from another apps folder %+v", inv.Apps)
	}
	if !slices.ContainsFunc(inv.Notes, func(n string) bool { return strings.Contains(n, "compose app folders in /var/apps") }) {
		t.Fatalf("notes %q", inv.Notes)
	}
}

func TestMigrateAppsImportChecks(t *testing.T) {
	r := appFixture(t)
	for name, c := range map[string]MigrateAppChoice{
		"unknown":        {ID: uuid.Must(uuid.NewV7()).String()},
		"preview":        {ID: r.ids["app:shop-app-pr-1"]},
		"other volume":   r.appChoice("shop-app", false, "volume:docker/ingrest-app-stack_db"),
		"volume subpath": {ID: r.ids["app:shop-app"], Data: []MigratePick{{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "volume:docker/ingrest-app-shop-app-data", Subpath: "x"}}},
		"folder of git":  r.appChoice("shop-app", false, "path:/srv/apps"),
		"other folder":   {ID: r.ids["app:stack"], Data: []MigratePick{{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "path:/srv/apps", Subpath: "img/shared"}}},
		"site folder":    {ID: r.ids["app:stack"], Data: []MigratePick{{Source: "s-old", Snapshot: strings.Repeat("a", 64), Item: "path:/srv/sites/shop"}}},
		"twice":          r.appChoice("stack", false, "volume:docker/ingrest-app-stack_db", "volume:docker/ingrest-app-stack_db"),
		"pg item":        r.appChoice("stack", false, "pg:x/y"),
	} {
		if _, err := r.svc.Import(t.Context(), MigrateImportInput{Keys: "keys", Stage: r.stage, Apps: []MigrateAppChoice{c}}, "admin"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := r.svc.Import(t.Context(), MigrateImportInput{Keys: "keys", Stage: r.stage, Apps: []MigrateAppChoice{r.appChoice("stack", false), r.appChoice("stack", true)}}, "admin"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("app twice: %v", err)
	}
	if len(r.jobs) != 0 {
		t.Fatalf("a refused move started a job")
	}
}

func (r *rig) runApps(choices ...MigrateAppChoice) (*MigrateResult, error) {
	r.t.Helper()
	if _, err := r.svc.Import(r.t.Context(), MigrateImportInput{Keys: "keys", Stage: r.stage, Apps: choices}, "admin"); err != nil {
		r.t.Fatal(err)
	}
	return r.svc.Run(r.t.Context(), &testLog{}, "job1", "admin", r.jobs[len(r.jobs)-1].Params.(ImportParams))
}

func TestMigrateAppsRun(t *testing.T) {
	r := appFixture(t)
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE apps SET paused = 1 WHERE name = 'gh'"); err != nil {
		t.Fatal(err)
	}
	res, err := r.runApps(
		r.appChoice("shop-app", true, "volume:docker/ingrest-app-shop-app-data"),
		r.appChoice("stack", true, "volume:docker/ingrest-app-stack_db", "path:/srv/apps"),
		r.appChoice("img", true),
		r.appChoice("gh", true),
	)
	if err != nil {
		t.Fatalf("run: %v %+v", err, res)
	}
	kinds := []string{}
	for _, o := range res.Outcomes {
		kinds = append(kinds, o.Kind+":"+o.Name+":"+o.Action)
	}
	want := []string{
		"data:shop-app: docker/ingrest-app-shop-app-data:imported", "certificate:shop-app:imported", "app:shop-app:imported", "deploy:shop-app:started",
		"data:stack: docker/ingrest-app-stack_db:imported", "data:stack: /srv/apps/stack/shared:imported", "app:stack:imported", "deploy:stack:started",
		"registry:ghcr:imported", "app:img:imported", "deploy:img:started",
		"github_app:GitHub App:imported", "app:gh:imported",
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("outcomes\n%v\nwant\n%v", kinds, want)
	}
	if len(r.data.restored) != 3 || r.data.restored[2].Subpaths["path:/srv/apps"][0] != "stack/shared" {
		t.Fatalf("restores %+v", r.data.restored)
	}
	by := map[string]apps.ImportApp{}
	for _, in := range r.apps.imported {
		by[in.Name] = in
	}
	shop := by["shop-app"]
	if shop.ID != r.ids["app:shop-app"] || shop.Key == nil || string(shop.Key.Private) != "key-shop-app" || shop.WebhookSecret != "whsec-shop-app" || len(shop.Env) != 1 || shop.Env[0].Value != "v-shop-app" {
		t.Fatalf("shop-app input %+v", shop)
	}
	if !strings.Contains(strings.Join(r.outcome(res, "app", "shop-app").Notes, " "), apps.WebhookPath+shop.ID) {
		t.Fatalf("webhook note %+v", r.outcome(res, "app", "shop-app"))
	}
	if strings.Contains(strings.Join(r.outcome(res, "app", "img").Notes, " "), "webhook") {
		t.Fatalf("a manual image app got a webhook note: %+v", r.outcome(res, "app", "img"))
	}
	outside := func(name string) bool {
		return strings.Contains(strings.Join(r.outcome(res, "app", name).Notes, " "), "outside the app")
	}
	if !outside("stack") || outside("shop-app") {
		t.Fatalf("notes about names outside the app: stack %v, shop-app %v", outside("stack"), outside("shop-app"))
	}
	if !by["gh"].Paused || slices.Contains(r.apps.deploys, r.ids["app:gh"]+":create") || len(r.apps.deploys) != 3 {
		t.Fatalf("deploys %v", r.apps.deploys)
	}
	if len(r.regs.list) != 1 || r.regs.list[0].Host != "ghcr.io" || !r.regs.list[0].HasPassword || string(r.apps.github) != `{"id":7,"pem":"pem"}` {
		t.Fatalf("registry %+v, github %q", r.regs.list, r.apps.github)
	}
	ids, _ := r.svc.ids(t.Context())
	if ids["app:"+r.ids["app:shop-app"]] != "" {
		t.Fatalf("a kept id was linked: %v", ids)
	}

	restores, imports := len(r.data.restored), len(r.apps.imported)
	res, err = r.runApps(r.appChoice("shop-app", true, "volume:docker/ingrest-app-shop-app-data"), r.appChoice("img", true))
	if err != nil || len(r.data.restored) != restores || len(r.apps.imported) != imports || len(r.apps.deploys) != 3 {
		t.Fatalf("rerun: %v %+v", err, res)
	}
	for _, o := range res.Outcomes {
		if o.Action != "reused" {
			t.Fatalf("rerun outcome %+v", o)
		}
	}
}

func TestMigrateAppsFailures(t *testing.T) {
	r := appFixture(t)
	r.data.fail["volume:docker/ingrest-app-shop-app-data"] = errors.New("storage unreachable")
	r.apps.failNew = nil
	res, err := r.runApps(r.appChoice("shop-app", true, "volume:docker/ingrest-app-shop-app-data"), r.appChoice("stack", false))
	if err == nil || r.outcome(res, "app", "shop-app").Action != "skipped" || r.outcome(res, "app", "stack").Action != "imported" {
		t.Fatalf("failed data: %v %+v", err, res)
	}
	if slices.ContainsFunc(res.Outcomes, func(o MigrateOutcome) bool { return o.Kind == "certificate" }) || len(r.certs.imports) != 0 || len(r.apps.deploys) != 0 {
		t.Fatalf("a skipped app moved its certificate or deployed: %+v", res)
	}
	delete(r.data.fail, "volume:docker/ingrest-app-shop-app-data")
	r.apps.failChk = errors.New("runtime docker@rl1 is not available")
	restores := len(r.data.restored)
	res, err = r.runApps(r.appChoice("shop-app", true, "volume:docker/ingrest-app-shop-app-data"))
	if err == nil || r.outcome(res, "app", "shop-app").Action != "failed" || len(r.data.restored) != restores || len(r.certs.imports) != 0 {
		t.Fatalf("refused import restored data: %v %+v", err, res)
	}
	r.apps.failChk = nil

	r.app("half", apps.AppSpec{Source: apps.AppSource{URL: "git@github.com:acme/half.git", Auth: "key"}, Build: apps.AppBuild{Builder: "dockerfile"}, Run: apps.AppRun{Port: 80, Volumes: []apps.AppVolume{{Name: "a", Path: "/a"}, {Name: "b", Path: "/b"}}}}, "", "")
	r.data.latest[0].Items = append(r.data.latest[0].Items, backups.BackupItem{Key: "volume:docker/ingrest-app-half-a", Kind: backups.SourceVolume}, backups.BackupItem{Key: "volume:docker/ingrest-app-half-b", Kind: backups.SourceVolume})
	r.data.fail["volume:docker/ingrest-app-half-b"] = errors.New("storage unreachable")
	half := r.appChoice("half", false, "volume:docker/ingrest-app-half-a", "volume:docker/ingrest-app-half-b")
	if res, err = r.runApps(half); err == nil || r.outcome(res, "app", "half").Action != "skipped" {
		t.Fatalf("half restored: %v %+v", err, res)
	}
	if n := strings.Join(r.outcome(res, "app", "half").Notes, " "); !strings.Contains(n, "restored here and kept: docker/ingrest-app-half-a;") {
		t.Fatalf("kept data note %q", n)
	}
	r.vols.list = append(r.vols.list, containers.VolumeItem{Name: "ingrest-app-half-a", Runtime: "docker"})
	delete(r.data.fail, "volume:docker/ingrest-app-half-b")
	if b := r.appsOf()["half"].Blocker; b != "" {
		t.Fatalf("its own restored volume blocked a retry: %q", b)
	}
	if res, err = r.runApps(half); err != nil || r.outcome(res, "app", "half").Action != "imported" {
		t.Fatalf("retry: %v %+v", err, res)
	}
	if ids, _ := r.svc.ids(t.Context()); len(ids) != 0 {
		t.Fatalf("data links left after the import: %v", ids)
	}
	r.apps.list = slices.DeleteFunc(r.apps.list, func(a apps.App) bool { return a.Name == "half" })
	if b := r.appsOf()["half"].Blocker; !strings.Contains(b, "volume ingrest-app-half-a exists here") {
		t.Fatalf("a volume of a moved and deleted app did not block: %q", b)
	}

	r.apps.failNew = errors.New("runtime docker@rl1 is not available")
	res, err = r.runApps(r.appChoice("img", true))
	if err == nil || r.outcome(res, "app", "img").Action != "failed" || len(r.apps.deploys) != 0 {
		t.Fatalf("failed import: %v %+v", err, res)
	}
	r.apps.failNew = nil
	r.regs.list = []registries.Registry{{ID: uuid.Must(uuid.NewV7()).String(), Name: "ghcr", Host: "registry.example.com", Username: "bot"}}
	r.apps.ghHere = true
	res, err = r.runApps(r.appChoice("img", false), r.appChoice("gh", false))
	if reg := r.outcome(res, "registry", "ghcr"); err != nil || reg.Action != "imported" || len(r.regs.list) != 2 || r.regs.list[1].Name != "ghcr-2" || r.regs.list[1].Host != "ghcr.io" || !strings.Contains(strings.Join(reg.Notes, " "), "this one is ghcr-2") {
		t.Fatalf("registry name of another host: %v %+v %+v", err, res, r.regs.list)
	}
	if r.outcome(res, "github_app", "GitHub App").Action != "reused" || r.apps.github != nil {
		t.Fatalf("github: %+v", res)
	}

	r = appFixture(t)
	r.regs.list = []registries.Registry{{ID: uuid.Must(uuid.NewV7()).String(), Name: "ghcr", Host: "ghcr.io", Username: "other"}, {ID: uuid.Must(uuid.NewV7()).String(), Name: "mine", Host: "ghcr.io", Username: "bot"}}
	res, err = r.runApps(r.appChoice("img", false))
	if reg := r.outcome(res, "registry", "ghcr"); err != nil || reg.Action != "reused" || reg.ID != r.regs.list[1].ID || len(r.regs.list) != 2 {
		t.Fatalf("same host and user: %v %+v", err, res)
	}

	r = appFixture(t)
	r.regs.list = []registries.Registry{{ID: uuid.Must(uuid.NewV7()).String(), Name: "ghcr", Host: "ghcr.io", Username: "other"}}
	res, err = r.runApps(r.appChoice("img", false))
	reg := r.outcome(res, "registry", "ghcr")
	notes := strings.Join(reg.Notes, " ")
	if err != nil || reg.Action != "imported" || len(r.regs.list) != 2 || r.regs.list[1].Name != "ghcr-2" || r.regs.list[1].Username != "bot" {
		t.Fatalf("same host, other user: %v %+v %+v", err, res, r.regs.list)
	}
	if !strings.Contains(notes, "the name ghcr is taken here") || !strings.Contains(notes, "another login for ghcr.io") {
		t.Fatalf("notes %q", notes)
	}

	r = appFixture(t)
	now := time.Now().UTC()
	rid := uuid.Must(uuid.NewV7()).String()
	if err := r.st.Q.CreateRegistry(t.Context(), db.CreateRegistryParams{ID: rid, NodeID: store.LocalNode, Name: "hub", Host: "index.docker.io", Username: "bot", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	r.app("hubapp", apps.AppSpec{Build: apps.AppBuild{Builder: "image", Image: "acme/hubapp:2"}, Source: apps.AppSource{Trigger: "manual"}, Run: apps.AppRun{Port: 80}}, "", "")
	r.regs.list = []registries.Registry{{ID: uuid.Must(uuid.NewV7()).String(), Name: "dockerhub", Host: "docker.io", Username: "bot"}}
	res, err = r.runApps(r.appChoice("hubapp", false))
	if reg := r.outcome(res, "registry", "hub"); err != nil || reg.Action != "reused" || reg.ID != r.regs.list[0].ID || len(r.regs.list) != 1 {
		t.Fatalf("docker hub alias: %v %+v", err, res)
	}
}

func TestFreeRegistryName(t *testing.T) {
	long := strings.Repeat("é", 64)
	local := []registries.Registry{{Name: "a"}, {Name: "a-2"}, {Name: long}}
	if got := freeRegistryName(local, "a"); got != "a-3" {
		t.Fatalf("a: %q", got)
	}
	if got := freeRegistryName(local, "b"); got != "b" {
		t.Fatalf("b: %q", got)
	}
	got := freeRegistryName(local, long)
	if n := utf8.RuneCountInString(got); n > 64 || !strings.HasSuffix(got, "-2") || !utf8.ValidString(got) {
		t.Fatalf("long: %q (%d runes)", got, n)
	}
}

func TestMigrateAppsMapCertificates(t *testing.T) {
	r := appFixture(t)
	wild := r.cert("wild", "", true, "*.example.com")
	pr := r.cert("previews", "", false, "*.pr.example.com")
	r.app("certapp", apps.AppSpec{Source: apps.AppSource{URL: "https://example.com/acme/c.git", Auth: "none"}, Build: apps.AppBuild{Builder: "dockerfile"}, Run: apps.AppRun{Port: 80, Domain: "c.example.com", Certificate: wild}, Preview: &apps.AppPreview{Enabled: true, Domain: "pr.example.com", Certificate: pr}}, "", "")
	r.certs.certs = []certs.Certificate{{ID: wild, Name: "older", Subjects: []string{"older.example.com"}}}
	res, err := r.runApps(r.appChoice("certapp", false))
	if err == nil || !strings.Contains(err.Error(), "1 of 3") || r.outcome(res, "certificate", "previews").Action != "failed" {
		t.Fatalf("run: %v %+v", err, res)
	}
	moved := r.outcome(res, "certificate", "wild").ID
	in := r.apps.imported[0]
	if moved == wild || in.Spec.Run.Certificate != moved {
		t.Fatalf("run certificate %q, moved as %q", in.Spec.Run.Certificate, moved)
	}
	if in.Spec.Preview == nil || in.Spec.Preview.Certificate != "" || !strings.Contains(strings.Join(r.outcome(res, "app", "certapp").Notes, " "), "previews are served over HTTP") {
		t.Fatalf("preview certificate %+v %+v", in.Spec.Preview, r.outcome(res, "app", "certapp"))
	}
}
