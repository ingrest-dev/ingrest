package panel

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
)

type colInfo struct {
	name, typ string
	notNull   bool
	hasDef    bool
	pk        int
}

func columnsOf(d carryDB, table string) []colInfo {
	d.t.Helper()
	rows, err := d.st.DB.QueryContext(d.t.Context(), "SELECT name, type, \"notnull\", dflt_value IS NOT NULL, pk FROM pragma_table_info(?)", table)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []colInfo
	for rows.Next() {
		var c colInfo
		if err := rows.Scan(&c.name, &c.typ, &c.notNull, &c.hasDef, &c.pk); err != nil {
			d.t.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		d.t.Fatal(err)
	}
	return out
}

func parentsOf(d carryDB, table string) map[string]string {
	d.t.Helper()
	rows, err := d.st.DB.QueryContext(d.t.Context(), "SELECT \"from\", \"table\" FROM pragma_foreign_key_list(?)", table)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var from, parent string
		if err := rows.Scan(&from, &parent); err != nil {
			d.t.Fatal(err)
		}
		out[from] = parent
	}
	if err := rows.Err(); err != nil {
		d.t.Fatal(err)
	}
	return out
}

func valueFor(c colInfo, v string) any {
	switch strings.ToUpper(c.typ) {
	case "BLOB":
		return []byte(v)
	case "INTEGER", "REAL":
		return len(v)
	case "DATETIME":
		return store.Now()
	}
	return v
}

