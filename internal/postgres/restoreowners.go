package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const maxOwnerWarnings = 100

const qualifiedPattern = identPattern + `\s*\.\s*` + identPattern

var (
	giveOwnerRe = regexp.MustCompile(`(?is)^(ALTER\s+(?:(?:TABLE|SEQUENCE|VIEW|MATERIALIZED\s+VIEW|FOREIGN\s+TABLE|TYPE|DOMAIN)\s+(?:ONLY\s+)?` + qualifiedPattern +
		`|(?:FUNCTION|PROCEDURE|AGGREGATE)\s+` + qualifiedPattern + `\s*\([^;]*\)|SCHEMA\s+` + identPattern + `|LARGE\s+OBJECT\s+\d+)\s+OWNER\s+TO)\s+` + identPattern + `\s*;?$`)
	giveSchemaRe = regexp.MustCompile(`(?i)^ALTER\s+SCHEMA\s`)
	goneCodes    = []string{"3F000", "42883", "42P01"}
	dumpWrappers = []string{"postgres_fdw", "dblink_fdw"}
)

const ownerFacts = `WITH known AS (SELECT oid, datdba, datname = $2 AS live FROM pg_database WHERE datname IN ($2, $3)),
	named AS (SELECT oid, rolname FROM pg_roles WHERE rolname = ANY($1)),
	uses AS (SELECT refobjid AS role, dbid, classid, objid, deptype FROM pg_shdepend WHERE refclassid = 'pg_authid'::regclass)
SELECT o.rolname::text,
	EXISTS (SELECT 1 FROM pg_roles m WHERE pg_has_role(o.oid, m.oid, 'MEMBER') AND (m.rolsuper OR m.rolcreaterole OR m.rolreplication OR m.rolbypassrls OR m.rolname ~ '^pg_' AND m.rolname <> 'pg_database_owner')),
	EXISTS (SELECT 1 FROM known k WHERE k.live AND (k.datdba = o.oid OR EXISTS (SELECT 1 FROM uses u WHERE u.role = o.oid AND u.dbid = k.oid AND u.deptype = 'o'))),
	EXISTS (SELECT 1 FROM pg_roles m JOIN uses u ON u.role = m.oid WHERE pg_has_role(o.oid, m.oid, 'MEMBER')
		AND NOT EXISTS (SELECT 1 FROM known k WHERE u.dbid = k.oid OR u.dbid = 0 AND u.classid = 'pg_database'::regclass AND u.objid = k.oid))
FROM named o`

type ownerFact struct {
	name                  string
	wide, here, elsewhere bool
}

func (f ownerFact) refusal(moved bool) string {
	switch {
	case f.wide:
		return "it has more rights than an ordinary role"
	case f.elsewhere && !f.here:
		return "it is used by other databases and owns nothing in this one"
	case moved && !f.here:
		return "it owns nothing in this database, and the dump comes from a database with another owner"
	}
	return ""
}

func (s *Service) finishOwners(ctx context.Context, log Logger, r db.PgInstance, target, live string, run *runLogin, owners dumpOwners, skipped []skippedSQL) ([]skippedSQL, error) {
	if len(owners.changes) == 0 && !owners.check {
		return skipped, nil
	}
	conn, err := s.connectRun(ctx, r, run, target, nil)
	if err != nil {
		return nil, err
	}
	defer closeConn(conn)
	as := "NONE"
	if run.name != "" {
		as = ident(run.name)
	}
	for _, q := range []string{"SET ROLE " + as, "SET synchronous_commit = off"} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return nil, sqlErr(err)
		}
	}
	lost, err := owners.recode(ctx, conn, run.owner)
	if err != nil {
		return nil, sqlErr(err)
	}
	skipped = append(skipped, lost...)
	changed, err := s.giveOwners(ctx, log, r, conn, target, live, run, owners.changes, owners.moved)
	if err != nil {
		return nil, err
	}
	if run.name == "" && !changed {
		return skipped, nil
	}
	if skipped, err = repeatGrants(ctx, conn, owners.grants, skipped); err != nil {
		return nil, err
	}
	return skipped, s.leaveOwners(ctx, r, target, run)
}

