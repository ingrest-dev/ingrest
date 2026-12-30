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
	if len(owners.changes) == 0 {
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
	if err := s.giveOwners(ctx, log, r, conn, target, live, run, owners.changes, owners.moved); err != nil {
		return nil, err
	}
	if run.name == "" {
		return skipped, nil
	}
	return repeatGrants(ctx, conn, owners.grants, skipped)
}

func execOne(ctx context.Context, conn *pgx.Conn, stmt string) (refused, err error) {
	err = conn.PgConn().ExecParams(ctx, stmt, nil, nil, nil, nil).Read().Err
	if _, ok := errors.AsType[*pgconn.PgError](err); ok && !conn.IsClosed() {
		return sqlErr(err), nil
	}
	return nil, err
}

func repeatGrants(ctx context.Context, conn *pgx.Conn, grants []string, skipped []skippedSQL) ([]skippedSQL, error) {
	repeated := make([]bool, len(skipped))
	var left []skippedSQL
	for _, stmt := range grants {
		refused, err := execOne(ctx, conn, stmt)
		if err != nil {
			return nil, err
		}
		body := strings.TrimSuffix(stmt, ";")
		for i, k := range skipped {
			repeated[i] = repeated[i] || strings.Contains(k.stmt, body)
		}
		if refused != nil {
			left = append(left, skippedSQL{stmt: stmt, reason: refused.Error()})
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

func (s *Service) giveOwners(ctx context.Context, log Logger, r db.PgInstance, conn *pgx.Conn, target, live string, run *runLogin, owners []ownerSQL, moved bool) error {
	var names []string
	for _, o := range owners {
		if !slices.Contains(names, o.role) {
			names = append(names, o.role)
		}
	}
	return s.withRow(ctx, r, target, func(admin *pgx.Conn) error {
		rows, err := admin.Query(ctx, ownerFacts, names, live, target)
		if err != nil {
			return sqlErr(err)
		}
		facts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (f ownerFact, err error) {
			return f, row.Scan(&f.name, &f.wide, &f.here, &f.elsewhere)
		})
		if err != nil {
			return sqlErr(err)
		}
		for _, name := range names {
			i := slices.IndexFunc(facts, func(f ownerFact) bool { return f.name == name })
			why := "it does not exist"
			if i >= 0 {
				why = facts[i].refusal(moved)
			}
			var grants []string
			if why == "" {
				if grants, err = lendCreate(ctx, admin, target, run, name); err != nil {
					why = sqlErr(err).Error()
				}
			}
			if why != "" {
				log.Logf("warning: objects of %s now belong to %s: %s", name, run.owner, why)
				continue
			}
			mine := slices.DeleteFunc(slices.Clone(owners), func(o ownerSQL) bool { return o.role != name })
			left, err := giveTo(ctx, conn, name, mine)
			if err != nil {
				return err
			}
			kept, err := settleOwner(ctx, admin, run, facts[i], grants)
			if err != nil {
				return sqlErr(err)
			}
			left = append(left, kept...)
			log.Logf("%s owns %d objects as in the dump", name, len(mine)-len(left))
			for i, k := range left {
				if i == maxOwnerWarnings {
					log.Logf("warning: %d more objects stay with %s", len(left)-i, run.owner)
					break
				}
				log.Logf("warning: stays with %s: %s", run.owner, k)
			}
		}
		return nil
	})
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

func giveTo(ctx context.Context, conn *pgx.Conn, to string, stmts []ownerSQL) (left []skippedSQL, err error) {
	for _, o := range stmts {
		m := giveOwnerRe.FindStringSubmatch(o.stmt)
		if m == nil {
			left = append(left, skippedSQL{stmt: o.stmt, reason: "the restore does not change the owner of this kind of object"})
			continue
		}
		refused, err := execOne(ctx, conn, m[1]+" "+ident(to))
		if err != nil {
			return nil, err
		}
		if refused != nil {
			left = append(left, skippedSQL{stmt: o.stmt, reason: refused.Error()})
		}
	}
	return left, nil
}

func settleOwner(ctx context.Context, admin *pgx.Conn, run *runLogin, to ownerFact, grants []string) (kept []skippedSQL, err error) {
	err = pgx.BeginFunc(ctx, admin, func(tx pgx.Tx) error {
		if to.elsewhere {
			if kept, err = takeDefiners(ctx, tx, to.name, run.owner); err != nil {
				return err
			}
		}
		return revokeCreate(ctx, tx, grants, to.name)
	})
	return kept, err
}

func missingCreate(ctx context.Context, tx pgx.Tx, target, role string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT format('SCHEMA %I', nspname) FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname <> 'information_schema' AND NOT has_schema_privilege($1::name, oid, 'CREATE')
		UNION ALL SELECT format('DATABASE %I', datname) FROM pg_database WHERE datname = $2 AND NOT has_database_privilege($1::name, oid, 'CREATE')`, role, target)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func revokeCreate(ctx context.Context, tx pgx.Tx, grants []string, role string) error {
	rows, err := tx.Query(ctx, "SELECT format('SCHEMA %I', nspname) FROM pg_namespace WHERE pg_get_userbyid(nspowner) = $1", role)
	if err != nil {
		return err
	}
	own, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, on := range grants {
		if slices.Contains(own, on) {
			continue
		}
		if _, err := tx.Exec(ctx, "REVOKE CREATE ON "+on+" FROM "+ident(role)); err != nil {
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
