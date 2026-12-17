package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTextIndexesLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	for _, q := range []string{
		"CREATE EXTENSION pg_trgm", "CREATE EXTENSION btree_gist", "CREATE EXTENSION fuzzystrmatch",
		"CREATE TABLE docs (id int PRIMARY KEY, title text, body text, tsv tsvector, addr inet)",
		"CREATE INDEX docs_trgm ON docs USING gin (title gin_trgm_ops)",
		"CREATE INDEX docs_fts ON docs USING gin (to_tsvector('simple', body))",
		"CREATE INDEX docs_tsv ON docs USING gist (tsv)",
		"CREATE INDEX docs_title ON docs (title)",
		"CREATE INDEX docs_addr ON docs USING gist (addr gist_inet_ops)",
		"CREATE INDEX docs_dm ON docs (dmetaphone(title))",
		"CREATE INDEX docs_sx ON docs (soundex(title))",
		"CREATE INDEX docs_lev ON docs (levenshtein(title, 'x'))",
		"CREATE TABLE rooms (room text, during int4range, EXCLUDE USING gist (room WITH =, during WITH &&))",
		"CREATE TABLE slots (room text, during int4range, EXCLUDE USING gist (room WITH =, during WITH &&)) PARTITION BY LIST (room)",
		"CREATE TABLE slots_a PARTITION OF slots FOR VALUES IN ('a')",
		"INSERT INTO docs SELECT g, 'title ' || g, 'body text ' || g, to_tsvector('simple', 'w' || g), '192.0.2.1' FROM generate_series(1, 50) g",
	} {
		l.exec(t, q)
	}
	var c textCheck
	if err := c.add(ctx, l.conn, "app"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.inetGist, []string{"app: docs_addr"}) || c.textIdx != 5 || !slices.Equal(c.tsvColumns, []string{"app: docs.tsv"}) {
		t.Fatalf("check %+v", c)
	}
	var got []string
	logf := logFunc(func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) })
	rebuilt := func(names ...string) []string {
		out := make([]string, 0, len(names))
		for _, n := range names {
			out = append(out, l.db+": index "+n+" rebuilt")
		}
		return out
	}
	invalid := func() []string {
		t.Helper()
		names, err := firstColumn(ctx, l.conn, "SELECT indexrelid::regclass::text FROM pg_index WHERE NOT indisvalid ORDER BY 1")
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	b := planRebuild(ctx, l.conn, l.db, 18, 19, logf)
	if b == nil || !b.run(ctx, l.conn, "5s", false, logf) || !slices.Equal(got, rebuilt("docs_dm", "docs_fts", "docs_sx", "docs_trgm", "docs_tsv")) {
		t.Fatalf("crossing into 19: %q", got)
	}
	l.exec(t, "DROP INDEX docs_dm, docs_sx, docs_lev")
	got = nil
	if b := planRebuild(ctx, l.conn, l.db, 19, 20, logf); b != nil || len(got) != 0 {
		t.Fatalf("same ICU, no crossing: %+v %q", b, got)
	}

	row, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := l.svc.connect(ctx, row, l.db)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(other)
	l.exec(t, "SET lock_timeout = '200ms'")
	if _, err := other.Exec(ctx, "BEGIN; LOCK public.rooms IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		_, err := other.Exec(ctx, "ROLLBACK")
		released <- err
	}()
	if stuck, err := reindex(ctx, l.conn, "rooms_room_during_excl", true, 3); err != nil || len(stuck) != 0 {
		t.Fatalf("lock freed during the tries: %q %v", stuck, err)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	l.exec(t, "RESET lock_timeout")

	if _, err := other.Exec(ctx, "CREATE TEMP TABLE scratch (k text PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	l.exec(t, "UPDATE pg_database SET datcollversion = '1.0' WHERE datname = current_database()")
	if _, err := other.Exec(ctx, "BEGIN ISOLATION LEVEL REPEATABLE READ; SELECT 1 FROM public.docs LIMIT 1; LOCK public.rooms IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	b = planRebuild(ctx, l.conn, l.db, 19, 20, logf)
	if b == nil || b.run(ctx, l.conn, "200ms", false, logf) {
		t.Fatalf("busy database finished: %q", got)
	}
	if len(got) != 6 || !strings.Contains(got[0], "collation version 1.0 to ") || !slices.Equal(got[4:], rebuilt("slots_a_room_during_excl", "slots_room_during_excl")) {
		t.Fatalf("busy database: %q", got)
	}
	for i, name := range []string{"docs_title", "docs_trgm", "rooms_room_during_excl"} {
		if line := got[i+1]; !strings.HasPrefix(line, l.db+": rebuild index "+name+": ") || !strings.Contains(line, "lock timeout") || !strings.HasSuffix(line, "tried again later") {
			t.Fatalf("busy database, %s: %q", name, line)
		}
	}
	if left := invalid(); !slices.Equal(left, []string{"docs_title_ccnew", "docs_trgm_ccnew"}) || !slices.Equal(b.leftovers, left) {
		t.Fatalf("unfinished copies: %q, kept %q", left, b.leftovers)
	}
	was := reindexLockTimeout
	reindexLockTimeout = "200ms"
	t.Cleanup(func() { reindexLockTimeout = was })
	got = nil
	if b.run(ctx, l.conn, "200ms", true, logf) || len(got) != 3 ||
		!strings.HasSuffix(got[0], "run REINDEX INDEX CONCURRENTLY docs_title later") ||
		got[1] != l.db+": not tried while the database stays busy, rebuild them later: docs_trgm, rooms_room_during_excl" ||
		!strings.HasSuffix(got[2], "drop them with DROP INDEX CONCURRENTLY: docs_title_ccnew, docs_trgm_ccnew, docs_title_ccnew1") {
		t.Fatalf("still busy: %q", got)
	}
	if _, err := other.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	l.exec(t, "CREATE INDEX docs_gone ON docs (body)")
	l.exec(t, "CREATE SCHEMA t1")
	l.exec(t, "CREATE TABLE t1.items (name text)")
	l.exec(t, "CREATE INDEX items_name ON t1.items (name)")
	b.add(ctx, l.conn, "SELECT unnest(ARRAY['docs_gone', 't1.items_name', 'no_such_index'])", logf)
	l.exec(t, "DROP INDEX docs_gone")
	l.exec(t, "DROP SCHEMA t1 CASCADE")
	l.exec(t, "ALTER INDEX docs_trgm RENAME TO docs_trgm_v2")
	l.exec(t, "CREATE INDEX docs_trgm ON docs (id)")
	oidOf := func(name string) uint32 {
		t.Helper()
		var oid uint32
		if err := l.conn.QueryRow(ctx, "SELECT to_regclass($1)::oid", name).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid
	}
	renamed, reused := oidOf("docs_trgm_v2"), oidOf("docs_trgm")
	got = nil
	want := append(rebuilt("docs_title", "docs_trgm_v2", "rooms_room_during_excl"), l.db+": index docs_gone was dropped meanwhile", l.db+": index t1.items_name was dropped meanwhile")
	if !b.run(ctx, l.conn, "5s", true, logf) || !slices.Equal(got, want) {
		t.Fatalf("after the base backup: %q", got)
	}
	if oidOf("docs_trgm_v2") == renamed || oidOf("docs_trgm") != reused {
		t.Fatal("the rebuild went by the old name, not to the renamed index")
	}
	if left := invalid(); len(left) != 0 {
		t.Fatalf("unfinished copies after the second pass: %q", left)
	}
	got = nil
	if b := planRebuild(ctx, l.conn, l.db, 19, 20, logf); b != nil || len(got) != 0 {
		t.Fatalf("after the refresh: %+v %q", b, got)
	}
	if _, err := other.Exec(ctx, "BEGIN; LOCK public.rooms IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	excl := &indexRebuild{database: l.db, exclusion: []string{"rooms_room_during_excl"}, refreshed: true}
	excl.add(ctx, l.conn, "SELECT 'rooms_room_during_excl'", logf)
	if excl.run(ctx, l.conn, "1min", true, logf) || time.Since(started) > 10*time.Second {
		t.Fatalf("exclusion index on a long wait: %s", time.Since(started))
	}
	if _, err := other.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := l.conn.QueryRow(ctx, "SELECT count(*) FROM docs WHERE title % 'title 7'").Scan(&n); err != nil || n == 0 {
		t.Fatalf("trgm after rebuild: %d %v", n, err)
	}
	l.exec(t, "DROP INDEX docs_addr")
	c = textCheck{}
	if err := c.add(ctx, l.conn, "app"); err != nil || len(c.inetGist) != 0 {
		t.Fatalf("after drop: %+v %v", c, err)
	}
}

func TestClusterNotesLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	var major int
	if err := l.conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int / 10000").Scan(&major); err != nil {
		t.Fatal(err)
	}
	if major >= textMajor {
		t.Skipf("PostgreSQL %d refuses such names itself", major)
	}
	l.exec(t, "CREATE ROLE \"zz_nl\nx\"")
	t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "DROP ROLE IF EXISTS \"zz_nl\nx\"") })
	l.exec(t, "CREATE DATABASE zz_mule ENCODING 'MULE_INTERNAL' LOCALE_PROVIDER libc LOCALE 'C' TEMPLATE template0")
	t.Cleanup(func() { _, _ = l.conn.Exec(context.Background(), "DROP DATABASE IF EXISTS zz_mule") })
	out := &PgMajorCheck{Problems: []string{}, Notes: []string{}}
	if err := clusterNotes(ctx, l.conn, out); err != nil {
		t.Fatal(err)
	}
	if len(out.Problems) != 2 || !strings.Contains(out.Problems[0], "role 'zz_nl") || !strings.Contains(out.Problems[1], "MULE_INTERNAL encoding: zz_mule;") {
		t.Fatalf("problems %q", out.Problems)
	}
	if !slices.ContainsFunc(out.Notes, func(s string) bool { return strings.HasPrefix(s, "JIT is off") }) {
		t.Fatalf("notes %q", out.Notes)
	}
	l.exec(t, "DROP ROLE \"zz_nl\nx\"")
	l.exec(t, "DROP DATABASE zz_mule")
	out = &PgMajorCheck{Problems: []string{}, Notes: []string{}}
	if err := clusterNotes(ctx, l.conn, out); err != nil || len(out.Problems) != 0 {
		t.Fatalf("after drop: %q %v", out.Problems, err)
	}
}

func TestRebuildAfterSwapLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	l.exec(t, "CREATE TABLE swap (t text)")
	l.exec(t, "CREATE INDEX swap_t ON swap (t)")
	row, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := l.svc.connect(ctx, row, l.db)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(other)
	if _, err := other.Exec(ctx, "BEGIN; SELECT 1 FROM public.swap LIMIT 1"); err != nil {
		t.Fatal(err)
	}
	var got []string
	logf := logFunc(func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) })
	b := &indexRebuild{database: l.db, refreshed: true}
	b.add(ctx, l.conn, "SELECT 'swap_t'", logf)
	if b.run(ctx, l.conn, "200ms", false, logf) || !slices.Equal(b.leftovers, []string{"swap_t_ccold"}) {
		t.Fatalf("failed after the swap: %q, left %q", got, b.leftovers)
	}
	if _, err := other.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	got = nil
	if !b.run(ctx, l.conn, "5s", true, logf) || !slices.Equal(got, []string{l.db + ": index swap_t rebuilt"}) {
		t.Fatalf("after the swap: %q", got)
	}
}

func TestUnknownCollationVersionLive(t *testing.T) {
	l := live(t)
	ctx := t.Context()
	name := l.db + "_libc"
	l.exec(t, "CREATE DATABASE "+name+" TEMPLATE template0 LOCALE_PROVIDER libc")
	t.Cleanup(func() {
		_, _ = l.conn.Exec(context.WithoutCancel(ctx), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	row, err := l.svc.row(ctx, l.id)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := l.svc.connect(ctx, row, name)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(conn)
	var known bool
	if err := conn.QueryRow(ctx, "SELECT pg_database_collation_actual_version(oid) IS NOT NULL FROM pg_database WHERE datname = current_database()").Scan(&known); err != nil {
		t.Fatal(err)
	}
	if known {
		t.Skip("libc reports a collation version on this server")
	}
	for _, q := range []string{
		"CREATE TABLE public.notes (s text)", "CREATE INDEX notes_s ON public.notes (s)",
		"UPDATE pg_database SET datcollversion = '1.0' WHERE datname = current_database()",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	logf := logFunc(func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) })
	if b := planRebuild(ctx, conn, name, 19, 20, logf); b != nil || len(got) != 0 {
		t.Fatalf("unknown collation version taken as a change: %+v %q", b, got)
	}
}