func (s *Service) leaveOwners(ctx context.Context, r db.PgInstance, target string, run *runLogin) error {
	if run.name == "" {
		return nil
	}
	return s.withRow(ctx, r, target, func(conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, "SELECT DISTINCT pg_get_userbyid(m.roleid)::text FROM pg_auth_members m JOIN pg_roles u ON u.oid = m.member WHERE u.rolname = $1", run.name)
		if err != nil {
			return sqlErr(err)
		}
		roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return sqlErr(err)
		}
		for _, role := range roles {
			if role == run.owner {
				continue
			}
			if _, err := conn.Exec(ctx, "REVOKE "+ident(role)+" FROM "+ident(run.name)); err != nil {
				return sqlErr(err)
			}
		}
		return nil
	})
}

func setEncoding(ctx context.Context, conn *pgx.Conn, name string) error {
	_, err := conn.Exec(ctx, "SELECT pg_catalog.set_config('client_encoding', $1, false)", name)
	return err
}

func (d *dumpOwners) recode(ctx context.Context, conn *pgx.Conn, owner string) (lost []skippedSQL, err error) {
	if d.encoding == "" || strings.EqualFold(d.encoding, serverEncoding(conn)) {
		return nil, nil
	}
	if err = setEncoding(ctx, conn, d.encoding); err != nil {
		return nil, err
	}
	for i, o := range d.changes {
		if d.changes[i], err = o.recoded(ctx, conn); err != nil {
			return nil, err
		}
	}
	d.changes = slices.DeleteFunc(d.changes, func(o ownerSQL) bool { return o.role == owner })
	var grants []grantSQL
	for _, g := range d.grants {
		text, err := recoded(ctx, conn, g.runs[0], serverEncoding(conn))
		if unreadable(err) {
			lost = append(lost, skippedSQL{stmt: g.stmt, reason: sqlErr(err).Error()})
			continue
		}
		if err != nil {
			return nil, err
		}
		g.runs = []string{text}
		grants = append(grants, g)
	}
	d.grants = grants
	return lost, setEncoding(ctx, conn, serverEncoding(conn))
}

func execOne(ctx context.Context, conn *pgx.Conn, stmt string, args ...string) (refused *pgconn.PgError, err error) {
	values := make([][]byte, len(args))
	for i, a := range args {
		values[i] = []byte(a)
	}
	_ = takeRefusal(conn.PgConn())
	err = conn.PgConn().ExecParams(ctx, stmt, values, nil, nil, nil).Read().Err
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && !conn.IsClosed() {
		return pe, nil
	}
	return takeRefusal(conn.PgConn()), err
}

func repeatGrants(ctx context.Context, conn *pgx.Conn, grants []grantSQL, skipped []skippedSQL) ([]skippedSQL, error) {
	repeated := make([]bool, len(skipped))
	var left []skippedSQL
	path := ""
	for _, g := range grants {
		refused, err := repeatGrant(ctx, conn, g, &path)
		if err != nil {
			return nil, err
		}
		body, known := strings.TrimSuffix(g.stmt, ";"), false
		for i, k := range skipped {
			if strings.Contains(k.stmt, body) {
				known = true
				repeated[i] = repeated[i] || !g.wide
			}
		}
		if refused != nil && (!g.wide || !known) {
			left = append(left, skippedSQL{stmt: g.stmt, reason: refused.Message})
		}
	}
	var out []skippedSQL
	for i, k := range skipped {
		if !repeated[i] {
			out = append(out, k)
		}
	}
	return append(out, left...), nil
}

