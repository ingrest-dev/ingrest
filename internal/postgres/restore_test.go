package postgres

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func gz(t *testing.T, body []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDetectRejectsWhatPsqlCannotRead(t *testing.T) {
	tarHead := make([]byte, 512)
	copy(tarHead[257:], "ustar")
	sql := []byte("CREATE TABLE t (v int);\nCOPY t FROM stdin;\n1\n\\.\n")
	big := append(bytes.Repeat([]byte("INSERT INTO t VALUES (1);\n"), 50000), sql...)
	full := gz(t, big)
	cases := []struct {
		name string
		body []byte
		want string
		bad  string
	}{
		{name: "custom", body: []byte("PGDMP-rest"), want: "custom"},
		{name: "tar", body: tarHead, want: "tar"},
		{name: "plain", body: sql, want: "plain"},
		{name: "gzip", body: gz(t, sql), want: "gzip"},
		{name: "big gzip", body: full, want: "gzip"},
		{name: "cut gzip", body: full[:len(full)/2], bad: "damaged"},
		{name: "broken crc", body: append(slices.Clone(full[:len(full)-8]), 1, 2, 3, 4, 5, 6, 7, 8), bad: "damaged"},
		{name: "zip", body: []byte("PK\x03\x04aaaa"), bad: "zip"},
		{name: "zstd", body: []byte{0x28, 0xb5, 0x2f, 0xfd, 1, 2}, bad: "zstd"},
		{name: "random", body: []byte{1, 2, 3, 0, 5, 6, 7}, bad: "binary"},
		{name: "gzipped custom", body: gz(t, []byte("PGDMP-rest")), bad: "unpack"},
		{name: "gzipped tar", body: gz(t, tarHead), bad: "unpack"},
		{name: "gzipped binary", body: gz(t, []byte{1, 0, 2}), bad: "binary"},
		{name: "empty", body: nil, bad: "empty"},
		{name: "create dump", body: []byte("CREATE DATABASE x;\n\\connect x\nSELECT 1;\n"), bad: "connect"},
		{name: "gzipped create dump", body: gz(t, []byte("DROP DATABASE x;\n\\c x\n")), bad: "connect"},
		{name: "connect inside a line", body: []byte("SELECT '\\connect x';\n"), want: "plain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dump")
			if err := os.WriteFile(path, tc.body, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := detectFormat(path)
			if tc.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tc.bad) {
					t.Fatalf("got %q, err %v", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, err %v", got, err)
			}
		})
	}
}

func TestGzipRestoreReportsBrokenArchive(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(gunzip, psql int) error {
		write("gunzip", fmt.Sprintf("echo data\nexit %d\n", gunzip))
		write("psql", fmt.Sprintf("cat >/dev/null\nexit %d\n", psql))
		cmd := gzipRestoreCmd("/dumps/x.sql.gz", "dbname='a'")
		c := exec.CommandContext(t.Context(), cmd[0], cmd[1:]...)
		c.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "TMPDIR=" + dir}
		return c.Run()
	}
	if err := run(0, 0); err != nil {
		t.Fatal(err)
	}
	if run(1, 0) == nil {
		t.Fatal("broken gunzip reported as success")
	}
	if run(0, 3) == nil {
		t.Fatal("psql failure reported as success")
	}
}

