package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const textMajor = 19

var (
	reindexLockTimeout  = "30s"
	reindexRetryTimeout = "10min"
)

func crossesInto19(from, to int) bool {
	return from < textMajor && to >= textMajor
}

const userIndexes = `FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND c.relpersistence <> 't'`

const inetGistQuery = `SELECT i.indexrelid::regclass::text ` + userIndexes + `
  AND EXISTS (SELECT 1 FROM pg_opclass o WHERE o.oid = ANY (i.indclass::oid[]) AND o.opcname IN ('gist_inet_ops', 'gist_cidr_ops'))
ORDER BY 1`

const textIndexQuery = `SELECT i.indexrelid::regclass::text ` + userIndexes + `
  AND (EXISTS (SELECT 1 FROM pg_opclass o WHERE o.oid = ANY (i.indclass::oid[])
    AND (o.opcname IN ('gin_trgm_ops', 'gist_trgm_ops') OR o.opcintype = 'pg_catalog.tsvector'::regtype))
  OR EXISTS (SELECT 1 FROM pg_depend d
    JOIN pg_proc p ON p.oid = d.refobjid AND p.proname IN ('dmetaphone', 'dmetaphone_alt', 'soundex', 'metaphone', 'difference')
    JOIN pg_depend e ON e.classid = 'pg_proc'::regclass AND e.objid = p.oid AND e.deptype = 'e'
    JOIN pg_extension x ON x.oid = e.refobjid AND x.extname = 'fuzzystrmatch'
    WHERE d.classid = 'pg_class'::regclass AND d.objid = i.indexrelid AND d.refclassid = 'pg_proc'::regclass))
ORDER BY 1`

const tsvectorColumnQuery = `SELECT format('%s.%I', a.attrelid::regclass, a.attname)
FROM pg_attribute a
JOIN pg_class c ON c.oid = a.attrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE a.atttypid = 'pg_catalog.tsvector'::regtype AND a.attnum > 0 AND NOT a.attisdropped AND c.relkind IN ('r', 'p')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
ORDER BY 1`

const newlineNamesQuery = `SELECT 'database ' || quote_literal(datname) FROM pg_database WHERE datname ~ '[\r\n]'
UNION ALL SELECT 'role ' || quote_literal(rolname) FROM pg_roles WHERE rolname ~ '[\r\n]'
UNION ALL SELECT 'tablespace ' || quote_literal(spcname) FROM pg_tablespace WHERE spcname ~ '[\r\n]'`

const muleQuery = `SELECT datname FROM pg_database WHERE encoding = pg_char_to_encoding('MULE_INTERNAL') ORDER BY 1`

const settingsQuery = `SELECT name, setting FROM pg_settings
WHERE name IN ('max_locks_per_transaction', 'io_workers') AND source NOT IN ('default', 'override')`

type textCheck struct {
	inetGist   []string
	textIdx    int
	tsvColumns []string
}

func firstColumn(ctx context.Context, conn *pgx.Conn, q string) ([]string, error) {
	rows, err := conn.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (c *textCheck) add(ctx context.Context, conn *pgx.Conn, database string) error {
	inet, err := firstColumn(ctx, conn, inetGistQuery)
	if err != nil {
		return err
	}
	for _, n := range inet {
		c.inetGist = append(c.inetGist, database+": "+n)
	}
	idx, err := firstColumn(ctx, conn, textIndexQuery)
	if err != nil {
		return err
	}
	c.textIdx += len(idx)
	cols, err := firstColumn(ctx, conn, tsvectorColumnQuery)
	if err != nil {
		return err
	}
	for _, n := range cols {
		c.tsvColumns = append(c.tsvColumns, database+": "+n)
	}
	return nil
}

const listMax = 5

func shortList(items []string) string {
	if len(items) <= listMax {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:listMax], ", ") + fmt.Sprintf(" and %d more", len(items)-listMax)
}

func (c *textCheck) apply(out *PgMajorCheck) {
	if len(c.inetGist) > 0 {
		out.Problems = append(out.Problems, fmt.Sprintf("PostgreSQL %d refuses btree_gist indexes on inet or cidr columns: %s; recreate them with the built-in GiST inet_ops first", textMajor, shortList(c.inetGist)))
	}
	if c.textIdx > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("pg_trgm, full text search and fuzzystrmatch indexes are rebuilt after the upgrade (%d): PostgreSQL %d handles their characters differently, so searches through them can miss or add rows until the rebuild ends", c.textIdx, textMajor))
	}
	if len(c.tsvColumns) > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("Stored tsvector values keep the old word splitting until recomputed: %s", shortList(c.tsvColumns)))
	}
}

