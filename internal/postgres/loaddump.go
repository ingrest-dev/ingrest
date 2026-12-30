package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

var (
	extensionEntry = regexp.MustCompile(`^\d+; \d+ \d+ (?:EXTENSION - |COMMENT - EXTENSION )(\S+)`)
	rowSecEntry    = regexp.MustCompile(`^\d+; \d+ \d+ ROW SECURITY `)
	schemaEntry    = regexp.MustCompile(`^\d+; \d+ \d+ SCHEMA - (.+) \S*$`)
	grantEntry     = regexp.MustCompile(`^\d+; \d+ \d+ (?:DEFAULT )?ACL `)
	rowsEntry      = regexp.MustCompile(`^\d+; \d+ \d+ (?:TABLE DATA|BLOBS) `)
	dbNameLine     = regexp.MustCompile(`(?m)^;\s+dbname: (.*?)\r?$`)
	dbEntry        = regexp.MustCompile(`(?m)^\d+; 1262 \d+ DATABASE - (.*?)\r?$`)
)

type dumpSource struct {
	dir, file, format string
}

func (d dumpSource) archive() bool { return d.format == "custom" || d.format == "tar" }

func (s *Service) loadDump(ctx context.Context, log Logger, r db.PgInstance, d dumpSource, target, live, owner string) (skipped []skippedSQL, err error) {
	var (
		exts     []dumpExtension
		toc      string
		dumpedBy int
	)
	if d.archive() {
		if toc, exts, err = s.archiveContents(ctx, r, d); err != nil {
			return nil, err
		}
		dumpedBy = dumpedByMajor([]byte(toc))
	} else if exts, err = d.extensions(); err != nil {
		return nil, err
	}
	schemas, lent, err := s.addExtensions(ctx, log, r, target, owner, exts)
	if err != nil {
		return nil, err
	}
	if len(lent) > 0 {
		defer func() {
			if err != nil {
				return
			}
			err = s.withRow(ctx, r, target, func(conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, wrapperRight("REVOKE", lent, "FROM", owner))
				return sqlErr(err)
			})
		}()
	}
	run, err := s.restoreLogin(ctx, r, target, owner)
	if err != nil {
		return nil, err
	}
	defer func() { s.dropRun(ctx, r, run) }()
	var owners dumpOwners
	if d.archive() && run.name != "" {
		if owners, err = s.archiveOwners(ctx, r, d, toc, owner); err != nil {
			log.Logf("warning: the owners in the dump cannot be read, so all its objects belong to %s: %v", owner, err)
		}
	}
	log.Logf("Restoring as %s, without administrator rights", owner)
	conn, err := s.connectRun(ctx, r, run, target, func(_ *pgconn.PgConn, n *pgconn.Notice) { log.Logf("%s: %s", n.Severity, n.Message) })
	if err != nil {
		return nil, err
	}
	defer closeConn(conn)
	if d.archive() {
		if len(owners.changes) > 0 {
			toc = withoutEntries(toc, grantEntry)
		}
		list, rowSec := restoreLists(toc, schemas)
		if !needsTimeoutStrip(int(r.Major), dumpedBy) {
			closeConn(conn)
			if skipped, err = s.loadLists(ctx, log, r, d, target, run, list, rowSec); err != nil {
				return nil, err
			}
			return s.finishOwners(ctx, log, r, target, live, run, owners, skipped)
		}
		toc = list + rowSec
	}
	src, err := s.openDumpSQL(ctx, log, r, d, toc)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	res, err := runScript(ctx, conn, src, owner, schemas, run.name != "")
	if err != nil {
		return nil, withoutRights(err, owner)
	}
	if !d.archive() {
		owners = res.owners
	}
	return s.finishOwners(ctx, log, r, target, live, run, owners, res.skipped)
}

func (s *Service) restoreLogin(ctx context.Context, r db.PgInstance, target, owner string) (*runLogin, error) {
	run := &runLogin{owner: owner}
	err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		rights, err := rightsOf(ctx, conn, target)
		if err != nil || !rights.adminSuper {
			return err
		}
		run, err = s.newRun(ctx, r, owner, 0)
		return err
	})
	return run, err
}

func (s *Service) loadLists(ctx context.Context, log Logger, r db.PgInstance, d dumpSource, target string, run *runLogin, lists ...string) (skipped []skippedSQL, err error) {
	for _, list := range lists {
		if list == "" {
			continue
		}
		left, err := s.loadArchive(ctx, log, r, d, target, list, run)
		if err != nil {
			return nil, err
		}
		skipped = append(skipped, left...)
	}
	return skipped, nil
}

