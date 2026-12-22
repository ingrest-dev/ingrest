package migrate

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (r *rig) pgInstance(name, kind string, major, port int) string {
	r.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	now := time.Now().UTC()
	if err := r.st.Q.InsertPgInstance(r.t.Context(), db.InsertPgInstanceParams{
		ID: id, NodeID: store.LocalNode, Name: name, Kind: kind, Major: int64(major), Host: "127.0.0.1", Port: int64(port),
		Username: "postgres", Password: []byte{1}, Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		r.t.Fatal(err)
	}
	r.ids["pg:"+name] = id
	return id
}

func (r *rig) pgSecret(instance, role, password string) {
	r.t.Helper()
	sealed, err := r.box.Seal([]byte(password), "pg-role:"+instance+":"+role)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.Q.UpsertPgSecret(r.t.Context(), db.UpsertPgSecretParams{InstanceID: instance, Role: role, Password: sealed, RotatedAt: time.Now().UTC()}); err != nil {
		r.t.Fatal(err)
	}
}

func dbFixture(t *testing.T) *rig {
	r := fixture(t)
	main := r.pgInstance("main", postgres.KindManaged, 18, 5432)
	ext := r.pgInstance("ext", postgres.KindExternal, 16, 5432)
	r.pgSecret(main, "shop", "shop-pw")
	r.pgSecret(main, "report", "report-pw")
	r.pgSecret(main, "ingrest_reader", "reader-pw")
	r.data.latest[0].Items = []backups.BackupItem{{Key: "pg:" + main + "/shop", Kind: backups.SourcePG}, {Key: "pg:" + main + "/logs", Kind: backups.SourcePG}}
	r.data.latest[1].Items = []backups.BackupItem{{Key: "pg:" + main + "/shop", Kind: backups.SourcePG}, {Key: "pg:" + ext + "/crm", Kind: backups.SourcePG}, {Key: "volume:docker/x", Kind: backups.SourceVolume}}
	r.data.onRestore = func(in backups.ForeignInPlace) {
		if id, ok := in.Instances[in.Items[0]]; ok {
			_, name, _ := dbKey(in.Items[0])
			if !slices.Contains(r.pg.dbs[id], name) {
				r.pg.dbs[id] = append(r.pg.dbs[id], name)
			}
		}
	}
	return r
}

func (r *rig) dbKey(name string) string { return "pg:" + r.ids["pg:main"] + "/" + name }

func (r *rig) dbChoice(name string, replace bool) MigrateDatabaseChoice {
	src, snap := "s-new", strings.Repeat("b", 64)
	if name == "logs" {
		src, snap = "s-old", strings.Repeat("a", 64)
	}
	return MigrateDatabaseChoice{Key: r.dbKey(name), Data: MigratePick{Source: src, Snapshot: snap, Item: r.dbKey(name)}, Replace: replace}
}

func (r *rig) runAll(sites []MigrateSiteChoice, dbs ...MigrateDatabaseChoice) (*MigrateResult, error) {
	r.t.Helper()
	if _, err := r.svc.Import(r.t.Context(), MigrateImportInput{Keys: "keys", Stage: r.stage, Sites: sites, Databases: dbs}, "admin"); err != nil {
		r.t.Fatal(err)
	}
	return r.svc.Run(r.t.Context(), &testLog{}, "job1", "admin", r.jobs[len(r.jobs)-1].Params.(ImportParams))
}

func (r *rig) inventory() *MigrateInventory {
	r.t.Helper()
	inv, err := r.svc.Inventory(r.t.Context(), "keys", "")
	if err != nil {
		r.t.Fatal(err)
	}
	return inv
}

func (r *rig) databases() map[string]MigrateDatabase {
	r.t.Helper()
	inv := r.inventory()
	out := map[string]MigrateDatabase{}
	for _, d := range inv.Databases {
		out[d.Name] = d
	}
	if !slices.ContainsFunc(inv.Notes, func(n string) bool { return strings.Contains(n, "external server ext") }) {
		r.t.Fatalf("no note on the external server: %q", inv.Notes)
	}
	return out
}

func TestMigrateDatabasesInventory(t *testing.T) {
	r := dbFixture(t)
	got := r.databases()
	if len(got) != 2 {
		t.Fatalf("databases %+v", got)
	}
	shop, logs := got["shop"], got["logs"]
	if !shop.Create || shop.Role != "shop" || shop.Instance != "main" || shop.Major != 18 || len(shop.Data) != 2 || shop.Data[0].Source != "s-new" || shop.Data[0].Item != r.dbKey("shop") {
		t.Fatalf("shop %+v", shop)
	}
	if !logs.Create || logs.Role != "" || len(logs.Data) != 1 || logs.Blocker != "" {
		t.Fatalf("logs %+v", logs)
	}

	local := uuid.Must(uuid.NewV7()).String()
	r.pg.list = []postgres.PgInstance{{ID: local, Name: "main", Kind: postgres.KindManaged}}
	r.pg.dbs[local] = []string{"shop"}
	got = r.databases()
	if shop := got["shop"]; shop.Create || !shop.Exists || shop.Imported {
		t.Fatalf("shop exists here %+v", shop)
	}
	if logs := got["logs"]; logs.Exists || logs.Create {
		t.Fatalf("logs %+v", logs)
	}
	if !slices.ContainsFunc(r.inventory().Notes, func(n string) bool {
		return strings.Contains(n, "roles report of PostgreSQL main") && !strings.Contains(n, "ingrest_reader") && !strings.Contains(n, "shop")
	}) {
		t.Fatalf("no note on the roles that stay: %q", r.inventory().Notes)
	}
	r.pg.list[0].Major = 17
	if shop := r.databases()["shop"]; !strings.Contains(strings.Join(shop.Notes, " "), "runs PostgreSQL 17, the dump comes from 18") {
		t.Fatalf("older instance here %+v", shop)
	}
	r.pg.list[0].Major = 18
	if err := store.SaveJSON(t.Context(), r.svc.deps.Store.Q, idsKey, map[string]string{"db:" + r.dbKey("shop"): local + "/shop"}); err != nil {
		t.Fatal(err)
	}
	if shop := r.databases()["shop"]; !shop.Imported || shop.Exists {
		t.Fatalf("moved shop %+v", shop)
	}

	r.pg.dbErr[local] = errors.New("connection refused")
	if shop := r.databases()["shop"]; shop.Exists || shop.Imported || !strings.Contains(strings.Join(shop.Notes, " "), "did not answer") {
		t.Fatalf("instance down %+v", shop)
	}
	r.pg.list[0].Kind = postgres.KindExternal
	if shop := r.databases()["shop"]; !strings.Contains(shop.Blocker, "external server named main") {
		t.Fatalf("external here %+v", shop)
	}
	r.pg.list = nil
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_instances SET major = 12 WHERE name = 'main'"); err != nil {
		t.Fatal(err)
	}
	if shop := r.databases()["shop"]; !shop.Create || !strings.Contains(strings.Join(shop.Notes, " "), "PostgreSQL 12 is not offered") {
		t.Fatalf("old major %+v", shop)
	}
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_instances SET major = 25 WHERE name = 'main'"); err != nil {
		t.Fatal(err)
	}
	if shop := r.databases()["shop"]; !strings.Contains(strings.Join(shop.Notes, " "), "the dump comes from 25") {
		t.Fatalf("newer major %+v", shop)
	}
	r.data.latest[2].ItemsErr = "the storage did not answer"
	inv := r.inventory()
	if !slices.ContainsFunc(inv.Notes, func(n string) bool {
		return strings.Contains(n, "set other on far could not be read (the storage did not answer)")
	}) {
		t.Fatalf("unread contents: %q", inv.Notes)
	}
	r.pg.listErr = errors.New("docker is down")
	inv, err := r.svc.Inventory(t.Context(), "keys", "")
	if err != nil || len(inv.Databases) != 0 || !slices.ContainsFunc(inv.Notes, func(n string) bool { return strings.Contains(n, "docker is down") }) {
		t.Fatalf("PostgreSQL down %+v %v", inv, err)
	}
	if r.data.closed != 11 {
		t.Fatalf("keys closed %d times", r.data.closed)
	}
}