func clusterNotes(ctx context.Context, conn *pgx.Conn, out *PgMajorCheck) error {
	names, err := firstColumn(ctx, conn, newlineNamesQuery)
	if err != nil {
		return err
	}
	if len(names) > 0 {
		out.Problems = append(out.Problems, fmt.Sprintf("PostgreSQL %d refuses names with line breaks: %s; rename them first", textMajor, shortList(names)))
	}
	mule, err := firstColumn(ctx, conn, muleQuery)
	if err != nil {
		return err
	}
	if len(mule) > 0 {
		out.Problems = append(out.Problems, fmt.Sprintf("PostgreSQL %d drops the MULE_INTERNAL encoding: %s; dump these databases and restore them as UTF8 first", textMajor, shortList(mule)))
	}
	rows, err := conn.Query(ctx, settingsQuery)
	if err != nil {
		return err
	}
	type kv struct{ name, value string }
	set, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (kv, error) {
		var v kv
		return v, r.Scan(&v.name, &v.value)
	})
	if err != nil {
		return err
	}
	for _, v := range set {
		switch v.name {
		case "max_locks_per_transaction":
			if n, err := strconv.Atoi(v.value); err == nil {
				out.Notes = append(out.Notes, fmt.Sprintf("max_locks_per_transaction %d becomes %d: PostgreSQL %d counts locks in half the space, the capacity stays the same", n, 2*n, textMajor))
			}
		case "io_workers":
			out.Notes = append(out.Notes, fmt.Sprintf("io_workers is gone in PostgreSQL %d (io_min_workers and io_max_workers replace it); the setting is dropped", textMajor))
		}
	}
	out.Notes = append(out.Notes, fmt.Sprintf("JIT is off by default in PostgreSQL %d; turn on jit for heavy analytic queries", textMajor))
	return nil
}

const collatedIndexQuery = `SELECT i.indexrelid::regclass::text ` + userIndexes + `
  AND EXISTS (SELECT 1 FROM unnest(i.indcollation::oid[]) AS k(oid) JOIN pg_collation pc ON pc.oid = k.oid
    WHERE pc.collprovider IN ('d', 'i', 'c') AND pc.collname NOT IN ('C', 'POSIX'))
ORDER BY 1`

const exclusionIndexQuery = `SELECT i.indexrelid::regclass::text ` + userIndexes + ` AND i.indisexclusion`

const leftoverIndexQuery = `SELECT i.indexrelid::regclass::text ` + userIndexes + ` AND NOT i.indisvalid AND c.relname ~ '_cc(new|old)[0-9]*$'`

const staleDatabaseQuery = `SELECT coalesce(datcollversion, '') || ' to ' || coalesce(pg_database_collation_actual_version(oid), '')
FROM pg_database WHERE datname = current_database() AND datcollversion IS DISTINCT FROM pg_database_collation_actual_version(oid)`

const staleCollationQuery = `SELECT oid::regcollation::text FROM pg_collation
WHERE collprovider IN ('i', 'c') AND collversion IS DISTINCT FROM pg_collation_actual_version(oid) ORDER BY 1`

type indexRebuild struct {
	database  string
	names     []string
	exclusion []string
	changed   []string
	colls     []string
	leftovers []string
	refreshed bool
	oids      map[string]uint32
}

const indexNameQuery = `SELECT indexrelid::regclass::text FROM pg_index WHERE indexrelid = $1`

func (b *indexRebuild) add(ctx context.Context, conn *pgx.Conn, q string, log Logger) {
	rows, err := conn.Query(ctx, "SELECT q.n, to_regclass(q.n)::oid FROM ("+q+") q(n)")
	if err == nil {
		var name string
		var oid *uint32
		_, err = pgx.ForEachRow(rows, []any{&name, &oid}, func() error {
			if oid != nil && !slices.Contains(b.names, name) {
				b.names = append(b.names, name)
				if b.oids == nil {
					b.oids = map[string]uint32{}
				}
				b.oids[name] = *oid
			}
			return nil
		})
	}
	if err != nil {
		log.Logf("%s: indexes: %v", b.database, err)
	}
}

func planRebuild(ctx context.Context, conn *pgx.Conn, database string, oldMajor, newMajor int, log Logger) *indexRebuild {
	b := &indexRebuild{database: database}
	if crossesInto19(oldMajor, newMajor) {
		b.add(ctx, conn, textIndexQuery, log)
	}
	b.changed, _ = firstColumn(ctx, conn, staleDatabaseQuery)
	b.colls, _ = firstColumn(ctx, conn, staleCollationQuery)
	if len(b.changed) > 0 || len(b.colls) > 0 {
		log.Logf("%s: the ICU library changed (collation version %s): indexes on text are rebuilt", database, strings.Join(append(slices.Clone(b.changed), b.colls...), ", "))
		b.add(ctx, conn, collatedIndexQuery, log)
	} else if len(b.names) == 0 {
		return nil
	}
	if len(b.names) > 0 {
		b.exclusion, _ = firstColumn(ctx, conn, exclusionIndexQuery)
	}
	return b
}

