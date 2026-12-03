package postgres

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

func TestPoolerSettingsSequence(t *testing.T) {
	budget := 92
	steps := []struct {
		name  string
		in    PgPoolerSettings
		field string
		check func(PgPoolerSettings) bool
	}{
		{"defaults", PgPoolerSettings{}, "", func(v PgPoolerSettings) bool {
			return v.PoolMode == "transaction" && v.MaxClientConn == 500 && v.MaxDBConnections == 20 && v.DefaultPoolSize == 10 && v.Databases != nil
		}},
		{"session database", PgPoolerSettings{Databases: []PgPoolerDatabase{{Name: "shop", PoolMode: "session"}}}, "", func(v PgPoolerSettings) bool {
			return len(v.Databases) == 1
		}},
		{"over budget", PgPoolerSettings{MaxDBConnections: 93}, "max_db_connections", nil},
		{"pair over database cap", PgPoolerSettings{MaxDBConnections: 5, DefaultPoolSize: 6}, "default_pool_size", nil},
		{"small database cap lowers the pair default", PgPoolerSettings{MaxDBConnections: 4}, "", func(v PgPoolerSettings) bool { return v.DefaultPoolSize == 4 }},
		{"listed twice", PgPoolerSettings{Databases: []PgPoolerDatabase{{Name: "a", PoolMode: "session"}, {Name: "a", PoolMode: "transaction"}}}, "databases[1].name", nil},
		{"bad name", PgPoolerSettings{Databases: []PgPoolerDatabase{{Name: "a b", PoolMode: "session"}}}, "databases[0].name", nil},
		{"restore temp name", PgPoolerSettings{Databases: []PgPoolerDatabase{{Name: "shop", PoolMode: "session"}, {Name: "ingrest_tmp_aaaa0001", PoolMode: "session"}}}, "databases[1].name", nil},
		{"replaced database name", PgPoolerSettings{Databases: []PgPoolerDatabase{{Name: "ingrest_old_bbbb0002", PoolMode: "transaction"}}}, "databases[0].name", nil},
		{"bad mode", PgPoolerSettings{PoolMode: "statement"}, "pool_mode", nil},
		{"few clients", PgPoolerSettings{MaxClientConn: 5}, "max_client_conn", nil},
	}
	for _, st := range steps {
		v := defaultsOf(st.in, budget)
		err := validPooler(v, budget)
		got := ""
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			got = fe.Field
		} else if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if got != st.field {
			t.Fatalf("%s: field %q, want %q (%v)", st.name, got, st.field, err)
		}
		if st.check != nil && !st.check(v) {
			t.Fatalf("%s: %+v", st.name, v)
		}
	}
	if v := defaultsOf(PgPoolerSettings{}, 3); v.MaxDBConnections != 3 || validPooler(v, 3) != nil {
		t.Fatalf("a small budget caps the default: %+v", v)
	}
	if err := validPooler(defaultsOf(PgPoolerSettings{}, 0), 0); err == nil {
		t.Fatal("no budget must refuse the pooler")
	}
}

func TestPoolerBudgetShrinks(t *testing.T) {
	saved := defaultsOf(PgPoolerSettings{MaxDBConnections: 80, DefaultPoolSize: 40}, 92)
	if err := validPooler(saved, 92); err != nil {
		t.Fatal(err)
	}
	for _, st := range []struct {
		budget, db, pair int
		cut              bool
	}{{92, 80, 40, false}, {80, 80, 40, false}, {30, 30, 30, true}, {0, 1, 1, true}, {92, 80, 40, false}} {
		got, cut := fitBudget(saved, st.budget)
		if got.MaxDBConnections != st.db || got.DefaultPoolSize != st.pair || cut != st.cut {
			t.Fatalf("budget %d: %+v cut=%v", st.budget, got, cut)
		}
		if st.budget > 0 && validPooler(got, st.budget) != nil {
			t.Fatalf("budget %d: fitted settings are invalid: %+v", st.budget, got)
		}
	}
	if saved.MaxDBConnections != 80 {
		t.Fatal("fitting must not change the saved settings")
	}
}