func (d dumpSource) extensions() ([]dumpExtension, error) {
	src, err := openScript(d.dir, d.file, d.format == "gzip")
	if err != nil {
		return nil, err
	}
	defer src.Close()
	return scriptExtensions(src)
}

func (s *Service) archiveContents(ctx context.Context, r db.PgInstance, d dumpSource) (string, []dumpExtension, error) {
	var toc bytes.Buffer
	if err := s.tool(ctx, r, toolSpec{cmd: []string{"pg_restore", "-l", "/dumps/" + d.file}}, &toc); err != nil {
		return "", nil, fmt.Errorf("read dump contents: %w", err)
	}
	var list strings.Builder
	for line := range strings.Lines(toc.String()) {
		if extensionEntry.MatchString(line) && !strings.Contains(line, "COMMENT") {
			list.WriteString(line)
		}
	}
	if list.Len() == 0 {
		return toc.String(), nil, nil
	}
	name, drop, err := s.writeList(d, list.String())
	if err != nil {
		return "", nil, err
	}
	defer drop()
	var stmts, errs bytes.Buffer
	if err := s.tool(ctx, r, toolSpec{cmd: []string{"pg_restore", "-L", name, "-f", "-", "/dumps/" + d.file}, stdout: &stmts}, &errs); err != nil {
		return "", nil, fmt.Errorf("read the extensions of the dump: %w: %s", err, strings.TrimSpace(errs.String()))
	}
	exts, err := scriptExtensions(&stmts)
	return toc.String(), exts, err
}

func (s *Service) archiveOwners(ctx context.Context, r db.PgInstance, d dumpSource, toc, owner string) (dumpOwners, error) {
	name, drop, err := s.writeList(d, withoutEntries(toc, rowsEntry))
	if err != nil {
		return dumpOwners{}, err
	}
	defer drop()
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	go func() {
		errs := &textx.TailWriter{Max: 4 << 10}
		err := s.tool(ctx, r, toolSpec{cmd: []string{"pg_restore", "-L", name, "-f", "-", "/dumps/" + d.file}, stdout: pw}, errs)
		if err != nil {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(errs.String()))
		}
		_ = pw.CloseWithError(err)
	}()
	owners, err := scriptOwners(pr, owner)
	if err != nil || len(owners.changes) == 0 {
		return owners, err
	}
	var full bytes.Buffer
	if err := s.tool(ctx, r, toolSpec{cmd: []string{"pg_restore", "-l", "-C", "/dumps/" + d.file}}, &full); err != nil {
		return dumpOwners{}, err
	}
	owners.moved = archiveDatabaseOwner(full.String()) != owner
	return owners, nil
}

func withoutEntries(toc string, entry *regexp.Regexp) string {
	var out strings.Builder
	for line := range strings.Lines(toc) {
		if !entry.MatchString(line) {
			out.WriteString(line)
		}
	}
	return out.String()
}

func archiveDatabaseOwner(toc string) string {
	name, entry := dbNameLine.FindStringSubmatch(toc), dbEntry.FindStringSubmatch(toc)
	if name == nil || entry == nil {
		return ""
	}
	owner, ok := strings.CutPrefix(entry[1], name[1]+" ")
	if !ok {
		return ""
	}
	return owner
}

func (s *Service) writeList(d dumpSource, list string) (string, func(), error) {
	name := d.file + "." + randomSuffix() + ".list"
	drop := func() { _ = os.Remove(filepath.Join(d.dir, name)) }
	if err := s.writeOwned(d.dir, name, strings.NewReader(list), 0o600, pgUID, pgUID); err != nil {
		drop()
		return "", nil, err
	}
	return "/dumps/" + name, drop, nil
}

func restoreLists(toc string, schemas []string) (list, rowSecurity string) {
	var out, last strings.Builder
	for line := range strings.Lines(toc) {
		m := schemaEntry.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		switch {
		case rowSecEntry.MatchString(line):
			last.WriteString(line)
		case extensionEntry.MatchString(line), m != nil && slices.Contains(schemas, m[1]):
		default:
			out.WriteString(line)
		}
	}
	return out.String(), last.String()
}