func (b *indexRebuild) run(ctx context.Context, conn *pgx.Conn, lockTimeout string, final bool, log Logger) bool {
	if _, err := conn.Exec(ctx, "SET lock_timeout = "+literal(lockTimeout)); err != nil {
		log.Logf("%s: indexes: %v", b.database, err)
		return false
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "RESET lock_timeout") }()
	b.leftovers = dropLeftovers(ctx, conn, b.leftovers)
	var left []string
	for i, name := range b.names {
		excl := slices.Contains(b.exclusion, name)
		timeout, tries := lockTimeout, 3
		if final {
			tries = 1
			if excl {
				timeout = reindexLockTimeout
			}
		}
		cur, gone, err := b.rebuild(ctx, conn, name, timeout, excl, tries)
		switch {
		case gone:
			log.Logf("%s: index %s was dropped meanwhile", b.database, cur)
			continue
		case err == nil:
			log.Logf("%s: index %s rebuilt", b.database, cur)
			continue
		case final && excl:
			log.Logf("%s: rebuild index %s: %v; run REINDEX INDEX %s later", b.database, cur, err, cur)
		case final:
			log.Logf("%s: rebuild index %s: %v; run REINDEX INDEX CONCURRENTLY %s later", b.database, cur, err, cur)
		default:
			log.Logf("%s: rebuild index %s: %v; tried again later", b.database, cur, err)
		}
		left = append(left, name)
		if final && !excl && lockBusy(err) && i+1 < len(b.names) {
			rest := b.names[i+1:]
			left = append(left, rest...)
			log.Logf("%s: not tried while the database stays busy, rebuild them later: %s", b.database, strings.Join(rest, ", "))
			break
		}
	}
	b.names = left
	if final && len(b.leftovers) > 0 {
		log.Logf("%s: unfinished index copies are left, drop them with DROP INDEX CONCURRENTLY: %s", b.database, strings.Join(b.leftovers, ", "))
	}
	if len(b.names) == 0 && !b.refreshed {
		b.refreshed = true
		b.refresh(ctx, conn, log)
	}
	return len(b.names) == 0 && len(b.leftovers) == 0
}

func (b *indexRebuild) rebuild(ctx context.Context, conn *pgx.Conn, name, timeout string, excl bool, tries int) (string, bool, error) {
	cur, ok, err := indexName(ctx, conn, b.oids[name])
	if err != nil || !ok {
		return name, err == nil, err
	}
	if _, err = conn.Exec(ctx, "SET lock_timeout = "+literal(timeout)); err != nil {
		return cur, false, err
	}
	stuck, err := reindex(ctx, conn, cur, excl, tries)
	b.leftovers = append(b.leftovers, stuck...)
	if err != nil {
		var now *uint32
		if e := conn.QueryRow(ctx, "SELECT to_regclass($1)::oid", cur).Scan(&now); e == nil {
			if now == nil {
				return cur, true, nil
			}
			b.oids[name] = *now
		}
	}
	return cur, false, err
}

func indexName(ctx context.Context, conn *pgx.Conn, oid uint32) (string, bool, error) {
	var name string
	err := conn.QueryRow(ctx, indexNameQuery, oid).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

func (b *indexRebuild) refresh(ctx context.Context, conn *pgx.Conn, log Logger) {
	if len(b.changed) > 0 {
		if _, err := conn.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{b.database}.Sanitize()+" REFRESH COLLATION VERSION"); err != nil {
			log.Logf("%s: collation version: %v", b.database, err)
		}
	}
	for _, c := range b.colls {
		if _, err := conn.Exec(ctx, "ALTER COLLATION "+c+" REFRESH VERSION"); err != nil {
			log.Logf("%s: collation %s: %v", b.database, c, err)
		}
	}
}

func lockBusy(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "55P03"
}

func reindex(ctx context.Context, conn *pgx.Conn, name string, exclusion bool, tries int) ([]string, error) {
	stmt := "REINDEX INDEX CONCURRENTLY "
	if exclusion {
		stmt = "REINDEX INDEX "
	}
	var err error
	for range tries {
		var before []string
		if !exclusion {
			if before, err = firstColumn(ctx, conn, leftoverIndexQuery); err != nil {
				return nil, err
			}
		}
		if _, err = conn.Exec(ctx, stmt+name); err == nil {
			return nil, nil
		}
		if !exclusion {
			if stuck := dropLeftovers(ctx, conn, newLeftovers(ctx, conn, before)); len(stuck) > 0 {
				return stuck, err
			}
		}
		if !lockBusy(err) {
			return nil, err
		}
	}
	return nil, err
}

func newLeftovers(ctx context.Context, conn *pgx.Conn, before []string) []string {
	after, _ := firstColumn(ctx, conn, leftoverIndexQuery)
	var out []string
	for _, n := range after {
		if !slices.Contains(before, n) {
			out = append(out, n)
		}
	}
	return out
}

func dropLeftovers(ctx context.Context, conn *pgx.Conn, names []string) []string {
	var stuck []string
	for _, n := range names {
		if _, err := conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+n); err != nil {
			stuck = append(stuck, n)
		}
	}
	return stuck
}