func seedRow(d carryDB, table, id string, seeded map[string]bool) {
	d.t.Helper()
	if seeded[table] {
		return
	}
	seeded[table] = true
	parents := parentsOf(d, table)
	var names []string
	var args []any
	for _, c := range columnsOf(d, table) {
		switch {
		case parents[c.name] != "":
			seedRow(d, parents[c.name], id, seeded)
			names, args = append(names, `"`+c.name+`"`), append(args, id)
		case c.pk > 0:
			names, args = append(names, `"`+c.name+`"`), append(args, id)
		case slices.Contains(liveColumns[table], c.name):
			names, args = append(names, `"`+c.name+`"`), append(args, valueFor(c, "old-"+c.name))
		case c.notNull && !c.hasDef:
			names, args = append(names, `"`+c.name+`"`), append(args, valueFor(c, table+"-"+c.name))
		}
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
	d.exec(fmt.Sprintf(`INSERT INTO "%s" (%s) VALUES (%s)`, table, strings.Join(names, ", "), marks), args...)
}

func firstKey(d carryDB, table string) string {
	for _, c := range columnsOf(d, table) {
		if c.pk == 1 {
			return c.name
		}
	}
	return "rowid"
}

func carried(d carryDB, table string) []colInfo {
	parents := parentsOf(d, table)
	return slices.DeleteFunc(columnsOf(d, table), func(c colInfo) bool {
		return !slices.Contains(liveColumns[table], c.name) || strings.ToUpper(c.typ) == "DATETIME" || parents[c.name] != ""
	})
}

func TestRollbackCarriesLiveSecrets(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	data := t.TempDir()
	database := filepath.Join(data, "ingrest.db")
	live := openCarry(t, database)
	seedCarry(live)
	seeded := map[string]bool{}
	tables := slices.Sorted(maps.Keys(liveColumns))
	for _, table := range tables {
		seedRow(live, table, "k1", seeded)
	}
	live.exec("INSERT INTO agent_controllers (id, name, fingerprint, created_at) VALUES ('ac1', 'old', 'fp-old', ?)", store.Now())
	live.setting("backups.safety_password", "sealed-old")
	live.setting("ai", map[string]any{"v": "snapshot"})
	live.setting("apps.github_app", "sealed-app-old")
	live.exec("INSERT INTO pg_secrets (instance_id, role, password, rotated_at) VALUES ('k1', 'r2', 'old-r2', ?)", store.Now())
	pgRow := "INSERT INTO pg_instances (id, node_id, name, kind, host, port, username, password, created_at, updated_at) VALUES (?, 'k1', ?, 'managed', 'h', 1, 'u', x'00', ?, ?)"
	live.exec(pgRow, "k3", "gone-after", store.Now(), store.Now())
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Database: true}, map[string]string{bin: "new"})
	if err := live.st.Backup(t.Context(), filepath.Join(PreviousPath(data), "ingrest.db")); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		for _, c := range carried(live, table) {
			{
				live.exec(fmt.Sprintf(`UPDATE "%s" SET "%s" = ? WHERE "%s" = 'k1'`, table, c.name, firstKey(live, table)), valueFor(c, "new-"+c.name))
			}
		}
	}
	live.exec("UPDATE pg_secrets SET rotated_at = '2030-01-01T00:00:00Z'")
	live.exec("UPDATE pg_secrets SET password = 'new-r2' WHERE role = 'r2'")
	live.exec("UPDATE pg_instances SET name = 'renamed-after' WHERE id = 'k1'")
	live.exec("INSERT INTO nodes (id, name, created_at, fingerprint) VALUES ('n2', 'joined-after', ?, 'fp-n2')", store.Now())
	live.exec("DELETE FROM agent_controllers")
	live.exec("INSERT INTO agent_controllers (id, name, fingerprint, created_at) VALUES ('ac2', 'new', 'fp-new', ?)", store.Now())
	live.setting("backups.safety_password", "sealed-new")
	live.exec("DELETE FROM pg_instances WHERE id = 'k3'")
	live.exec(pgRow, "k2", "made-after", store.Now(), store.Now())
	live.exec("DELETE FROM settings WHERE key = 'ai'")
	live.setting("apps.github_app", "sealed-app-new")
	live.exec("INSERT INTO app_keys (id, node_id, public_key, private_key, created_at) VALUES ('k9', 'k1', x'01', x'02', ?)", store.Now())
	live.exec("UPDATE apps SET key_id = 'k9' WHERE id = 'k1'")
	if err := live.st.Close(); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := RollbackFiles(t.Context(), bin, data, database, DBSnapshot, "test", &log); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "warning") {
		t.Fatalf("carry over failed:\n%s", log.String())
	}
	for _, want := range []string{
		"after the rollback: created after the update and missing from the restored database, while what they run keeps running: PostgreSQL instance made-after;",
		"removed after the update and listed again: PostgreSQL instance gone-after\n",
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("rollback log lacks %q:\n%s", want, log.String())
		}
	}
	if raw, err := os.ReadFile(filepath.Join(data, "updates", pendingFile)); err != nil || !strings.Contains(string(raw), "PostgreSQL instance made-after") {
		t.Errorf("update history lacks the report: %v %s", err, raw)
	}
	if strings.Contains(log.String(), "joined-after") {
		t.Errorf("a carried node reported as lost:\n%s", log.String())
	}
	got := openCarry(t, database)
	defer got.st.Close()
	for _, table := range tables {
		for _, c := range carried(got, table) {
			want := fmt.Sprint(valueFor(c, "new-"+c.name))
			if b, ok := valueFor(c, "new-"+c.name).([]byte); ok {
				want = string(b)
			}
			if v := got.str(fmt.Sprintf(`SELECT CAST("%s" AS TEXT) FROM "%s" WHERE "%s" = 'k1'`, c.name, table, firstKey(got, table))); v != want {
				t.Errorf("%s.%s = %q, want the live %q", table, c.name, v, want)
			}
		}
	}
	checks := []struct{ name, query, want string }{
		{"role rotation time", "SELECT group_concat(DISTINCT rotated_at) FROM pg_secrets", "2030-01-01T00:00:00Z"},
		{"each role its own password", "SELECT group_concat(role || '=' || CAST(password AS TEXT), ',') FROM (SELECT * FROM pg_secrets ORDER BY role)", "k1=new-password,r2=new-r2"},
		{"other columns from the snapshot", "SELECT name FROM pg_instances WHERE id = 'k1'", "pg_instances-name"},
		{"node joined after the update", "SELECT fingerprint FROM nodes WHERE id = 'n2'", "fp-n2"},
		{"controllers from the live database", "SELECT group_concat(id) FROM agent_controllers", "ac2"},
		{"safety password", "SELECT value FROM settings WHERE key = 'backups.safety_password'", `"sealed-new"`},
		{"deploy key made after the update", "SELECT key_id FROM apps WHERE id = 'k1'", "k9"},
		{"key setting removed after the update", "SELECT count(*) FROM settings WHERE key = 'ai'", "0"},
		{"github app from the live database", "SELECT value FROM settings WHERE key = 'apps.github_app'", `"sealed-app-new"`},
	}
	for _, c := range checks {
		if v := got.str(c.query); v != c.want {
			t.Errorf("%s: got %q, want %q", c.name, v, c.want)
		}
	}
}

