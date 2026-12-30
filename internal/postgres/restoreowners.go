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
	if err := s.giveOwners(ctx, log, r, target, live, run, owners.changes, owners.moved); err != nil {
		return nil, err
	}
	left, err := s.applyGrants(ctx, r, target, run, owners.grants)
	return append(skipped, left...), err
}

func (s *Service) applyGrants(ctx context.Context, r db.PgInstance, target string, run *runLogin, grants []string) (left []skippedSQL, err error) {
	if len(grants) == 0 {
		return nil, nil
	}
	return left, s.withRow(ctx, r, target, func(conn *pgx.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+ident(run.name)); err != nil {
				return sqlErr(err)
			}
			for _, stmt := range grants {
				err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
					_, err := sp.Exec(ctx, stmt)
					return err
				})
				if err == nil {
					continue
				}
				if _, ok := errors.AsType[*pgconn.PgError](err); !ok {
					return err
				}
				left = append(left, skippedSQL{stmt: stmt, reason: sqlErr(err).Error()})
			}
			return nil
		})
	})
}

func (s *Service) giveOwners(ctx context.Context, log Logger, r db.PgInstance, target, live string, run *runLogin, owners []ownerSQL, moved bool) error {
	var names []string
	for _, o := range owners {
		if !slices.Contains(names, o.role) {
			names = append(names, o.role)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return s.withRow(ctx, r, target, func(conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, ownerFacts, names, live, target)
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
			if why != "" {
				log.Logf("warning: objects of %s now belong to %s: %s", name, run.owner, why)
				continue
			}
			mine := slices.DeleteFunc(slices.Clone(owners), func(o ownerSQL) bool { return o.role != name })
			left, err := giveTo(ctx, conn, target, run, facts[i], mine)
			if err != nil {
				log.Logf("warning: objects of %s now belong to %s: %v", name, run.owner, sqlErr(err))
				continue
			}
			log.Logf("%s owns %d objects as in the dump", name, len(mine)-len(left))
			for _, k := range left {
				log.Logf("warning: stays with %s: %s", run.owner, k)
			}
		}
		return nil
	})
}

func giveTo(ctx context.Context, conn *pgx.Conn, target string, run *runLogin, to ownerFact, stmts []ownerSQL) (left []skippedSQL, err error) {
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		grants, err := missingCreate(ctx, tx, target, to.name)
		if err != nil {
			return err
		}
		exec := func(sqls ...string) error {
			for _, q := range sqls {
				if _, err := tx.Exec(ctx, q); err != nil {
					return err
				}
			}
			return nil
		}
		if run.name != "" {
			if err := exec("GRANT " + ident(to.name) + " TO " + ident(run.name)); err != nil {
				return err
			}
		}
		for _, on := range grants {
			if err := exec("GRANT CREATE ON " + on + " TO " + ident(to.name)); err != nil {
				return err
			}
		}
		if run.name != "" {
			if err := exec("SET LOCAL ROLE " + ident(run.name)); err != nil {
				return err
			}
		}
		for _, o := range stmts {
			m := giveOwnerRe.FindStringSubmatch(o.stmt)
			if m == nil {
				left = append(left, skippedSQL{stmt: o.stmt, reason: "the restore does not change the owner of this kind of object"})
				continue
			}
			if err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
				_, err := sp.Exec(ctx, m[1]+" "+ident(to.name))
				return err
			}); err != nil {
				if ctx.Err() != nil {
					return err
				}
				left = append(left, skippedSQL{stmt: o.stmt, reason: sqlErr(err).Error()})
			}
		}
		if err := exec("RESET ROLE"); err != nil {
			return err
		}
		if to.elsewhere {
			kept, err := takeDefiners(ctx, tx, to.name, run.owner)
			if err != nil {
				return err
			}
			left = append(left, kept...)
		}
		return revokeCreate(ctx, tx, grants, to.name)
	})
	return left, err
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