func TestMigrateDatabasesImportChecks(t *testing.T) {
	r := dbFixture(t)
	ext := "pg:" + r.ids["pg:ext"] + "/crm"
	for name, in := range map[string]MigrateImportInput{
		"nothing":       {},
		"twice":         {Databases: []MigrateDatabaseChoice{r.dbChoice("shop", false), r.dbChoice("shop", true)}},
		"external":      {Databases: []MigrateDatabaseChoice{{Key: ext, Data: MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: ext}}}},
		"not a db":      {Databases: []MigrateDatabaseChoice{{Key: "volume:docker/x", Data: MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: "volume:docker/x"}}}},
		"other item":    {Databases: []MigrateDatabaseChoice{{Key: r.dbKey("shop"), Data: MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: r.dbKey("logs")}}}},
		"with subpath":  {Databases: []MigrateDatabaseChoice{{Key: r.dbKey("shop"), Data: MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: r.dbKey("shop"), Subpath: "x"}}}},
		"unknown inst.": {Databases: []MigrateDatabaseChoice{{Key: "pg:nope/shop", Data: MigratePick{Source: "s-new", Snapshot: strings.Repeat("b", 64), Item: "pg:nope/shop"}}}},
	} {
		in.Keys, in.Stage = "keys", r.stage
		if _, err := r.svc.Import(t.Context(), in, "admin"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(r.jobs) != 0 {
		t.Fatalf("a refused move started a job: %+v", r.jobs)
	}
}

func TestMigrateDatabasesRun(t *testing.T) {
	r := dbFixture(t)
	res, err := r.runAll([]MigrateSiteChoice{{ID: r.ids["blog"]}}, r.dbChoice("shop", false), r.dbChoice("logs", false))
	if err != nil {
		t.Fatalf("first run: %v %+v", err, res)
	}
	kinds := []string{}
	for _, o := range res.Outcomes {
		kinds = append(kinds, o.Kind+":"+o.Name+":"+o.Action)
	}
	if want := []string{"pg_instance:main:imported", "pg_role:main/shop:imported", "database:main/shop:imported", "database:main/logs:imported", "site:blog:imported"}; !slices.Equal(kinds, want) {
		t.Fatalf("outcomes %v, want %v", kinds, want)
	}
	if !slices.Equal(r.pg.created, []string{"main/18"}) || len(r.pg.list) != 1 {
		t.Fatalf("instances created %v", r.pg.created)
	}
	local := r.pg.list[0].ID
	if !strings.Contains(strings.Join(r.outcome(res, "pg_instance", "main").Notes, " "), "127.0.0.1:5440") {
		t.Fatalf("port note missing: %+v", r.outcome(res, "pg_instance", "main"))
	}
	if pw := r.pg.roles[local]; len(pw) != 1 || pw["shop"] != "shop-pw" {
		t.Fatalf("roles %v", pw)
	}
	if len(r.data.restored) != 2 {
		t.Fatalf("restores %+v", r.data.restored)
	}
	for i, name := range []string{"shop", "logs"} {
		in := r.data.restored[i]
		if in.Items[0] != r.dbKey(name) || in.Instances[r.dbKey(name)] != local || in.Subpaths != nil {
			t.Fatalf("restore %d %+v", i, in)
		}
	}
	if in := r.data.restored[1]; in.Source != "s-old" {
		t.Fatalf("logs from %s", in.Source)
	}
	ids, _ := r.svc.ids(t.Context())
	if ids["db:"+r.dbKey("shop")] != local+"/shop" || ids["db:"+r.dbKey("logs")] != local+"/logs" {
		t.Fatalf("id links %v", ids)
	}

	res, err = r.runAll(nil, r.dbChoice("shop", false), r.dbChoice("logs", false))
	if err != nil || len(r.data.restored) != 2 || len(r.pg.created) != 1 {
		t.Fatalf("rerun: %v %+v, restores %d", err, res, len(r.data.restored))
	}
	for _, o := range res.Outcomes {
		if o.Action != "reused" || len(o.Notes) > 1 {
			t.Fatalf("rerun outcome %+v", o)
		}
	}

	res, err = r.runAll(nil, r.dbChoice("shop", true))
	if err != nil || len(r.data.restored) != 3 || r.outcome(res, "database", "main/shop").Action != "imported" {
		t.Fatalf("replace a moved database: %v %+v", err, res)
	}

	if err := store.SaveJSON(t.Context(), r.svc.deps.Store.Q, idsKey, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	r.pg.roles[local]["shop"] = "changed-here"
	res, err = r.runAll(nil, r.dbChoice("shop", false), r.dbChoice("logs", false))
	if err == nil || len(r.data.restored) != 3 || !strings.Contains(r.outcome(res, "database", "main/logs").Error, "choose replace") || !strings.Contains(r.outcome(res, "database", "main/shop").Error, "choose replace") {
		t.Fatalf("a database of this server was replaced: %v %+v", err, res)
	}
	delete(r.pg.roles[local], "shop")
	res, _ = r.runAll(nil, r.dbChoice("shop", false))
	if _, ok := r.pg.roles[local]["shop"]; ok || slices.ContainsFunc(res.Outcomes, func(o MigrateOutcome) bool { return o.Kind == "pg_role" }) {
		t.Fatalf("a skipped database brought its role: %+v %v", res, r.pg.roles[local])
	}
	r.data.fail[r.dbKey("shop")] = errors.New("pg_restore failed")
	res, _ = r.runAll(nil, r.dbChoice("shop", true))
	if o := r.outcome(res, "database", "main/shop"); o.Action != "failed" || !strings.Contains(strings.Join(o.Notes, " "), "removed again") {
		t.Fatalf("failed restore %+v", o)
	}
	if _, ok := r.pg.roles[local]["shop"]; ok {
		t.Fatalf("a failed restore left its role: %v", r.pg.roles[local])
	}
	delete(r.data.fail, r.dbKey("shop"))
	r.pg.roles[local]["shop"] = "changed-here"
	res, err = r.runAll(nil, r.dbChoice("shop", true))
	if o := r.outcome(res, "pg_role", "main/shop"); err != nil || o.Action != "reused" || len(o.Notes) != 1 || r.pg.roles[local]["shop"] != "changed-here" {
		t.Fatalf("existing role %v %+v %v", err, o, r.pg.roles[local])
	}
	res, err = r.runAll(nil, r.dbChoice("logs", true))
	if err != nil || len(r.data.restored) != 5 || !strings.Contains(strings.Join(r.outcome(res, "database", "main/logs").Notes, " "), "safety dump") {
		t.Fatalf("replace: %v %+v", err, res)
	}
}

func TestMigrateDatabasesInstanceFails(t *testing.T) {
	r := dbFixture(t)
	r.pg.failNew = errors.New("volume ingrest-pg-main already exists")
	res, err := r.runAll([]MigrateSiteChoice{{ID: r.ids["blog"]}}, r.dbChoice("shop", false), r.dbChoice("logs", false))
	if err == nil || len(r.data.restored) != 0 || len(r.pg.roles) != 0 || len(r.pg.created) != 1 {
		t.Fatalf("failed instance: %v %+v, restores %d, created %v", err, res, len(r.data.restored), r.pg.created)
	}
	if o := r.outcome(res, "pg_instance", "main"); o.Action != "failed" || !strings.Contains(o.Error, "already exists") {
		t.Fatalf("instance %+v", o)
	}
	for _, name := range []string{"main/shop", "main/logs"} {
		if o := r.outcome(res, "database", name); o.Action != "skipped" || o.Error != "its instance did not move" {
			t.Fatalf("%s %+v", name, o)
		}
	}
	if r.outcome(res, "site", "blog").Action != "imported" {
		t.Fatalf("a failed database blocked a site: %+v", res)
	}
	r.pg.failNew = nil
	r.pg.list = []postgres.PgInstance{{ID: uuid.Must(uuid.NewV7()).String(), Name: "main", Kind: postgres.KindExternal}}
	res, _ = r.runAll(nil, r.dbChoice("shop", false))
	if o := r.outcome(res, "pg_instance", "main"); o.Action != "skipped" || len(r.pg.created) != 1 || len(r.data.restored) != 0 {
		t.Fatalf("external instance here %+v", o)
	}
	r.pg.list = nil
	if _, err := r.st.DB.ExecContext(t.Context(), "UPDATE pg_instances SET major = 12 WHERE name = 'main'"); err != nil {
		t.Fatal(err)
	}
	res, err = r.runAll(nil, r.dbChoice("shop", false))
	if o := r.outcome(res, "pg_instance", "main"); err != nil || r.pg.created[1] != fmt.Sprintf("main/%d", postgres.DefaultMajor()) || !strings.Contains(strings.Join(o.Notes, " "), "PostgreSQL 12 is not offered") {
		t.Fatalf("old major: %v %+v %v", err, o, r.pg.created)
	}
}

func TestMigrateDatabaseRoleNames(t *testing.T) {
	r := dbFixture(t)
	main := r.ids["pg:main"]
	r.pgSecret(main, "ingrest_app", "app-pw")
	r.data.latest[0].Items = append(r.data.latest[0].Items, backups.BackupItem{Key: "pg:" + main + "/ingrest_app", Kind: backups.SourcePG}, backups.BackupItem{Key: "pg:" + main + "/ingrest_reader", Kind: backups.SourcePG})
	got := r.databases()
	if got["ingrest_app"].Role != "ingrest_app" || got["ingrest_reader"].Role != "" {
		t.Fatalf("roles %+v", got)
	}
	res, err := r.runAll(nil, r.dbChoice("ingrest_app", false), r.dbChoice("ingrest_reader", false))
	if err != nil {
		t.Fatalf("run: %v %+v", err, res)
	}
	local := r.pg.list[0].ID
	if pw := r.pg.roles[local]; len(pw) != 1 || pw["ingrest_app"] != "app-pw" {
		t.Fatalf("roles here %v", pw)
	}
}