func repeatGrant(ctx context.Context, conn *pgx.Conn, g grantSQL, path *string) (first *pgconn.PgError, err error) {
	if g.path != "" && g.path != *path {
		if first, err = execOne(ctx, conn, "SELECT pg_catalog.set_config('search_path', $1, false)", g.path); first != nil || err != nil {
			return first, err
		}
		*path = g.path
	}
	for _, stmt := range g.runs {
		refused, err := execOne(ctx, conn, stmt)
		if err != nil {
			return nil, err
		}
		if refused != nil && first == nil && (!g.wide || !slices.Contains(goneCodes, refused.Code)) {
			first = refused
		}
	}
	return first, nil
}

func (s *Service) giveOwners(ctx context.Context, log Logger, r db.PgInstance, conn *pgx.Conn, target, live string, run *runLogin, owners []ownerSQL, moved bool) (changed bool, err error) {
	var names []string
	for _, o := range owners {
		if !slices.Contains(names, o.role) {
			names = append(names, o.role)
		}
	}
	err = s.withRow(ctx, r, target, func(admin *pgx.Conn) error {
		rows, err := admin.Query(ctx, ownerFacts, names, live, target)
		if err != nil {
			return sqlErr(err)
		}
		facts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (f ownerFact, err error) {
			return f, row.Scan(&f.name, &f.wide, &f.here, &f.elsewhere)
		})
		if unreadable(err) {
			log.Logf("warning: all objects belong to %s: the names of the owners cannot be read in the encoding of the database: %v", run.owner, sqlErr(err))
			return nil
		}
		if err != nil {
			return sqlErr(err)
		}
		var gifts []*ownerGift
		for _, name := range names {
			i := slices.IndexFunc(facts, func(f ownerFact) bool { return f.name == name })
			why := "it does not exist"
			if i >= 0 {
				why = facts[i].refusal(moved)
			}
			g := &ownerGift{role: name}
			if why == "" {
				if g.lent, err = lendCreate(ctx, admin, target, run, name); err != nil {
					why = sqlErr(err).Error()
				}
			}
			if why != "" {
				log.Logf("warning: objects of %s now belong to %s: %s", name, run.owner, why)
				continue
			}
			g.elsewhere = facts[i].elsewhere
			for _, o := range owners {
				switch {
				case o.role != name:
				case giveSchemaRe.MatchString(o.stmt):
					g.schemas = append(g.schemas, o)
				default:
					g.objects = append(g.objects, o)
				}
			}
			gifts = append(gifts, g)
		}
		changed, err = handOver(ctx, log, admin, conn, run, gifts)
		return err
	})
	return changed, err
}

type ownerGift struct {
	role             string
	elsewhere        bool
	objects, schemas []ownerSQL
	lent             []string
	left             []skippedSQL
	changed          bool
}

func handOver(ctx context.Context, log Logger, admin, conn *pgx.Conn, run *runLogin, gifts []*ownerGift) (changed bool, err error) {
	onDatabase := func(on string) bool { return strings.HasPrefix(on, "DATABASE ") }
	for _, g := range gifts {
		if err := g.give(ctx, conn, g.objects); err != nil {
			return false, err
		}
		if !g.elsewhere {
			continue
		}
		err := pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
			kept, err := takeDefiners(ctx, tx, g.role, run.owner)
			g.left = append(g.left, kept...)
			return err
		})
		if err != nil {
			return false, fmt.Errorf("take back the SECURITY DEFINER functions of %s: %w", g.role, sqlErr(err))
		}
	}
	for _, g := range gifts {
		if err := revokeCreate(ctx, admin, slices.DeleteFunc(slices.Clone(g.lent), onDatabase), g.role); err != nil {
			return false, sqlErr(err)
		}
	}
	for _, g := range gifts {
		if err := g.give(ctx, conn, g.schemas); err != nil {
			return false, err
		}
		if i := slices.IndexFunc(g.lent, onDatabase); i >= 0 {
			if err := revokeCreate(ctx, admin, g.lent[i:i+1], g.role); err != nil {
				return false, sqlErr(err)
			}
		}
		count := len(g.objects) + len(g.schemas) - len(g.left)
		changed = changed || g.changed
		log.Logf("%s owns %d objects as in the dump", g.role, count)
		for i, k := range g.left {
			if i == maxOwnerWarnings {
				log.Logf("warning: %d more objects stay with %s", len(g.left)-i, run.owner)
				break
			}
			log.Logf("warning: stays with %s: %s", run.owner, k)
		}
	}
	return changed, nil
}