func TestPoolerIni(t *testing.T) {
	r := db.PgInstance{Name: "main", Dbname: "maint", Username: "postgres"}
	set := defaultsOf(PgPoolerSettings{Databases: []PgPoolerDatabase{{Name: "shop", PoolMode: "session"}}}, 50)
	sock := poolerIni(r, set, true)
	for _, want := range []string{"shop = host=/run/postgresql port=5432 dbname=shop pool_mode=session\n", "* = host=/run/postgresql port=5432\n"} {
		if !strings.Contains(sock, want) {
			t.Errorf("socket ini lacks %q:\n%s", want, sock)
		}
	}
	if strings.Contains(sock, "ingrest-pg-main") {
		t.Errorf("socket ini still names the container:\n%s", sock)
	}
	ini := poolerIni(r, set, false)
	for _, want := range []string{
		"shop = host=ingrest-pg-main port=5432 dbname=shop pool_mode=session\n",
		"* = host=ingrest-pg-main port=5432\n",
		"auth_dbname = maint\n",
		"auth_user = ingrest_pooler\n",
		"pool_mode = transaction\n",
		"max_db_connections = 20\n",
		"unix_socket_dir = \n",
		"max_prepared_statements = 200\n",
		"ignore_startup_parameters = extra_float_digits\n",
		"log_connections = 0\n",
		"log_disconnections = 0\n",
		"log_stats = 0\n",
	} {
		if !strings.Contains(ini, want) {
			t.Errorf("ini lacks %q:\n%s", want, ini)
		}
	}
	if strings.Index(ini, "shop =") > strings.Index(ini, "* =") {
		t.Error("listed databases must come before the fallback")
	}
	if got := poolerUserlist(`p"w`); got != "\"ingrest_pooler\" \"p\\\"w\"\n" {
		t.Errorf("userlist %q", got)
	}
}

func TestPoolerAuthSQL(t *testing.T) {
	sql := strings.Join(poolerAuthSQL("o'admin"), "\n")
	for _, want := range []string{"SECURITY DEFINER", "SET search_path = pg_catalog", "NOT rolsuper", "NOT rolreplication", "NOT rolbypassrls", "'o''admin'", "'ingrest_reader'", "'ingrest_pooler'", "REVOKE ALL ON FUNCTION ingrest.pooler_auth(text) FROM PUBLIC", "GRANT EXECUTE ON FUNCTION ingrest.pooler_auth(text) TO " + ident(poolerRole)} {
		if !strings.Contains(sql, want) {
			t.Errorf("auth SQL lacks %q", want)
		}
	}
}

func TestHbaSocketRules(t *testing.T) {
	for _, preset := range []string{"open", "private", "own"} {
		c := hbaContent(preset, "postgres", "maint", []string{"host all all 10.0.0.0/8 scram-sha-256"}, true, nil)
		lines := strings.Split(strings.TrimSpace(c), "\n")
		var local []string
		for _, l := range lines {
			if strings.HasPrefix(l, "local ") {
				local = append(local, l)
			}
		}
		general := "local all all scram-sha-256"
		if preset == "own" {
			general = "local sameuser all scram-sha-256"
		}
		want := []string{"local all postgres peer", "local replication postgres peer", "local maint ingrest_pooler scram-sha-256", "local all ingrest_pooler reject", general}
		if !slices.Equal(local, want) {
			t.Fatalf("%s: local rules %q, want %q", preset, local, want)
		}
		if !strings.HasSuffix(c, general+"\n") {
			t.Fatalf("%s: the general socket rule must come last\n%s", preset, c)
		}
		if !socketHba(c, "maint") {
			t.Fatalf("%s: panel preset not accepted for the socket", preset)
		}
		if socketHba(c, "other") {
			t.Fatalf("%s: rules for another maintenance database accepted", preset)
		}
	}
	old := "# ingrest preset: private\nlocal all all trust\nhost all all 127.0.0.1/32 trust\n" + poolerHba("maint")
	if socketHba(old, "maint") {
		t.Fatal("a file with local all all trust lets the pooler in as any role")
	}
	if socketHba("# ingrest preset: private\nlocal all all trust\nhost maint ingrest_pooler samenet scram-sha-256\nhost all ingrest_pooler all reject\n", "maint") {
		t.Fatal("rules of the previous panel version accepted")
	}
	if socketHba(strings.Replace(hbaContent("private", "postgres", "maint", nil, false, nil), "local all postgres peer", "local all postgres trust", 1), "maint") {
		t.Fatal("a local trust rule for the admin lets the pooler in as a superuser")
	}
	if socketHba(hbaContent("open", "postgres", "maint", []string{"local all app trust"}, false, nil), "maint") {
		t.Fatal("an extra local trust rule accepted")
	}
}

