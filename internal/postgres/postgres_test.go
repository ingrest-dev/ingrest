package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestValidation(t *testing.T) {
	for _, n := range []string{"main", "app-1", "a"} {
		if err := validName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"", "1db", "Main", "a_b", "a.b", "abcdefghijklmnopqrstuvwxyzabcdefg"} {
		if validName(n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
	for _, n := range []string{"shop", "_tmp", "app_2", "ingrest_app", "ingrest_tmp"} {
		if err := validDBName("name", n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"pg_x", "Shop", "a-b", "a;drop", "1a", "", "ingrest_tmp_cache", "ingrest_old_x"} {
		if validDBName("name", n) == nil {
			t.Errorf("%q accepted", n)
		}
	}
	for _, n := range []string{"ingrest_tmp_cache", "ingrest_old_x"} {
		if err := validIdent("name", n); err != nil {
			t.Errorf("role %q: %v", n, err)
		}
	}
	for _, h := range []string{"db.example.com", "10.0.0.1", "::1", "localhost"} {
		if err := validHost("host", h); err != nil {
			t.Errorf("%q: %v", h, err)
		}
	}
	for _, h := range []string{"-x", "a b", "x;y", ""} {
		if validHost("host", h) == nil {
			t.Errorf("%q accepted", h)
		}
	}
	var fe *fielderr.Error
	if !errors.As(validIdent("owner", "pg_x"), &fe) || fe.Field != "owner" {
		t.Fatalf("field error %v", fe)
	}
}

func TestQuoting(t *testing.T) {
	if got := ident(`we"ird`); got != `"we""ird"` {
		t.Fatalf("ident %s", got)
	}
	if got := literal("it's"); got != `'it''s'` {
		t.Fatalf("literal %s", got)
	}
	if got := shellQuote("a'b"); got != `'a'\''b'` {
		t.Fatalf("shell %s", got)
	}
}

func TestImages(t *testing.T) {
	if _, ok := Images[DefaultMajor()]; !ok {
		t.Fatal("default major has no image")
	}
	if got := Majors(); !slices.Equal(got, []int{18, 19}) {
		t.Fatalf("majors %v", got)
	}
	if got := ImageVersion(Images[18]); got != "18.7" {
		t.Fatalf("version %s", got)
	}
	if got := ImageVersion(Images[19]); got != "19.0" || DefaultMajor() != 19 {
		t.Fatalf("19: version %s, default %d", got, DefaultMajor())
	}
	m := Majors()
	for i := 1; i < len(m); i++ {
		if m[i] <= m[i-1] {
			t.Fatalf("majors not sorted %v", m)
		}
	}
	if dataTarget(18) != "/var/lib/postgresql" || dataTarget(17) != "/var/lib/postgresql/data" {
		t.Fatal("data target")
	}
}

func TestRecommend(t *testing.T) {
	rec := recommend(8*gb, 100, map[string][]string{"wal_compression": {"off", "on", "pglz", "lz4", "zstd"}})
	cases := map[string]string{
		"shared_buffers":                      "2GB",
		"effective_cache_size":                "6GB",
		"maintenance_work_mem":                "512MB",
		"wal_buffers":                         "16MB",
		"wal_compression":                     "zstd",
		"idle_in_transaction_session_timeout": "10min",
		"max_wal_size":                        "4GB",
	}
	for name, want := range cases {
		if got := rec[name].display(); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if got := rec["work_mem"].bytes; got < 4*mb || got > 64*mb {
		t.Errorf("work_mem %d", got)
	}
	if _, ok := recommend(0, 100, nil)["shared_buffers"]; ok {
		t.Error("memory settings without RAM")
	}
	if recommend(0, 100, nil)["wal_compression"].raw != "on" {
		t.Error("wal_compression fallback")
	}
}

func TestMatches(t *testing.T) {
	cases := []struct {
		v       recValue
		setting string
		unit    string
		want    bool
	}{
		{recValue{bytes: 2 * gb}, "262144", "8kB", true},
		{recValue{bytes: 2 * gb}, "16384", "8kB", false},
		{recValue{bytes: 512 * mb}, "524288", "kB", true},
		{recValue{ms: 600000}, "600000", "ms", true},
		{recValue{ms: 600000}, "0", "ms", false},
		{recValue{raw: "0.9"}, "0.90", "", true},
		{recValue{raw: "zstd"}, "zstd", "", true},
		{recValue{raw: "on"}, "off", "", false},
	}
	for _, c := range cases {
		if got := c.v.matches(c.setting, c.unit); got != c.want {
			t.Errorf("%+v matches(%s %s) = %v", c.v, c.setting, c.unit, got)
		}
	}
	if formatMS(90000) != "90s" || formatBytes(1536*kb) != "1536kB" {
		t.Error("format")
	}
}

func TestDetectFormat(t *testing.T) {
	dir := t.TempDir()
	tar := make([]byte, 600)
	copy(tar[257:], "ustar")
	files := map[string][]byte{
		"custom": []byte("PGDMP\x01\x0e"),
		"gzip":   gz(t, []byte("SELECT 1;\n")),
		"tar":    tar,
		"plain":  []byte("--\n-- PostgreSQL database dump\n"),
	}
	for want, data := range files {
		p := filepath.Join(dir, want)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := detectFormat(p)
		if err != nil || got != want {
			t.Errorf("%s: got %s %v", want, got, err)
		}
	}
	if _, err := detectFormat(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing file")
	}
}

func TestExtensionEntry(t *testing.T) {
	cases := map[string]string{
		"2; 3079 16390 EXTENSION - citext\n":       "citext",
		"3384; 0 0 COMMENT - EXTENSION pg_trgm\n":  "pg_trgm",
		"215; 1259 16480 TABLE public t shop\n":    "",
		"; Archive created at 2026-10-23 02:40:04": "",
	}
	for line, want := range cases {
		m := extensionEntry.FindStringSubmatch(line)
		got := ""
		if m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%q: %q", line, got)
		}
	}
}

func TestHba(t *testing.T) {
	c := hbaContent("own", "ingrest", "postgres", []string{"host shop shop 10.0.0.0/8 scram-sha-256"}, true, nil)
	for _, want := range []string{"host replication all samenet scram-sha-256", "host all ingrest,ingrest_reader samenet scram-sha-256", "host sameuser all samenet scram-sha-256", "local all ingrest peer", "local sameuser all scram-sha-256"} {
		if !strings.Contains(c, want+"\n") {
			t.Fatalf("missing %q in\n%s", want, c)
		}
	}
	if strings.Contains(c, "host all all all") {
		t.Fatal("own preset must not allow all addresses")
	}
	preset, extra := parseHba(c)
	if preset != "own" || len(extra) != 1 || extra[0] != "host shop shop 10.0.0.0/8 scram-sha-256" {
		t.Fatalf("parse %q %v", preset, extra)
	}
	if p, _ := parseHba("host all all all scram-sha-256\n"); p != "unknown" {
		t.Fatalf("unmanaged file %q", p)
	}
	if !strings.Contains(hbaContent("open", "u", "postgres", nil, false, nil), "host all all all scram-sha-256") {
		t.Fatal("open preset")
	}
	in := PgHbaInput{Preset: "private", Extra: []string{"  host   shop  shop 10.0.0.0/8   scram-sha-256 ", ""}}
	if err := normalizeHba(&in); err != nil || len(in.Extra) != 1 || in.Extra[0] != "host shop shop 10.0.0.0/8 scram-sha-256" {
		t.Fatalf("normalize %v %v", in.Extra, err)
	}
	for _, bad := range []string{"host all all", "host all all 0.0.0.0/0 trust; rm", "host all all 0.0.0.0/0 scram-sha-256 $(x)", "hostx all all 1.2.3.4/32 md5"} {
		in := PgHbaInput{Preset: "open", Extra: []string{bad}}
		if err := normalizeHba(&in); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestDumpArgs(t *testing.T) {
	if got := dbConn(`host=evil' x\y`); got != `dbname='host=evil\' x\\y'` {
		t.Error(got)
	}
	at := time.Date(2026, 10, 24, 1, 2, 3, 0, time.UTC)
	if got := dumpFileName("../../etc/x y", "0199-abcdef12", at, ".dump"); got != "_etc_x_y-20261024-010203-abcdef12.dump" {
		t.Error(got)
	}
}

func TestRecoveryLines(t *testing.T) {
	clean := "LOG:  database system was shut down at 2026-11-03 04:15:02 UTC\nLOG:  database system is ready to accept connections"
	crash := "LOG:  database system was interrupted; last known up at 2026-11-03 04:14:40 UTC\nLOG:  database system was not properly shut down; automatic recovery in progress"
	if recovering(clean) || !recovering(crash) {
		t.Fatal("recovery detection")
	}
}

func TestRestoreTempNamesAreTracked(t *testing.T) {
	s := newPitrService(t, t.TempDir())
	ctx := t.Context()
	names := func() []string {
		t.Helper()
		n, err := s.tempNames(ctx, "i1")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	steps := []struct {
		name string
		add  bool
		want []string
	}{
		{"ingrest_tmp_aaaa0001", true, []string{"ingrest_tmp_aaaa0001"}},
		{"ingrest_old_bbbb0002", true, []string{"ingrest_tmp_aaaa0001", "ingrest_old_bbbb0002"}},
		{"ingrest_tmp_aaaa0001", true, []string{"ingrest_old_bbbb0002", "ingrest_tmp_aaaa0001"}},
		{"ingrest_tmp_aaaa0001", false, []string{"ingrest_old_bbbb0002"}},
		{"ingrest_tmp_cache", false, []string{"ingrest_old_bbbb0002"}},
		{"ingrest_old_bbbb0002", false, nil},
	}
	for i, st := range steps {
		if err := s.noteTemp(ctx, "i1", st.name, st.add); err != nil {
			t.Fatal(err)
		}
		if got := names(); !slices.Equal(got, st.want) {
			t.Fatalf("step %d: %v, want %v", i, got, st.want)
		}
		if other, _ := s.tempNames(ctx, "i2"); len(other) != 0 {
			t.Fatalf("step %d leaked into another instance: %v", i, other)
		}
	}
	s.sweepRestores(ctx, logFunc(func(f string, a ...any) { t.Fatalf("sweep with nothing tracked: "+f, a...) }), db.PgInstance{ID: "i1", Host: "127.0.0.1", Port: 1})
}

func TestCorruptRestoreTempListDoesNotBlockRestores(t *testing.T) {
	s := newPitrService(t, t.TempDir())
	ctx := t.Context()
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: tempKey("i1"), Value: "{broken", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.noteTemp(ctx, "i1", "ingrest_tmp_aaaa0001", true); err != nil {
		t.Fatalf("a corrupt list blocked the next restore: %v", err)
	}
	if got, _ := s.tempNames(ctx, "i1"); !slices.Equal(got, []string{"ingrest_tmp_aaaa0001"}) {
		t.Fatalf("names %v", got)
	}
}

func TestStoppedMarksSequence(t *testing.T) {
	s := newPitrService(t, t.TempDir())
	ctx := t.Context()
	broken, cancel := context.WithCancel(ctx)
	cancel()
	check := func(step string, want ...string) {
		t.Helper()
		got, err := s.stoppedIDs(ctx)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: stopped %v (%v), want %v", step, got, err, want)
		}
	}
	check("nothing stored")
	s.markStopped(ctx, "a", true)
	check("mark a", "a")
	s.markStopped(ctx, "b", true)
	check("mark b", "a", "b")
	s.markStopped(ctx, "b", true)
	check("mark b twice", "a", "b")
	s.markStopped(ctx, "a", false)
	check("unmark a", "b")
	if _, err := s.stoppedIDs(broken); err == nil {
		t.Fatal("a failed read looks like an empty list")
	}
	s.markStopped(broken, "c", true)
	check("mark c with a failing read", "b")
	s.markStopped(broken, "b", false)
	check("unmark b with a failing read", "b")
	s.markStopped(ctx, "c", true)
	check("mark c", "b", "c")
	s.markStopped(ctx, "b", false)
	s.markStopped(ctx, "c", false)
	check("unmark all")
}

func TestDumpFlags(t *testing.T) {
	for _, tc := range []struct {
		format string
		raw    bool
		want   string
	}{
		{"custom", false, "-Fc"},
		{"custom", true, "-Fc -Z0"},
		{"plain", false, "-Fp"},
		{"plain", true, "-Fp"},
	} {
		if got := strings.Join(dumpFlags(tc.format, tc.raw), " "); got != tc.want {
			t.Errorf("%s raw=%v: %q, want %q", tc.format, tc.raw, got, tc.want)
		}
	}
}
