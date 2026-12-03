package library

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestPooledSequence(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	hinted := strings.Replace(localApp, "needs: [postgres]\n", "needs: [postgres]\npooler: transaction\n", 1)
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(hinted, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	in := LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "pooled", Postgres: "pg1", Pooled: true}
	log := &testLog{}
	var id string
	check := func(step string, pooled bool) {
		t.Helper()
		env := e.st.files("stack-pooled").Env
		host, port := "ingrest-pg-main'", "5432'"
		if pooled {
			host, port = "ingrest-pgb-main'", "6432'"
		}
		for _, want := range []string{"DB_HOST='" + host, "PGHOST='" + host, "DB_PORT='" + port, "PGPORT='" + port, "DATABASE_DIRECT_URL='postgres://pooled:pgsecret@ingrest-pg-main:5432/pooled?sslmode=disable'"} {
			if !strings.Contains(env, want) {
				t.Fatalf("%s: env lacks %s:\n%s", step, want, env)
			}
		}
		cur, err := e.svc.Installed(ctx, id)
		if err != nil || cur.PgPooled != pooled || cur.Status != StatusInstalled || cur.Pooler != "transaction" {
			t.Fatalf("%s: view %+v %v", step, cur, err)
		}
		users, err := e.svc.PgUsers(ctx, "pg1")
		if err != nil || len(users) != 1 || users[0].Pooled != pooled {
			t.Fatalf("%s: links %+v %v", step, users, err)
		}
	}
	change := func(mode string, cfg *LibraryConfigure) error {
		t.Helper()
		_, jp, err := e.svc.PrepareChange(ctx, id, mode, cfg, false)
		if err != nil {
			return err
		}
		return e.svc.RunChange(ctx, log, "admin", jp)
	}
	on, off := true, false

	if _, err := e.svc.Plan(ctx, in); err == nil || !strings.Contains(err.Error(), "pooler") {
		t.Fatalf("plan with the pooler off: %v", err)
	}
	if _, _, err := e.svc.Install(ctx, in); err == nil {
		t.Fatal("install with the pooler off accepted")
	}
	e.pg.pooler = true
	plan, err := e.svc.Plan(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Env, "DB_HOST='ingrest-pgb-main'") || !strings.Contains(plan.Env, "DB_PORT='6432'") {
		t.Fatalf("plan env:\n%s", plan.Env)
	}
	if !hasStep(plan, "pooler") {
		t.Fatalf("plan steps %+v", plan.Steps)
	}
	_, jp, err := e.svc.Install(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id = jp.ID
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	check("install", true)

	if err := change("configure", &LibraryConfigure{Params: map[string]any{"TITLE": "Pooled"}}); err != nil {
		t.Fatal(err)
	}
	check("configure without pooled", true)

	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(hinted, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	if err := change("upgrade", nil); err != nil {
		t.Fatal(err)
	}
	check("upgrade", true)

	if err := change("configure", &LibraryConfigure{Pooled: &off}); err != nil {
		t.Fatal(err)
	}
	check("direct", false)

	e.pg.pooler = false
	if _, _, err := e.svc.PrepareChange(ctx, id, "configure", &LibraryConfigure{Pooled: &on}, false); err == nil {
		t.Fatal("pooled with the pooler off accepted")
	}
	check("refused", false)
	if err := change("rollback", nil); err != nil {
		t.Fatal(err)
	}
	check("rollback while direct", false)

	e.pg.pooler = true
	e.st.applyErr = errors.New("boom")
	if err := change("configure", &LibraryConfigure{Pooled: &on}); err == nil {
		t.Fatal("failed apply reported success")
	}
	e.st.applyErr = nil
	check("failed apply", false)

	e.st.applyErr, e.st.revertErr = errors.New("boom"), errors.New("disk full")
	if err := change("configure", &LibraryConfigure{Pooled: &on}); err == nil {
		t.Fatal("failed revert reported success")
	}
	e.st.applyErr, e.st.revertErr = nil, nil
	check("failed revert keeps the pooled files counted", true)
	if err := change("configure", &LibraryConfigure{Pooled: &off}); err != nil {
		t.Fatal(err)
	}
	check("direct after the failed revert", false)

	if err := change("configure", &LibraryConfigure{Pooled: &on}); err != nil {
		t.Fatal(err)
	}
	check("pooled again", true)

	e.pg.pooler = false
	for _, mode := range []string{"upgrade", "configure"} {
		var cfg *LibraryConfigure
		if mode == "configure" {
			cfg = &LibraryConfigure{Params: map[string]any{"TITLE": "Off"}}
		}
		if _, _, err := e.svc.PrepareChange(ctx, id, mode, cfg, false); err == nil {
			t.Fatalf("%s of a pooled app with the pooler turned off: %v", mode, err)
		}
		check(mode+" refused after the pooler went off", true)
	}
	if err := change("configure", &LibraryConfigure{Pooled: &off}); err != nil {
		t.Fatal(err)
	}
	check("direct after the pooler went off", false)
}

func TestPooledNeedsPostgres(t *testing.T) {
	e := newEnv(t)
	e.pg.pooler = true
	ctx := t.Context()
	raw := strings.NewReplacer("needs: [postgres]\n", "", "      networks: [default, pg]\n", "", "  networks:\n    pg:\n      external: true\n      name: ${INGREST_PG_NETWORK}\n", "").Replace(strings.ReplaceAll(localApp, "%s", "1.0"))
	if _, err := e.svc.SaveLocalApp(ctx, raw, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Plan(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "plain", Pooled: true}); err == nil {
		t.Fatal("pooled app without postgres accepted")
	}
}

func hasStep(p *LibraryPlan, kind string) bool {
	for _, s := range p.Steps {
		if s.Kind == kind {
			return true
		}
	}
	return false
}

func TestPoolerModesMatchSchema(t *testing.T) {
	want := strings.Join(poolerModes, ",")
	for _, typ := range []reflect.Type{reflect.TypeFor[LibraryManifest](), reflect.TypeFor[LibraryInstall]()} {
		f, _ := typ.FieldByName("Pooler")
		if got := f.Tag.Get("enum"); got != want {
			t.Errorf("%s.Pooler enum %q, want %q", typ.Name(), got, want)
		}
	}
}