func TestHbaPoolerRules(t *testing.T) {
	for _, preset := range []string{"open", "private", "own"} {
		c := hbaContent(preset, "postgres", "maint", []string{"host all all 10.0.0.0/8 scram-sha-256"}, false, nil)
		allow := strings.Index(c, "host maint ingrest_pooler samenet scram-sha-256\n")
		reject := strings.Index(c, "host all ingrest_pooler all reject\n")
		extra := strings.Index(c, "host all all 10.0.0.0/8")
		general := strings.LastIndex(c, "scram-sha-256\n")
		if allow < 0 || reject < allow || extra < reject || general < reject {
			t.Fatalf("%s: pooler rules out of order\n%s", preset, c)
		}
	}
	if p, extra := parseHba(hbaContent("own", "postgres", "maint", nil, false, nil)); p != "own" || len(extra) != 0 {
		t.Fatalf("pooler rules leaked into extra: %q %v", p, extra)
	}
}

func TestPoolerLinksSequence(t *testing.T) {
	ctx := t.Context()
	s := newPitrService(t, t.TempDir())
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.deps.Box = box
	links := []PgLink{}
	s.deps.Links = func(context.Context, string) ([]PgLink, error) { return links, nil }
	now := store.Now()
	add := func(id, name, kind string) {
		sealed, err := box.Seal([]byte("adminpw"), "pg-instance:"+id)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.deps.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{ID: id, NodeID: store.LocalNode, Name: name, Kind: kind, Major: 18, Host: "127.0.0.1", Port: 5433, Username: "postgres", Password: sealed, Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	add("01900000-0000-7000-8000-000000000001", "main", KindManaged)
	add("01900000-0000-7000-8000-000000000002", "far", KindExternal)
	id := "01900000-0000-7000-8000-000000000001"
	direct := Conn{Host: "ingrest-pg-main", Port: 5432, Database: "shop", Role: "postgres", Password: "adminpw", SSLMode: "disable"}
	if env := direct.Env(); env["DB_HOST"] != "ingrest-pg-main" || env["DB_PORT"] != "5432" || env["DATABASE_DIRECT_URL"] != env["DATABASE_URL"] || env["PGHOST"] != "ingrest-pg-main" {
		t.Fatalf("direct: %v", env)
	}
	if err := s.PoolerReady(ctx, id); err == nil {
		t.Fatal("pooler ready while off")
	}
	if err := s.deps.Store.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: id, Port: 6432, Image: PoolerImage, Password: []byte("x"), Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.PoolerReady(ctx, id); err != nil {
		t.Fatal(err)
	}
	pooled := direct
	pooled.Pooler = PoolerName("main")
	env := pooled.Env()
	for k, want := range map[string]string{"DB_HOST": "ingrest-pgb-main", "DB_PORT": "6432", "PGHOST": "ingrest-pgb-main", "PGPORT": "6432", "DATABASE_URL": "postgres://postgres:adminpw@ingrest-pgb-main:6432/shop?sslmode=disable", "DATABASE_DIRECT_URL": "postgres://postgres:adminpw@ingrest-pg-main:5432/shop?sslmode=disable"} {
		if env[k] != want {
			t.Errorf("pooled %s = %q, want %q", k, env[k], want)
		}
	}
	if err := s.deps.Store.Q.DeletePgPooler(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.PoolerReady(ctx, id); err == nil || !strings.Contains(err.Error(), "connect directly") {
		t.Fatalf("pooler ready after it went off: %v", err)
	}
	if err := s.PoolerReady(ctx, "01900000-0000-7000-8000-000000000002"); err == nil {
		t.Fatal("pooler ready on an external server")
	}
}

func TestPoolerDriftAndQuietSequence(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	board := drift.New()
	r.svc.deps.Drift = board
	row, err := r.svc.row(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	state := func(step string) string {
		t.Helper()
		keys := map[string]bool{}
		pr := &probe{s: r.svc, r: row}
		r.svc.checkPooler(ctx, row, keys, nil, pr)
		pr.close()
		for _, it := range board.List() {
			if it.Key == "pg.pooler.pg1" {
				if !keys[it.Key] {
					t.Fatalf("%s: drift item without its key", step)
				}
				return it.Code
			}
		}
		return ""
	}
	if got := state("pooler off"); got != "" {
		t.Fatalf("pooler off reported %q", got)
	}
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 1, Image: PoolerImage, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if got := state("container missing"); got != "pg_pooler_down" {
		t.Fatalf("missing pooler: %q", got)
	}
	r.docker.mu.Lock()
	r.docker.boxes[PoolerName("x")] = &fakeBox{name: PoolerName("x"), image: PoolerImage, running: true}
	r.docker.mu.Unlock()
	if got := state("running"); got != "" {
		t.Fatalf("running pooler still reported %q", got)
	}
	r.docker.mu.Lock()
	r.docker.boxes[PoolerName("x")].restarting = true
	r.docker.mu.Unlock()
	if got := state("restarting"); got != "pg_pooler_crashing" {
		t.Fatalf("restarting pooler: %q", got)
	}
	r.docker.mu.Lock()
	r.docker.boxes[PoolerName("x")].restarting = false
	r.docker.boxes[PoolerName("x")].restarts = 3
	r.docker.mu.Unlock()
	if got := state("running after restarts, console silent"); got != "pg_pooler_crashing" {
		t.Fatalf("looping pooler: %q", got)
	}
	r.docker.mu.Lock()
	r.docker.boxes[PoolerName("x")].restarts = 0
	r.docker.boxes[PoolerName("x")].running = false
	r.docker.mu.Unlock()
	if got := state("stopped"); got != "pg_pooler_down" {
		t.Fatalf("stopped pooler: %q", got)
	}
	r.svc.runner = nil
	r.docker.mu.Lock()
	r.docker.boxes[ContainerName("x")].running = false
	r.docker.mu.Unlock()
	if err := r.svc.checkDrift(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(board.List(), func(it drift.Item) bool { return it.Key == "pg.pooler.pg1" }) {
		t.Fatal("a drift pass with the server down dropped the pooler item")
	}
	r.docker.mu.Lock()
	r.docker.boxes[ContainerName("x")].running = true
	r.docker.mu.Unlock()

	resume, err := r.svc.quietDB(ctx, row, "shop", false)
	if err != nil || resume == nil {
		t.Fatalf("an unreachable pooler must not block a clone: %v", err)
	}
	resume()
	if resume, err := r.svc.quietDB(ctx, row, `we"ird`, true); err != nil || resume == nil {
		t.Fatalf("names the admin console cannot take are skipped: %v", err)
	}
	var logged []string
	done := r.svc.holdPooler(ctx, logFunc(func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }), row)
	done(false)
	if len(logged) == 0 || !strings.Contains(logged[0], "not paused") {
		t.Fatalf("hold without an answering pooler: %q", logged)
	}

	if err := r.st.Q.DeletePgPooler(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	if got := state("turned off"); got != "" {
		t.Fatalf("pooler off keeps drift %q", got)
	}
	logged = nil
	r.svc.holdPooler(ctx, logFunc(func(f string, a ...any) { logged = append(logged, f) }), row)(true)
	if len(logged) != 0 {
		t.Fatalf("hold with the pooler off logged %q", logged)
	}
}

type logFunc func(string, ...any)

func (f logFunc) Logf(format string, a ...any) { f(format, a...) }
func (f logFunc) Write(p []byte) (int, error)  { return len(p), nil }

func TestPoolerFirstApplyFailure(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	insert := func() {
		t.Helper()
		sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
		if err != nil {
			t.Fatal(err)
		}
		now := store.Now()
		if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 1, Image: PoolerImage, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	quiet := logFunc(func(string, ...any) {})
	exists := func() bool {
		_, err := r.svc.poolerRow(ctx, "pg1")
		return err == nil
	}

	insert()
	if err := r.svc.RunPooler(ctx, quiet, PoolerParams{ID: "pg1", Action: poolerApply}); err == nil {
		t.Fatal("apply without a reachable server must fail")
	}
	if !exists() {
		t.Fatal("a failed repair of a working pooler must keep its settings")
	}
	if err := r.st.Q.DeletePgPooler(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}

	insert()
	if err := r.svc.RunPooler(ctx, quiet, PoolerParams{ID: "pg1", Action: poolerApply, First: true}); err == nil {
		t.Fatal("apply without a reachable server must fail")
	}
	if exists() {
		t.Fatal("a failed first start must leave the pooler off")
	}
	if _, err := os.Stat(r.svc.poolerDir("pg1")); !os.IsNotExist(err) {
		t.Fatalf("pooler files stay after a failed first start: %v", err)
	}
}

func TestPoolModeAcrossEdits(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	row, err := r.svc.row(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	check := func(step string, want map[string]string) {
		t.Helper()
		for database, mode := range want {
			if got := r.svc.poolMode(ctx, row, database); got != mode {
				t.Fatalf("%s: %s is %q, want %q", step, database, got, mode)
			}
		}
		resume, err := r.svc.holdDB(ctx, nopLog{}, row, "app")
		if err != nil || resume == nil {
			t.Fatalf("%s: an unreachable pooler must not block the swap: %v", step, err)
		}
		resume()
	}
	check("off", map[string]string{"app": "", "shop": ""})
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 1, Image: PoolerImage, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	check("defaults", map[string]string{"app": "transaction", "shop": "transaction"})
	if got := r.svc.poolerAddrs(ctx, row); len(got) != 0 {
		t.Fatalf("no pooler container, addresses %v", got)
	}
	r.docker.mu.Lock()
	r.docker.boxes[PoolerName("x")] = &fakeBox{name: PoolerName("x"), running: true, ip: "172.18.0.9"}
	r.docker.mu.Unlock()
	if got := r.svc.poolerAddrs(ctx, row); len(got) != 1 || !got["172.18.0.9"] {
		t.Fatalf("pooler addresses %v", got)
	}
	set := func(step, settings string, want map[string]string) {
		t.Helper()
		if err := r.st.Q.UpdatePgPooler(ctx, db.UpdatePgPoolerParams{InstanceID: "pg1", Port: 1, Image: PoolerImage, Settings: settings, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		check(step, want)
	}
	set("session default", `{"pool_mode":"session"}`, map[string]string{"app": "session", "shop": "session"})
	set("app in transaction", `{"pool_mode":"session","databases":[{"name":"app","pool_mode":"transaction"}]}`, map[string]string{"app": "transaction", "shop": "session"})
	set("default back to transaction, app in session", `{"databases":[{"name":"app","pool_mode":"session"}]}`, map[string]string{"app": "session", "shop": "transaction"})
	set("override removed", `{"pool_mode":"transaction"}`, map[string]string{"app": "transaction", "shop": "transaction"})
	if err := r.st.Q.DeletePgPooler(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	check("turned off", map[string]string{"app": "", "shop": ""})
	if got := r.svc.poolerAddrs(ctx, row); len(got) != 0 {
		t.Fatalf("pooler off still marks sessions: %v", got)
	}
}

func TestPoolerStatsRow(t *testing.T) {
	name, v, ok := statsRow(map[string]string{"database": "app", "avg_xact_count": "12", "avg_query_count": "36", "avg_wait_time": "2500"})
	if !ok || name != "app" || v != [3]float64{12, 36, 2.5} {
		t.Fatalf("%s %v %v", name, v, ok)
	}
	for _, db := range []string{"pgbouncer", `we"ird`, ""} {
		if _, _, ok := statsRow(map[string]string{"database": db, "avg_xact_count": "1"}); ok {
			t.Fatalf("%q must be skipped", db)
		}
	}
	if _, v, _ := statsRow(map[string]string{"database": "app", "avg_xact_count": "{0x1 0 true}"}); v != [3]float64{} {
		t.Fatalf("a value that is not a number counts as zero: %v", v)
	}
}

func TestPoolerRecreateSequence(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 6440, Image: PoolerImage, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	p, err := r.svc.poolerRow(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.svc.row(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	box := func() *fakeBox {
		r.docker.mu.Lock()
		defer r.docker.mu.Unlock()
		return r.docker.boxes[PoolerName("x")]
	}
	upgrade := func(step string, want bool) {
		t.Helper()
		view, err := r.svc.Pooler(ctx, "pg1")
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if view.Upgrade != want {
			t.Fatalf("%s: upgrade %v, want %v", step, view.Upgrade, want)
		}
	}
	for _, spec := range []string{"", "old"} {
		r.docker.mu.Lock()
		r.docker.boxes[PoolerName("x")] = &fakeBox{name: PoolerName("x"), image: PoolerImage, running: true, labels: map[string]string{labelPoolerSpec: spec}}
		r.docker.mu.Unlock()
		upgrade("container of spec "+spec, true)
		r.svc.checkPooler(ctx, row, map[string]bool{}, nil, &probe{s: r.svc, r: row})
		if box().created {
			t.Fatalf("spec %q: the drift pass recreated a working pooler", spec)
		}
	}
	old := box()
	cli, err := r.svc.client(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	if err := stopPooler(ctx, cli, PoolerName("x")); err != nil {
		t.Fatal(err)
	}
	if old.stoppedWith != poolerStopSignal {
		t.Fatalf("an older pooler stopped with %q: SIGTERM waits for every client to leave", old.stoppedWith)
	}
	if err := r.svc.startPooler(ctx, cli, row, p, poolerSpec(p), nopLog{}); err != nil {
		t.Fatal(err)
	}
	b := box()
	if b.stopSignal != poolerStopSignal {
		t.Fatalf("new pooler stop signal %q", b.stopSignal)
	}
	if len(b.mounts) != 2 || b.mounts[0].Target != "/etc/pgbouncer" || !b.mounts[0].ReadOnly ||
		b.mounts[1].Source != r.svc.socketDir("pg1") || b.mounts[1].Target != poolerPGSocket || !b.mounts[1].ReadOnly {
		t.Fatalf("pooler mounts %+v", b.mounts)
	}
	server := func() *engine.ContainerState {
		t.Helper()
		st, err := r.svc.containerState(ctx, row)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if r.svc.socketMounted(row, server()) {
		t.Fatal("a server container without the socket mount reported one")
	}
	r.docker.mu.Lock()
	delete(r.docker.boxes, ContainerName("x"))
	r.docker.mu.Unlock()
	if err := r.svc.startContainer(ctx, cli, row, nopLog{}); err != nil {
		t.Fatal(err)
	}
	if !r.svc.socketMounted(row, server()) {
		t.Fatal("a new server container has no socket mount")
	}
	r.docker.inject("container_inspect")
	if _, err := r.svc.containerState(ctx, row); err == nil {
		t.Fatal("a failed inspect read as a state, so a sync would switch the pooler to TCP")
	}
	r.docker.inject()
	if st, err := r.svc.containerState(ctx, db.PgInstance{ID: "pg9", Name: "gone"}); err != nil || st != nil || r.svc.socketMounted(row, st) {
		t.Fatalf("a missing server container: %v %v", st, err)
	}
	if st, err := os.Stat(r.svc.socketDir("pg1")); err != nil || st.Mode().Perm() != 0o750 {
		t.Fatalf("socket dir %v %v", st, err)
	}
	upgrade("recreated", false)
	if err := r.st.Q.UpdatePgPooler(ctx, db.UpdatePgPoolerParams{InstanceID: "pg1", Port: 6441, Image: PoolerImage, Settings: "{}", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	upgrade("host port changed", true)
}

func TestDriftTickCost(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	r.svc.deps.Drift = drift.New()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var dials atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			go refuseStartup(c)
		}
	}()
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_instances SET port = ? WHERE id = 'pg1'", ln.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	tick := func(step string) {
		t.Helper()
		dials.Store(0)
		r.docker.mu.Lock()
		r.docker.inspects = map[string]int{}
		r.docker.mu.Unlock()
		if err := r.svc.checkDrift(ctx); err != nil {
			t.Fatal(err)
		}
		r.docker.mu.Lock()
		server := r.docker.inspects[ContainerName("x")]
		r.docker.mu.Unlock()
		if n := dials.Load(); n != 1 {
			t.Fatalf("%s: %d server connections in one tick, want 1", step, n)
		}
		if server != 1 {
			t.Fatalf("%s: %d inspects of the server container in one tick, want 1", step, server)
		}
	}
	tick("plain instance")
	tick("plain instance again")
	if err := r.st.Q.UpsertPgPitr(ctx, db.UpsertPgPitrParams{InstanceID: "pg1", StorageID: "s1", Key: []byte{}, Enabled: 1, Schedule: "@daily", KeepFull: 7, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	tick("with PITR")
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 6440, Image: PoolerImage, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	p, err := r.svc.poolerRow(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	r.docker.mu.Lock()
	r.docker.boxes[PoolerName("x")] = &fakeBox{name: PoolerName("x"), image: PoolerImage, running: true, labels: map[string]string{labelPoolerSpec: poolerSpec(p)}}
	r.docker.mu.Unlock()
	tick("with PITR and a current pooler")
	r.docker.mu.Lock()
	r.docker.boxes[ContainerName("x")].restarts = 3
	r.docker.mu.Unlock()
	tick("server restarted recently")
}

func refuseStartup(c net.Conn) {
	defer c.Close()
	var size [4]byte
	if _, err := io.ReadFull(c, size[:]); err != nil {
		return
	}
	if _, err := io.CopyN(io.Discard, c, int64(binary.BigEndian.Uint32(size[:]))-4); err != nil {
		return
	}
	body := "SFATAL\x00CXX000\x00Mrefused by the test\x00\x00"
	msg := append([]byte{'E'}, binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))...)
	_, _ = c.Write(append(msg, body...))
}

type fakeConsole struct {
	port    int
	fail    atomic.Bool
	reloads atomic.Int32
}

func newFakeConsole(t *testing.T) *fakeConsole {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	c := &fakeConsole{port: ln.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go c.serve(nc)
		}
	}()
	return c
}

func (c *fakeConsole) serve(nc net.Conn) {
	defer nc.Close()
	be := pgproto3.NewBackend(nc, nc)
	if _, err := be.ReceiveStartupMessage(); err != nil {
		return
	}
	be.Send(&pgproto3.AuthenticationOk{})
	be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if be.Flush() != nil {
		return
	}
	for {
		msg, err := be.Receive()
		if err != nil {
			return
		}
		q, ok := msg.(*pgproto3.Query)
		if !ok {
			return
		}
		cmd, _, _ := strings.Cut(q.String, " ")
		if cmd == "RELOAD" {
			c.reloads.Add(1)
		}
		if c.fail.Load() {
			be.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "XX000", Message: "injected " + cmd + " failure"})
		} else {
			be.Send(&pgproto3.CommandComplete{CommandTag: []byte(cmd)})
		}
		be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		if be.Flush() != nil {
			return
		}
	}
}

func TestPoolerReloadRetrySequence(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	console := newFakeConsole(t)
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: int64(console.port), Image: PoolerImage, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	row, err := r.svc.row(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.svc.poolerRow(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	step := func(name string, set PgPoolerSettings, fail, wantErr bool, wantReloads int32) {
		t.Helper()
		console.fail.Store(fail)
		err := r.svc.pushPoolerConf(ctx, row, p, set, false)
		if (err != nil) != wantErr {
			t.Fatalf("%s: err %v, want error %v", name, err, wantErr)
		}
		if n := console.reloads.Load(); n != wantReloads {
			t.Fatalf("%s: %d RELOADs, want %d", name, n, wantReloads)
		}
		raw, err := os.ReadFile(filepath.Join(r.svc.poolerDir("pg1"), "pgbouncer.ini"))
		if err != nil || string(raw) != poolerIni(row, set, false) {
			t.Fatalf("%s: pgbouncer.ini does not hold the wanted settings: %v", name, err)
		}
	}
	a := defaultsOf(PgPoolerSettings{}, 50)
	b := a
	b.MaxClientConn++
	c := b
	c.DefaultPoolSize++

	step("first write, RELOAD fails", a, true, true, 1)
	step("next tick reloads the written file", a, false, false, 2)
	step("loaded config is left alone", a, false, false, 2)
	step("change, RELOAD fails", b, true, true, 3)
	step("RELOAD fails again", b, true, true, 4)
	step("RELOAD recovers", b, false, false, 5)
	step("loaded again", b, false, false, 5)
	if err := r.svc.writePoolerFiles(row, c, "poolpw", false); err != nil {
		t.Fatal(err)
	}
	step("files written by an apply that failed later", c, false, false, 6)
	step("loaded after the apply", c, false, false, 6)
}

func TestPoolerFailedUpgradeRestoresRow(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	old := "ghcr.io/cloudnative-pg/pgbouncer:1.25.0-202601010000-trixie@sha256:" + strings.Repeat("a", 64)
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 6440, Image: old, Password: sealed, Settings: `{"pool_mode":"session"}`, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	log := logFunc(func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
	row := func(step string) db.PgPooler {
		t.Helper()
		p, err := r.svc.poolerRow(ctx, "pg1")
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if p.Port != 6440 || p.Settings != `{"pool_mode":"session"}` {
			t.Fatalf("%s: port %d settings %s changed", step, p.Port, p.Settings)
		}
		return p
	}
	for _, step := range []string{"first attempt", "retry"} {
		lines = nil
		if _, err := r.svc.storePooler(ctx, "pg1", []byte(`{"pool_mode":"session"}`)); err != nil {
			t.Fatal(err)
		}
		if p := row(step + " stored"); p.Image != CurrentPooler() {
			t.Fatalf("%s: stored image %s", step, p.Image)
		}
		if err := r.svc.RunPooler(ctx, log, PoolerParams{ID: "pg1", Action: poolerApply, Previous: old}); err == nil {
			t.Fatalf("%s: apply without a reachable server must fail", step)
		}
		if p := row(step + " failed"); p.Image != old {
			t.Fatalf("%s: failed upgrade left image %s, want %s", step, p.Image, old)
		}
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "Returning the pooler to 1.25.0") }) {
			t.Fatalf("%s: no restore in the log: %v", step, lines)
		}
	}
	if err := r.svc.RunPooler(ctx, log, PoolerParams{ID: "pg1", Action: poolerApply, Previous: old}); err == nil {
		t.Fatal("a repair at the previous image must fail without a server")
	}
	if p := row("repair"); p.Image != old {
		t.Fatalf("repair moved the image to %s", p.Image)
	}
}

type historySpy struct {
	mu  sync.Mutex
	got []updlog.UpdateEntry
}

func (h *historySpy) Record(_ context.Context, e updlog.UpdateEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, e)
}

func (h *historySpy) entries() []updlog.UpdateEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.got)
}

func TestPoolerUpgradeJobSequence(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	spy := &historySpy{}
	r.svc.deps.History = spy
	runner := jobs.NewRunner(r.st, events.NewBroker(), 1)
	runner.Register(jobs.Kind{Name: JobPooler, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, r.svc.runPoolerJob(ctx, run)
	}})
	hold := make(chan struct{})
	runner.Register(jobs.Kind{Name: "test.hold", Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		<-hold
		return nil, nil
	}})
	r.svc.runner = runner
	rctx, cancel := context.WithCancel(ctx)
	if err := runner.Start(rctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})
	old := "ghcr.io/cloudnative-pg/pgbouncer:1.25.0-202601010000-trixie@sha256:" + strings.Repeat("a", 64)
	sealed, err := r.box.Seal([]byte("poolpw"), "pg-pooler:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := r.st.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: "pg1", Port: 6440, Image: old, Password: sealed, Settings: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	wait := func(id string) *jobs.Job {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			j, err := runner.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if j.Done() {
				return j
			}
			if time.Now().After(deadline) {
				t.Fatalf("job %s still %s", id, j.Status)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	held, err := runner.Submit(ctx, jobs.Spec{Kind: "test.hold", Target: "x", LockKey: "pg:pg1"})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !runner.Held("pg:pg1"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the holding job did not start")
		}
	}
	if id, err := r.svc.SubmitPoolerUpgrade(ctx, "pg1", "updates"); !errors.Is(err, ErrJobActive) || id != "" {
		t.Fatalf("submitted while another job holds the instance: %q %v", id, err)
	}
	if p, _ := r.svc.poolerRow(ctx, "pg1"); p.Image != old {
		t.Fatalf("a refused upgrade moved the image to %s", p.Image)
	}
	close(hold)
	wait(held.ID)
	for i, step := range []string{"window upgrade", "retry"} {
		id, err := r.svc.SubmitPoolerUpgrade(ctx, "pg1", "updates")
		if err != nil || id == "" {
			t.Fatalf("%s: submit %q %v", step, id, err)
		}
		if j := wait(id); j.Status != jobs.StatusFailed {
			t.Fatalf("%s: job %s without a reachable server", step, j.Status)
		}
		p, err := r.svc.poolerRow(ctx, "pg1")
		if err != nil || p.Image != old {
			t.Fatalf("%s: row image %s %v, want %s", step, p.Image, err, old)
		}
		got := spy.entries()
		if len(got) != i+1 {
			t.Fatalf("%s: history %+v", step, got)
		}
		e := got[i]
		if e.Result != updlog.ResultFail || e.From != "1.25.0 · aaaaaaaa" || e.To != ImageLabel(CurrentPooler()) || e.Actor != "updates" || e.JobID != id {
			t.Fatalf("%s: history entry %+v", step, e)
		}
	}
	repair, err := runner.Submit(ctx, jobs.Spec{Kind: JobPooler, Target: "x", LockKey: "pg:pg1", Actor: "system", Params: PoolerParams{ID: "pg1", Action: poolerApply}})
	if err != nil {
		t.Fatal(err)
	}
	if j := wait(repair.ID); j.Status != jobs.StatusFailed {
		t.Fatalf("repair without a server: %s", j.Status)
	}
	if got := spy.entries(); len(got) != 2 {
		t.Fatalf("a failed repair apply holds the pending upgrade: %+v", got[2:])
	}
	var seen []string
	r.docker.onCall = func(_, _ string) {
		if p, err := r.svc.poolerRow(context.WithoutCancel(ctx), "pg1"); err == nil {
			seen = append(seen, p.Image)
		}
	}
	_ = r.svc.RunPooler(ctx, logFunc(func(string, ...any) {}), PoolerParams{ID: "pg1", Action: poolerApply, Image: CurrentPooler()})
	r.docker.onCall = nil
	if len(seen) == 0 || slices.ContainsFunc(seen, func(img string) bool { return img != old }) {
		t.Fatalf("the row names the new image before the pooler switched: %v", seen)
	}
	if err := r.svc.setPoolerImage(ctx, "pg1", CurrentPooler()); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunPooler(ctx, logFunc(func(string, ...any) {}), PoolerParams{ID: "pg1", Action: poolerApply, Image: CurrentPooler()}); err != nil {
		t.Fatalf("a queued upgrade of a current pooler restarts it: %v", err)
	}
	if id, err := r.svc.SubmitPoolerUpgrade(ctx, "pg1", "updates"); err != nil || id != "" {
		t.Fatalf("current pooler submitted %q %v", id, err)
	}
}