var snapshotBlobs = map[string]string{
	"apps.env":                   "configuration: comes back with the snapshot",
	"cron_jobs.env":              "configuration: comes back with the snapshot",
	"processes.env":              "configuration: comes back with the snapshot",
	"container_swaps.secrets":    "swap recovery state of the snapshot",
	"idempotency_keys.body":      "cached replies",
	"mcp_plans.args":             "pending plans",
	"mcp_plans.preview":          "pending plans",
	"site_visitors.sketch":       "statistics",
	"stack_version_files.sealed": "immutable version history",
}

func TestEverySealedColumnIsClassified(t *testing.T) {
	d := openCarry(t, filepath.Join(t.TempDir(), "db"))
	defer d.st.Close()
	rows, err := d.st.DB.QueryContext(t.Context(), "SELECT m.name, c.name FROM sqlite_master AS m, pragma_table_info(m.name) AS c WHERE m.type = 'table' AND upper(c.type) = 'BLOB'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(liveTables, table) || slices.Contains(revokeTables, table) || slices.Contains(liveRows, table) || slices.Contains(liveColumns[table], col) || snapshotBlobs[table+"."+col] != "" {
			continue
		}
		t.Errorf("%s.%s: carry it over on a rollback (liveColumns) or say why the snapshot keeps it (snapshotBlobs)", table, col)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCarryOverReportsLostObjectsWhenItFails(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	seedCarry(live)
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.exec("INSERT INTO pg_instances (id, node_id, name, kind, host, port, username, password, created_at, updated_at) VALUES ('p1', 'local', 'made-after', 'managed', 'h', 1, 'u', x'00', ?, ?)", store.Now(), store.Now())
	snap := openCarry(t, snapPath)
	snap.exec("CREATE TRIGGER carry_fails BEFORE INSERT ON admin BEGIN SELECT RAISE(ABORT, 'carry fails'); END")
	if err := snap.st.Close(); err != nil {
		t.Fatal(err)
	}
	note, err := carryOver(t.Context(), snapPath, livePath)
	if err == nil {
		t.Fatal("the trigger must fail the carry over")
	}
	if !strings.Contains(note, "PostgreSQL instance made-after") {
		t.Fatalf("a failed carry over must still report lost objects: %q", note)
	}
}

func TestCarryOverSkipsRowsWhoseParentsStayBehind(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	seedCarry(live)
	now := store.Now()
	live.exec("INSERT INTO nodes (id, name, created_at) VALUES ('n1', 'web', ?)", now)
	live.exec("INSERT INTO app_keys (id, node_id, public_key, private_key, created_at) VALUES ('k1', 'local', 'pub1', x'01', ?)", now)
	live.exec("INSERT INTO apps (id, node_id, name, spec, key_id, webhook_secret, created_at, updated_at) VALUES ('a1', 'local', 'shop', '{}', 'k1', x'00', ?, ?)", now, now)
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.exec("DELETE FROM nodes WHERE id = 'n1'")
	live.exec("INSERT INTO nodes (id, name, created_at) VALUES ('n2', 'web', ?)", now)
	live.exec("INSERT INTO app_keys (id, node_id, public_key, private_key, created_at) VALUES ('k2', 'n2', 'pub2', x'02', ?)", now)
	live.exec("UPDATE apps SET key_id = 'k2' WHERE id = 'a1'")
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatalf("a node re-joined under the same name must not fail the carry over: %v", err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	var nodes, keys int
	var key string
	if err := snap.st.DB.QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM nodes WHERE name = 'web'), (SELECT count(*) FROM app_keys WHERE id = 'k2'), (SELECT key_id FROM apps WHERE id = 'a1')").Scan(&nodes, &keys, &key); err != nil {
		t.Fatal(err)
	}
	if nodes != 1 || keys != 0 || key != "k1" {
		t.Fatalf("nodes %d, orphan keys %d, app key %q", nodes, keys, key)
	}
}