func lendCreate(ctx context.Context, admin *pgx.Conn, target string, run *runLogin, to string) (grants []string, err error) {
	err = pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
		if grants, err = missingCreate(ctx, tx, target, to); err != nil {
			return err
		}
		if run.name != "" {
			if _, err := tx.Exec(ctx, "GRANT "+ident(to)+" TO "+ident(run.name)); err != nil {
				return err
			}
		}
		for _, on := range grants {
			if _, err := tx.Exec(ctx, "GRANT CREATE ON "+on+" TO "+ident(to)); err != nil {
				return err
			}
		}
		return nil
	})
	return grants, err
}

func (g *ownerGift) give(ctx context.Context, conn *pgx.Conn, stmts []ownerSQL) error {
	for _, o := range stmts {
		m := giveOwnerRe.FindStringSubmatch(o.stmt)
		if m == nil {
			g.left = append(g.left, skippedSQL{stmt: o.stmt, reason: "the restore does not change the owner of this kind of object"})
			continue
		}
		refused, err := execOne(ctx, conn, m[1]+" "+ident(g.role))
		if err != nil {
			return err
		}
		if refused != nil {
			g.left = append(g.left, skippedSQL{stmt: o.stmt, reason: sqlErr(refused).Error()})
			continue
		}
		g.changed = true
	}
	return nil
}

func missingCreate(ctx context.Context, tx pgx.Tx, target, role string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT format('SCHEMA %I', nspname) FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' AND NOT has_schema_privilege($1::name, oid, 'CREATE')
		UNION ALL SELECT format('DATABASE %I', datname) FROM pg_database WHERE datname = $2 AND NOT has_database_privilege($1::name, oid, 'CREATE')`, role, target)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func revokeCreate(ctx context.Context, admin *pgx.Conn, grants []string, role string) error {
	for _, on := range grants {
		if _, err := admin.Exec(ctx, "REVOKE CREATE ON "+on+" FROM "+ident(role)); err != nil {
			return err
		}
	}
	return nil
}

func takeDefiners(ctx context.Context, tx pgx.Tx, role, owner string) ([]skippedSQL, error) {
	rows, err := tx.Query(ctx, "SELECT oid::regprocedure::text FROM pg_proc WHERE prosecdef AND pg_get_userbyid(proowner) = $1 ORDER BY 1", role)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []skippedSQL
	for _, n := range names {
		if _, err := tx.Exec(ctx, "ALTER ROUTINE "+n+" OWNER TO "+ident(owner)); err != nil {
			return nil, err
		}
		out = append(out, skippedSQL{stmt: "ALTER ROUTINE " + n + " OWNER TO " + ident(role), reason: "it runs with the rights of its owner, and " + role + " is used by other databases"})
	}
	return out, nil
}

func lendWrappers(ctx context.Context, conn *pgx.Conn, owner string) ([]string, error) {
	rows, err := conn.Query(ctx, "SELECT fdwname::text FROM pg_foreign_data_wrapper WHERE fdwname = ANY($1) AND NOT has_foreign_data_wrapper_privilege($2::name, oid, 'USAGE')", dumpWrappers, owner)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) == 0 {
		return nil, err
	}
	for i := range names {
		names[i] = ident(names[i])
	}
	_, err = conn.Exec(ctx, wrapperRight("GRANT", names, "TO", owner))
	return names, err
}

func wrapperRight(verb string, names []string, dir, owner string) string {
	return fmt.Sprintf("%s USAGE ON FOREIGN DATA WRAPPER %s %s %s", verb, strings.Join(names, ", "), dir, ident(owner))
}