func TestCreateDatabaseSQL(t *testing.T) {
	icu := &dbProps{tblspace: "pg_default", raw: map[string]any{
		"encoding": "UTF8", "datcollate": "C.UTF-8", "datctype": "C.UTF-8", "datlocprovider": "i", "datlocale": "und", "daticurules": "&a<b", "datconnlimit": float64(7),
	}}
	got := createDatabaseSQL("t", "o", icu)
	for _, want := range []string{`OWNER "o" TEMPLATE template0`, "ENCODING 'UTF8'", "LC_COLLATE 'C.UTF-8'", "LOCALE_PROVIDER icu", "ICU_LOCALE 'und'", "ICU_RULES '&a<b'", "CONNECTION LIMIT 7"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	old := &dbProps{tblspace: "fast", raw: map[string]any{"encoding": "LATIN1", "datcollate": "en_US", "datctype": "en_US", "datlocprovider": "i", "daticulocale": "de", "datconnlimit": float64(-1)}}
	got = createDatabaseSQL("t", "o", old)
	if !strings.Contains(got, "ICU_LOCALE 'de'") || !strings.Contains(got, `TABLESPACE "fast"`) || strings.Contains(got, "CONNECTION LIMIT") {
		t.Errorf("got %s", got)
	}
	pre15 := &dbProps{raw: map[string]any{"encoding": "UTF8", "datcollate": "C", "datctype": "C"}}
	if got := createDatabaseSQL("t", "o", pre15); strings.Contains(got, "LOCALE_PROVIDER") {
		t.Errorf("got %s", got)
	}
}

func TestSettingSQL(t *testing.T) {
	cases := map[string]dbSetting{
		`ALTER DATABASE "d" SET "work_mem" TO '64MB'`:                               {Entry: "work_mem=64MB"},
		`ALTER DATABASE "d" SET "search_path" TO 'a b', 'public', 'x"y'`:            {Entry: `search_path="a b", public, "x""y"`},
		`ALTER ROLE "r" IN DATABASE "d" SET "app.note" TO 'it''s=ok'`:               {Role: "r", Entry: "app.note=it's=ok"},
		`ALTER DATABASE "d" SET "search_path" TO ''`:                                {Entry: "search_path="},
		`ALTER DATABASE "d" SET "session_preload_libraries" TO 'auto_explain', 'x'`: {Entry: "session_preload_libraries=auto_explain,x"},
	}
	for want, in := range cases {
		if got := settingSQL("d", in); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestPropStatements(t *testing.T) {
	p := &dbProps{grants: []dbGrant{{Grantee: "ro", Privilege: "CONNECT"}, {Privilege: "TEMPORARY", Grantable: true}}, settings: []dbSetting{{Entry: "work_mem=1MB"}}, comment: "shop"}
	got := propStatements("t", p)
	want := []string{`REVOKE ALL ON DATABASE "t" FROM PUBLIC`, `GRANT CONNECT ON DATABASE "t" TO "ro"`, `GRANT TEMPORARY ON DATABASE "t" TO PUBLIC WITH GRANT OPTION`, `ALTER DATABASE "t" SET "work_mem" TO '1MB'`, `COMMENT ON DATABASE "t" IS 'shop'`}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := propStatements("t", &dbProps{aclNull: true}); len(got) != 0 {
		t.Fatalf("default acl touched: %q", got)
	}
}

func TestMissingRoles(t *testing.T) {
	out := `pg_restore: while PROCESSING TOC:
pg_restore: error: could not execute query: ERROR:  role "app_ro" does not exist
Command was: GRANT SELECT ON TABLE public.t TO app_ro;
pg_restore: error: could not execute query: ERROR:  role "app_ro" does not exist
pg_restore: warning: errors ignored on restore: 2
`
	roles, ok := missingRoles(out)
	if !ok || len(roles) != 1 {
		t.Fatalf("%v %v", roles, ok)
	}
	if _, ok := missingRoles(out + `pg_restore: error: could not execute query: ERROR:  no space left on device` + "\n"); ok {
		t.Fatal("a real error was ignored")
	}
	if _, ok := missingRoles("pg_restore: warning: nothing\n"); ok {
		t.Fatal("no error reported as ignorable")
	}
}

func dumpRig(t *testing.T) (*Service, db.PgInstance) {
	t.Helper()
	s := newPitrService(t, t.TempDir())
	now := time.Now().UTC()
	if err := s.deps.Store.Q.InsertPgInstance(t.Context(), db.InsertPgInstanceParams{Password: []byte{}, ID: "i1", NodeID: "local", Name: "main", Kind: KindManaged, Major: 17, Host: "h", Port: 1, Username: "u", Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	r, err := s.row(t.Context(), "i1")
	if err != nil {
		t.Fatal(err)
	}
	return s, r
}

func TestDumpNamesAreUniqueWithinASecond(t *testing.T) {
	s, r := dumpRig(t)
	s.now = func() time.Time { return time.Unix(1000, 0) }
	a, err := s.insertDump(t.Context(), r, "shop", "custom", "manual", "u")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.insertDump(t.Context(), r, "shop", "custom", "manual", "u")
	if err != nil {
		t.Fatal(err)
	}
	if a.File == b.File {
		t.Fatalf("both named %s", a.File)
	}
}

func TestPruneExpiresSafetyDumps(t *testing.T) {
	s, r := dumpRig(t)
	if err := os.MkdirAll(s.dumpDir("i1"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * dropKeep)
	s.now = func() time.Time { return old }
	keep, err := s.insertDump(t.Context(), r, "shop", "custom", "manual", "u")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.insertDump(t.Context(), r, "shop", "custom", "restore", "u")
	if err != nil {
		t.Fatal(err)
	}
	if gone.ExpiresAt == nil {
		t.Fatal("safety dump shows no expiry")
	}
	file := filepath.Join(s.dumpDir("i1"), gone.File)
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.now = time.Now
	s.PruneDumps(t.Context())
	if _, err := os.Stat(file); err == nil {
		t.Fatal("file stays")
	}
	rows, err := s.deps.Store.Q.ListPgDumps(t.Context(), db.ListPgDumpsParams{InstanceID: "i1", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != keep.ID {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestFailStaleSweepsLeftovers(t *testing.T) {
	s, r := dumpRig(t)
	dir := s.dumpDir("i1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale, err := s.insertDump(t.Context(), r, "shop", "custom", "manual", "u")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"backup-1.dump", "restore-2.sql", "check-3.dump", "x.dump.list", stale.File, "shop-kept.dump"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.FailStale(context.Background()); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0].Name() != "shop-kept.dump" {
		t.Fatalf("left = %v", left)
	}
}

func TestSwapDatabaseKeepsProperties(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	r, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := l.svc.connect(ctx, r, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(admin)
	l.exec(t, "CREATE TABLE t AS SELECT 1 AS v")
	for _, q := range []string{
		"DROP ROLE IF EXISTS zz_ro", "CREATE ROLE zz_ro",
		"ALTER DATABASE " + l.db + " CONNECTION LIMIT 9",
		"ALTER DATABASE " + l.db + " SET work_mem = '11MB'",
		"ALTER DATABASE " + l.db + ` SET search_path = "a b", public`,
		"REVOKE ALL ON DATABASE " + l.db + " FROM PUBLIC",
		"GRANT CONNECT ON DATABASE " + l.db + " TO zz_ro",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	props, err := readProps(ctx, admin, l.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, createDatabaseSQL("ingrest_tmp_zz", "postgres", props)); err != nil {
		t.Fatal(err)
	}
	for _, q := range propStatements("ingrest_tmp_zz", props) {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = l.conn.Close(ctx)
	if err := l.svc.swapDatabase(ctx, nopLog{}, r, "ingrest_tmp_zz", l.db); err != nil {
		t.Fatal(err)
	}
	after, err := readProps(ctx, admin, l.db)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(after.grants) != fmt.Sprint(props.grants) || fmt.Sprint(after.settings) != fmt.Sprint(props.settings) {
		t.Fatalf("before %+v, after %+v", props, after)
	}
	for _, k := range []string{"encoding", "datcollate", "datctype", "datlocprovider", "datconnlimit"} {
		if after.raw[k] != props.raw[k] {
			t.Fatalf("%s: %v -> %v", k, props.raw[k], after.raw[k])
		}
	}
	var old int
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname LIKE 'ingrest\\_old\\_%'").Scan(&old); err != nil || old != 0 {
		t.Fatalf("%d left, %v", old, err)
	}
}

func TestPollReload(t *testing.T) {
	before := time.Now()
	if err := pollReload(before, 0, func() (time.Time, error) { return before, nil }); err == nil {
		t.Fatal("no error when the load time never moves")
	}
	if err := pollReload(before, 0, func() (time.Time, error) { return before.Add(time.Second), nil }); err != nil {
		t.Fatal(err)
	}
}

func TestPasswordClauseHidesPlaintext(t *testing.T) {
	got, err := passwordClause("s3cret-value")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "s3cret-value") || !strings.HasPrefix(got, "'SCRAM-SHA-256$") {
		t.Fatalf("got %s", got)
	}
}

func TestRotateKeepsThePasswordKnown(t *testing.T) {
	var calls []string
	note := func(name string, err error) func() error {
		return func() error { calls = append(calls, name); return err }
	}
	revert := func() { calls = append(calls, "revert") }
	if err := rotate(note("store", fmt.Errorf("disk full")), note("alter", nil), revert); err == nil || !slices.Equal(calls, []string{"store"}) {
		t.Fatalf("store failure: %v %v", err, calls)
	}
	calls = nil
	if err := rotate(note("store", nil), note("alter", fmt.Errorf("refused")), revert); err == nil || !slices.Equal(calls, []string{"store", "alter", "revert"}) {
		t.Fatalf("alter failure: %v %v", err, calls)
	}
	calls = nil
	if err := rotate(note("store", nil), note("alter", nil), revert); err != nil || !slices.Equal(calls, []string{"store", "alter"}) {
		t.Fatalf("success: %v %v", err, calls)
	}
}

func TestNeedsPassword(t *testing.T) {
	old := db.PgInstance{Host: "h", Port: 1, Username: "u", Sslmode: "verify-full"}
	change := func(f func(*db.PgInstance)) db.PgInstance { n := old; f(&n); return n }
	cases := []struct {
		name string
		next db.PgInstance
		want bool
	}{
		{"same", old, false},
		{"host", change(func(n *db.PgInstance) { n.Host = "x" }), true},
		{"port", change(func(n *db.PgInstance) { n.Port = 2 }), true},
		{"user", change(func(n *db.PgInstance) { n.Username = "x" }), true},
		{"downgrade", change(func(n *db.PgInstance) { n.Sslmode = "disable" }), true},
		{"require after verify", change(func(n *db.PgInstance) { n.Sslmode = "require" }), true},
	}
	for _, tc := range cases {
		if got := needsPassword(old, tc.next); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	weak := db.PgInstance{Host: "h", Port: 1, Username: "u", Sslmode: "require"}
	if needsPassword(weak, db.PgInstance{Host: "h", Port: 1, Username: "u", Sslmode: "verify-full"}) {
		t.Error("an upgrade asked for the password")
	}
}

func TestStripConfSettings(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	gosu := "#!/bin/sh\nshift\nexec \"$@\"\n"
	postgres := `#!/bin/sh
for f in "$2/postgresql.conf" "$2/postgresql.auto.conf"; do
  n=$(grep -n removed_setting "$f" | head -n 1 | cut -d: -f1)
  if [ -n "$n" ]; then
    echo "LOG:  unrecognized configuration parameter \"removed_setting\" in file \"$f\" line $n"
    echo "FATAL:  configuration file \"$f\" contains errors"
    exit 1
  fi
done
echo 100
`
	for name, body := range map[string]string{"gosu": gosu, "postgres": postgres} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string][2]string{
		"postgresql.conf": {
			"shared_buffers = '2GB'\nremoved_setting = 8 # tuned\nmax_locks_per_transaction = 128\n",
			"shared_buffers = '2GB'\nmax_locks_per_transaction = 128\n",
		},
		"postgresql.auto.conf": {
			"work_mem = '1MB'\nremoved_setting = 1\nshared_buffers = '1GB'\nremoved_setting = 2\n",
			"work_mem = '1MB'\nshared_buffers = '1GB'\n",
		},
	}
	for name, v := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v[0]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.CommandContext(t.Context(), "sh", "-c", stripConfScript+"strip_conf")
	c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "NEW=" + dir, "WORK=" + dir, "OLDMAJOR=18", "NEWMAJOR=19"}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, v := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != v[1] {
			t.Fatalf("%s: %q", name, got)
		}
		saved, err := os.ReadFile(filepath.Join(dir, name+".pg18"))
		if err != nil || string(saved) != v[0] {
			t.Fatalf("%s.pg18: %q, %v", name, saved, err)
		}
	}
	for _, line := range []string{"removed_setting = 8 # tuned", "removed_setting = 1", "removed_setting = 2"} {
		if !strings.Contains(string(out), line) {
			t.Fatalf("no warning for %q: %s", line, out)
		}
	}
}

func TestCanceledJobsCleanUp(t *testing.T) {
	s, r := dumpRig(t)
	ctx := t.Context()
	running := func() string {
		d, err := s.insertDump(ctx, r, "shop", "custom", "manual", "u")
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	job := func(v any) *jobs.Job {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return &jobs.Job{Params: raw}
	}
	check := func(id string) {
		t.Helper()
		d, err := s.deps.Store.Q.GetPgDump(ctx, id)
		if err != nil || d.Status != "failed" {
			t.Fatalf("status %s, %v", d.Status, err)
		}
		if _, err := s.DeleteDump(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	a, b, c := running(), running(), running()
	s.canceledDump(ctx, job(DumpParams{DumpID: a}))
	s.canceledDrop(ctx, job(DropParams{DumpID: b}))
	s.canceledRestore(ctx, job(RestoreParams{SafetyID: c}))
	check(a)
	check(b)
	check(c)
	s.pitr.pending["i1"] = time.Now()
	s.canceledPitrBackup(ctx, job(PitrBackupParams{ID: "i1"}))
	if len(s.pitr.pending) != 0 {
		t.Fatal("pending stays")
	}
	s.canceledPitrRestore(ctx, job(PitrRestoreParams{Source: "i1", Target: "i1"}))
	if _, err := s.row(ctx, "i1"); err != nil {
		t.Fatal("in-place cancel removed the instance")
	}
	s.canceledCreate(ctx, job("i1"))
	if _, err := s.row(ctx, "i1"); err == nil {
		t.Fatal("row stays")
	}
}

func TestDeletedInstanceKeepsPitrKey(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	ctx := t.Context()
	sealed, err := r.box.Seal([]byte("hexkey"), "pg-pitr:pg1")
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if _, err := r.st.DB.ExecContext(ctx, "UPDATE pg_pitr SET key = ?, last_backup_at = ?", sealed, now); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunDelete(ctx, nopLog{}, DeleteParams{ID: "pg1", Volume: true}); err != nil {
		t.Fatal(err)
	}
	keys, err := r.svc.PitrKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || !keys[0].Deleted || keys[0].Key != "hexkey" || keys[0].Instance != "x" {
		t.Fatalf("keys = %+v", keys)
	}
}

func TestDeletePitrPrevious(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	ctx := t.Context()
	prev := ContainerName("x") + ".prev.1"
	r.docker.volume(prev, "pg1")
	if err := r.st.Q.SetPgPitrPrevious(ctx, db.SetPgPitrPreviousParams{Previous: prev, InstanceID: "pg1"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.DeletePitrPrevious(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.docker.volumes[prev]; ok || r.previous() != "" {
		t.Fatal("volume or field stays")
	}
	if err := r.svc.DeletePitrPrevious(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
}

func TestStrippedRestoreCmd(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := filepath.Join(dir, "got.sql")
	const dump = "SET statement_timeout = 0;\nSET transaction_timeout = 0;\nCOPY t (v) FROM stdin;\nSET transaction_timeout = 0;\n\\.\n"
	const want = "SET statement_timeout = 0;\nCOPY t (v) FROM stdin;\nSET transaction_timeout = 0;\n\\.\n"
	run := func(tolerant bool, src int, psqlErr string, psql int) (string, string, error) {
		write("src", fmt.Sprintf("printf '%%s' %s\nexit %d\n", shellQuote(dump), src))
		write("psql", fmt.Sprintf("cat > %s\nprintf '%%s' %s >&2\nexit %d\n", shellQuote(got), shellQuote(psqlErr), psql))
		cmd := strippedRestoreCmd("src", "dbname='a'", tolerant)
		c := exec.CommandContext(t.Context(), "bash", append([]string{"-c", cmd[2]}, cmd[3:]...)...)
		c.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "TMPDIR=" + dir}
		var stderr strings.Builder
		c.Stderr = &stderr
		err := c.Run()
		body, _ := os.ReadFile(got)
		return string(body), stderr.String(), err
	}
	for _, tolerant := range []bool{false, true} {
		body, _, err := run(tolerant, 0, "", 0)
		if err != nil || body != want {
			t.Fatalf("tolerant=%v: %q %v", tolerant, body, err)
		}
		if _, _, err := run(tolerant, 1, "", 0); err == nil {
			t.Fatalf("tolerant=%v: broken source reported as success", tolerant)
		}
		if _, _, err := run(tolerant, 0, "", 3); err == nil {
			t.Fatalf("tolerant=%v: psql failure reported as success", tolerant)
		}
	}
	line := "psql:<stdin>:3: ERROR:  role \"x\" does not exist\n"
	_, stderr, err := run(true, 0, line, 0)
	if err == nil {
		t.Fatal("errors from psql reported as success")
	}
	if stderr != line {
		t.Fatalf("stderr %q", stderr)
	}
	if roles, ok := missingRoles(stderr); !ok || len(roles) != 1 {
		t.Fatalf("psql missing role: %v %v", roles, ok)
	}
}

func TestTimeoutStrip(t *testing.T) {
	if got := dumpedByMajor([]byte("--\n-- Dumped by pg_dump version 18.6\n")); got != 18 {
		t.Fatalf("plain %d", got)
	}
	if got := dumpedByMajor([]byte(";     Dumped by pg_dump version: 16.15\n")); got != 16 {
		t.Fatalf("toc %d", got)
	}
	cases := []struct {
		target, by int
		want       bool
	}{{16, 18, true}, {15, 17, true}, {16, 16, false}, {16, 0, true}, {17, 18, false}, {18, 18, false}, {0, 18, false}}
	for _, c := range cases {
		if got := needsTimeoutStrip(c.target, c.by); got != c.want {
			t.Errorf("target %d dumped by %d: %v", c.target, c.by, got)
		}
	}
	dir := t.TempDir()
	head := "--\n-- PostgreSQL database dump\n--\n\n-- Dumped from database version 16.15\n-- Dumped by pg_dump version 18.6\n"
	if err := os.WriteFile(filepath.Join(dir, "a.sql"), []byte(head), 0o600); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(head))
	_ = zw.Close()
	if err := os.WriteFile(filepath.Join(dir, "a.sql.gz"), gz.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if plainDumpedBy(dir, "a.sql", false) != 18 || plainDumpedBy(dir, "a.sql.gz", true) != 18 || plainDumpedBy(dir, "none.sql", false) != 0 {
		t.Fatal("dumped by")
	}
}

func TestRestoreSource(t *testing.T) {
	cases := map[string]string{
		"custom": "'pg_restore' '--no-owner' '--role=app' '-L' '/dumps/l' '-f' '-' '/dumps/x'",
		"tar":    "'pg_restore' '--no-owner' '--role=app' '-L' '/dumps/l' '-f' '-' '/dumps/x'",
		"gzip":   "'gunzip' '-c' '/dumps/x'",
		"plain":  "'cat' '/dumps/x'",
	}
	for format, want := range cases {
		if got := restoreSource(format, "/dumps/x", "/dumps/l", "app"); got != want {
			t.Errorf("%s: %s", format, got)
		}
	}
}

func TestForgetLeavesNoInstanceSettings(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	for _, key := range []string{tempKey("pg1"), fenceKey("pg1"), unfencedKey("pg1"), pausedKey("pg1")} {
		if err := store.SaveJSON(ctx, r.st.Q, key, []string{"RESUME app"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.svc.Forget(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, err := r.st.DB.QueryContext(ctx, "SELECT key FROM settings WHERE key LIKE '%pg1'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		left = append(left, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Fatalf("settings left: %v", left)
	}
}

func TestGeneratedPasswordsAreUniform(t *testing.T) {
	counts := map[rune]int{}
	for range 20000 {
		pw := generatePassword()
		if len(pw) != 28 {
			t.Fatalf("length %d", len(pw))
		}
		for _, c := range pw {
			counts[c]++
		}
	}
	lo, hi := math.MaxInt, 0
	for _, n := range counts {
		lo, hi = min(lo, n), max(hi, n)
	}
	if len(counts) != 56 || float64(hi)/float64(lo) > 1.12 {
		t.Fatalf("%d symbols, counts from %d to %d", len(counts), lo, hi)
	}
}

func TestDumpCopiesInBelongToPostgres(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	src := filepath.Join(t.TempDir(), "app.dump")
	if err := os.WriteFile(src, []byte("PGDMP"), 0o600); err != nil {
		t.Fatal(err)
	}
	var owned []string
	r.svc.chownFile = func(f *os.File, uid, gid int) error {
		if uid != pgUID || gid != pgUID {
			t.Errorf("chown %s to %d:%d", f.Name(), uid, gid)
		}
		owned = append(owned, filepath.Base(f.Name()))
		return errors.New("chown refused")
	}
	if err := r.svc.CheckDump(ctx, nopLog{}, "pg1", src); err == nil || !strings.Contains(err.Error(), "chown refused") {
		t.Fatalf("check with a failing chown: %v", err)
	}
	if len(owned) != 1 || !strings.Contains(owned[0], "check-") {
		t.Fatalf("owned %v", owned)
	}
	left, err := os.ReadDir(r.svc.dumpDir("pg1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("copies left: %v", left)
	}
}