func (s *Service) addExtensions(ctx context.Context, log Logger, r db.PgInstance, target, owner string, exts []dumpExtension) (schemas, lent []string, err error) {
	schemas = []string{"public"}
	if len(exts) == 0 {
		return schemas, nil, nil
	}
	names := make([]string, len(exts))
	for i, e := range exts {
		names[i] = e.name
	}
	log.Logf("Extensions: %s", strings.Join(names, ", "))
	err = s.withRow(ctx, r, target, func(conn *pgx.Conn) error {
		for _, e := range exts {
			if err := createExtensionIn(ctx, conn, e, owner); err != nil {
				return fmt.Errorf("extension %s: %w", e.name, sqlErr(err))
			}
			if e.schema != "" && !slices.Contains(schemas, e.schema) {
				schemas = append(schemas, e.schema)
			}
		}
		if lent, err = lendWrappers(ctx, conn, owner); err != nil {
			log.Logf("The restore cannot lend %s the foreign data wrappers of the dump: %v", owner, sqlErr(err))
			lent = nil
		}
		return sqlErr(openConfigTables(ctx, conn, owner))
	})
	return schemas, lent, err
}

func openConfigTables(ctx context.Context, conn *pgx.Conn, owner string) error {
	rows, err := conn.Query(ctx, `SELECT c.oid::regclass::text FROM pg_extension e JOIN pg_class c ON c.oid = ANY(e.extconfig) WHERE e.extname LIKE 'postgis%' AND c.relkind = 'r'`)
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		return err
	}
	_, err = conn.Exec(ctx, "GRANT SELECT, INSERT ON "+strings.Join(tables, ", ")+" TO "+ident(owner))
	return err
}

func (s *Service) loadArchive(ctx context.Context, log Logger, r db.PgInstance, d dumpSource, target, entries string, run *runLogin) ([]skippedSQL, error) {
	list, drop, err := s.writeList(d, entries)
	if err != nil {
		return nil, err
	}
	defer drop()
	cmd := []string{"pg_restore", "--no-password", "--no-owner", "--role=" + run.owner, "-d", dbConn(target), "-L", list}
	if d.format == "custom" {
		cmd = append(cmd, "--jobs=4")
	}
	log.Logf("%s …", strings.Join(cmd[:3], " "))
	out := &textx.TailWriter{Max: 1 << 20}
	err = s.tool(ctx, r, toolSpec{cmd: append(cmd, "/dumps/"+d.file), login: run}, io.MultiWriter(log, out))
	if err == nil {
		return nil, nil
	}
	te, failed := errors.AsType[*ToolError](err)
	if skipped, ok := skippedCommands(out.String()); ok && failed && te.Code == 1 {
		return skipped, nil
	}
	if refusedRe.MatchString(out.String()) {
		return nil, noRights(err, run.owner)
	}
	return nil, err
}

func (s *Service) openDumpSQL(ctx context.Context, log Logger, r db.PgInstance, d dumpSource, entries string) (io.ReadCloser, error) {
	if !d.archive() {
		return openScript(d.dir, d.file, d.format == "gzip")
	}
	log.Logf("PostgreSQL %d does not know transaction_timeout, which pg_dump 17 and newer set: the restore leaves that line out and runs without parallel jobs", r.Major)
	list, drop, err := s.writeList(d, entries)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		defer drop()
		cmd := []string{"pg_restore", "--no-owner", "-L", list, "-f", "-", "/dumps/" + d.file}
		_ = pw.CloseWithError(s.tool(ctx, r, toolSpec{cmd: cmd, stdout: pw}, log))
	}()
	return pr, nil
}

func withoutRights(err error, owner string) error {
	if se, ok := errors.AsType[*SQLError](err); ok && se.Code == "42501" {
		return noRights(err, owner)
	}
	return err
}

func noRights(err error, owner string) error {
	return fmt.Errorf("%w; the dump is restored with the rights of %s, not of the administrator: take the statement out of the dump, or run it by hand as the administrator in a database restored without it", err, owner)
}

func (s *Service) finishSkipped(ctx context.Context, log Logger, r db.PgInstance, target string, skipped []skippedSQL) error {
	if len(skipped) == 0 {
		return nil
	}
	return s.withRow(ctx, r, target, func(conn *pgx.Conn) error {
		left := 0
		for _, k := range skipped {
			if publicationRe.MatchString(k.stmt) {
				_, err := conn.Exec(ctx, k.stmt)
				if err == nil {
					continue
				}
				k.reason = sqlErr(err).Error()
			}
			left++
			log.Logf("warning: left out: %s", k)
		}
		if left > 0 {
			log.Logf("warning: %d statements of the dump need other roles or administrator rights and were left out; check them and run the ones you need by hand", left)
		}
		return nil
	})
}

func (s *Service) dropPlainOwner(ctx context.Context, r db.PgInstance, name string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "DROP ROLE "+ident(name))
		return sqlErr(err)
	}); err != nil {
		slog.Warn("owner role of a failed restore stays", "instance", r.ID, "role", name, "err", err)
	}
}