func TestCarryOverMovesAFingerprintToTheReattachedNode(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	now := store.Now()
	live.exec("INSERT INTO nodes (id, name, created_at) VALUES ('n1', 'web', ?)", now)
	live.exec("INSERT INTO nodes (id, name, created_at, fingerprint) VALUES ('n2', 'db', ?, 'fp-a')", now)
	live.exec("INSERT INTO nodes (id, name, created_at, fingerprint) VALUES ('n4', 'old', ?, 'fp-b')", now)
	live.exec("INSERT INTO nodes (id, name, created_at, fingerprint) VALUES ('n6', 'cache', ?, 'fp-c')", now)
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.exec("UPDATE nodes SET fingerprint = '' WHERE id = 'n2'")
	live.exec("UPDATE nodes SET fingerprint = 'fp-a' WHERE id = 'n1'")
	live.exec("DELETE FROM nodes WHERE id = 'n4'")
	live.exec("INSERT INTO nodes (id, name, created_at, fingerprint) VALUES ('n5', 'new', ?, 'fp-b')", now)
	live.exec("DELETE FROM nodes WHERE id = 'n6'")
	live.exec("INSERT INTO nodes (id, name, created_at, fingerprint) VALUES ('n7', 'cache', ?, 'fp-c')", now)
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatalf("an agent reattached to another node must not fail the carry over: %v", err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	got := snap.str("SELECT group_concat(id || '=' || fingerprint, ',') FROM (SELECT * FROM nodes WHERE id != 'local' ORDER BY id)")
	if got != "n1=fp-a,n2=,n4=,n5=fp-b,n6=fp-c" {
		t.Fatalf("fingerprints %q", got)
	}
}

func TestCarryOverTakesTheLivePitrRow(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	now := store.Now()
	for _, id := range []string{"st1", "st2"} {
		live.exec("INSERT INTO backup_storages (id, node_id, name, kind, config, created_at, updated_at) VALUES (?, 'local', ?, 'local', '{}', ?, ?)", id, id, now, now)
	}
	for _, id := range []string{"i1", "i2"} {
		live.exec("INSERT INTO pg_instances (id, node_id, name, kind, host, port, username, password, created_at, updated_at) VALUES (?, 'local', ?, 'managed', 'h', 1, 'u', x'00', ?, ?)", id, id, now, now)
	}
	pitr := "INSERT INTO pg_pitr (instance_id, storage_id, enabled, schedule, keep_full, key, created_at, updated_at, applied_enabled, applied_storage) VALUES (?, ?, 1, '@daily', 7, ?, ?, ?, 1, ?)"
	live.exec(pitr, "i1", "st1", []byte("key-old"), now, now, "st1")
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.exec("DELETE FROM pg_pitr")
	live.exec(pitr, "i1", "st2", []byte("key-new"), now, now, "st2")
	live.exec(pitr, "i2", "st2", []byte("key-i2"), now, now, "st2")
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatal(err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	got := snap.str("SELECT group_concat(instance_id || ':' || storage_id || ':' || CAST(key AS TEXT) || ':' || applied_storage, ',') FROM (SELECT * FROM pg_pitr ORDER BY instance_id)")
	if got != "i1:st2:key-new:st2,i2:st2:key-i2:st2" {
		t.Fatalf("pitr rows %q: the archive key must stay with the storage that holds its chain", got)
	}
}

func TestCarryOverKeepsThePitrRowWhenItsStorageIsMissing(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	now := store.Now()
	storage := "INSERT INTO backup_storages (id, node_id, name, kind, config, created_at, updated_at) VALUES (?, 'local', ?, 'local', '{}', ?, ?)"
	live.exec(storage, "st1", "st1", now, now)
	live.exec("INSERT INTO pg_instances (id, node_id, name, kind, host, port, username, password, created_at, updated_at) VALUES ('i1', 'local', 'i1', 'managed', 'h', 1, 'u', x'00', ?, ?)", now, now)
	pitr := "INSERT INTO pg_pitr (instance_id, storage_id, enabled, schedule, keep_full, key, created_at, updated_at, applied_enabled, applied_storage) VALUES ('i1', ?, 1, '@daily', 7, ?, ?, ?, 1, ?)"
	live.exec(pitr, "st1", []byte("key-old"), now, now, "st1")
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.exec(storage, "st2", "st2", now, now)
	live.exec("DELETE FROM pg_pitr")
	live.exec(pitr, "st2", []byte("key-new"), now, now, "st2")
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatal(err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	got := snap.str("SELECT group_concat(instance_id || ':' || storage_id || ':' || CAST(key AS TEXT) || ':' || applied_storage, ',') FROM pg_pitr")
	if got != "i1:st1:key-old:st1" {
		t.Fatalf("pitr rows %q: a row whose storage is not in the restored database must keep its own", got)
	}
}

func TestCarryOverKeepsEveryTombstonedPitrKey(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	live.setting("postgres.pitr_tombstones", []map[string]any{{"id": "i1", "key": "a"}})
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.setting("postgres.pitr_tombstones", []map[string]any{{"id": "i1", "key": "a"}, {"id": "i2", "key": "b"}})
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatal(err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	if got := snap.str("SELECT value FROM settings WHERE key = 'postgres.pitr_tombstones'"); got != `[{"id":"i1","key":"a"},{"id":"i2","key":"b"}]` {
		t.Fatalf("tombstones %s", got)
	}
}

func TestCarryOverDedupsTombstonesWrittenInAnotherKeyOrder(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	live.exec(`INSERT INTO settings (key, value, updated_at) VALUES ('postgres.pitr_tombstones', '[{"key": "a", "id": "i1"}]', ?)`, store.Now())
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.setting("postgres.pitr_tombstones", []map[string]any{{"id": "i1", "key": "a"}})
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatal(err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	if got := snap.str("SELECT value FROM settings WHERE key = 'postgres.pitr_tombstones'"); got != `[{"id":"i1","key":"a"}]` {
		t.Fatalf("tombstones %s", got)
	}
}

func TestCarryOverGoesOnPastABrokenTombstoneList(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	defer live.st.Close()
	seedCarry(live)
	live.exec("INSERT INTO settings (key, value, updated_at) VALUES ('postgres.pitr_tombstones', '{broken', ?)", store.Now())
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	live.exec("UPDATE admin SET password_hash = 'new-hash'")
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatalf("a broken tombstone list stopped the carry over: %v", err)
	}
	snap := openCarry(t, snapPath)
	defer snap.st.Close()
	if v := snap.str("SELECT password_hash FROM admin"); v != "new-hash" {
		t.Fatalf("admin password %q", v)
	}
}
