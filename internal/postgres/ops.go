package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

func literal(v string) string {
	quoted := "'" + strings.ReplaceAll(v, "'", "''") + "'"
	if strings.Contains(v, `\`) {
		return "E" + strings.ReplaceAll(quoted, `\`, `\\`)
	}
	return quoted
}

type SQLError struct {
	Msg  string
	Code string
}

func (e *SQLError) Error() string { return e.Msg }

func (e *SQLError) Is(target error) bool {
	return target == ErrMissing && (e.Code == "3D000" || e.Code == "42704")
}

type ExecError struct{ Msg string }

func (e *ExecError) Error() string { return e.Msg }

func sqlErr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		msg := pe.Message
		if pe.Detail != "" {
			msg += ": " + pe.Detail
		}
		return &SQLError{Msg: msg, Code: pe.Code}
	}
	return err
}

func (s *Service) Databases(ctx context.Context, id string) ([]PgDatabase, error) {
	var out []PgDatabase
	var inst db.PgInstance
	err := s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		inst = r
		rows, err := conn.Query(ctx, `SELECT d.datname, pg_get_userbyid(d.datdba), CASE WHEN has_database_privilege(d.datname, 'CONNECT') THEN pg_database_size(d.datname) ELSE 0 END,
			(SELECT count(*) FROM pg_stat_activity a WHERE a.datname = d.datname), d.datconnlimit, pg_encoding_to_char(d.encoding), d.datcollate
			FROM pg_database d WHERE NOT d.datistemplate AND d.datallowconn ORDER BY d.datname`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PgDatabase, error) {
			var d PgDatabase
			err := row.Scan(&d.Name, &d.Owner, &d.Size, &d.Conns, &d.ConnLimit, &d.Encoding, &d.Collate)
			d.System = d.Name == r.Dbname
			d.Extensions = []string{}
			return d, err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if len(out) > 50 {
			break
		}
		_ = s.with(ctx, id, out[i].Name, func(conn *pgx.Conn, _ db.PgInstance) error {
			rows, err := conn.Query(ctx, "SELECT extname FROM pg_extension WHERE extname <> 'plpgsql' ORDER BY extname")
			if err != nil {
				return err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err == nil {
				out[i].Extensions = names
			}
			return err
		})
	}
	dumps, err := s.deps.Store.Q.ListPgDumps(ctx, db.ListPgDumpsParams{InstanceID: inst.ID, Limit: 500})
	if err != nil {
		return nil, err
	}
	for i := range out {
		for _, d := range dumps {
			if d.Database == out[i].Name {
				t := d.CreatedAt
				out[i].LastDump, out[i].DumpStatus = &t, d.Status
				break
			}
		}
	}
	return out, nil
}

func (s *Service) CreateDatabase(ctx context.Context, id string, in PgDatabaseInput) (*PgCredentials, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, err
	}
	if err := validDBName("name", in.Name); err != nil {
		return nil, err
	}
	for i, e := range in.Extensions {
		if !slices.Contains(Extensions, e) {
			return nil, invalid(fmt.Sprintf("extensions[%d]", i), "unsupported extension %s", e)
		}
	}
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return nil, err
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	creds := &PgCredentials{Database: in.Name, Role: in.Owner}
	err = s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) (failed error) {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", in.Name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return invalid("name", "database %s exists", in.Name)
		}
		if creds.Role == "" {
			creds.Role = in.Name
			if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", in.Name).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return invalid("owner", "role %s exists; choose it as the owner", in.Name)
			}
			creds.Password = generatePassword()
			secret, err := passwordClause(creds.Password)
			if err != nil {
				return err
			}
			if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD %s", ident(creds.Role), secret)); err != nil {
				return sqlErr(err)
			}
			defer s.dropNewRole(ctx, conn, r.ID, creds.Role, &failed)
			if err := s.storeSecret(ctx, r.ID, creds.Role, creds.Password); err != nil {
				return err
			}
		} else if err := validRole(ctx, conn, "owner", creds.Role); err != nil {
			return err
		}
		var su bool
		if err := conn.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&su); err != nil {
			return err
		}
		if !su && creds.Role != r.Username {
			if _, err := conn.Exec(ctx, fmt.Sprintf("GRANT %s TO CURRENT_USER", ident(creds.Role))); err != nil {
				return sqlErr(err)
			}
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER %s CONNECTION LIMIT %d", ident(in.Name), ident(creds.Role), connLimit(in.ConnLimit))); err != nil {
			return sqlErr(err)
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", ident(in.Name))); err != nil {
			creds.Warning = fmt.Sprintf("the database is open to every role: %v", sqlErr(err))
		}
		return nil
	})
	unlock()
	if err != nil {
		return nil, err
	}
	if len(in.Extensions) > 0 {
		err = s.with(ctx, id, in.Name, func(conn *pgx.Conn, _ db.PgInstance) error {
			for _, e := range in.Extensions {
				if _, err := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+ident(e)); err != nil {
					return fmt.Errorf("extension %s: %w", e, sqlErr(err))
				}
			}
			return nil
		})
		if err != nil {
			creds.Warning = strings.TrimPrefix(creds.Warning+"; "+err.Error(), "; ")
		}
	}
	return creds, nil
}

func (s *Service) dropNewRole(ctx context.Context, conn *pgx.Conn, instance, role string, failed *error) {
	if *failed == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if _, err := conn.Exec(ctx, "DROP ROLE "+ident(role)); err != nil {
		store.LogErr("drop new role", err)
		return
	}
	store.LogErr("drop role password", s.deps.Store.Q.DeletePgSecret(ctx, db.DeletePgSecretParams{InstanceID: instance, Role: role}))
}

func validRole(ctx context.Context, conn *pgx.Conn, field, role string) error {
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return invalid(field, "role %s does not exist", role)
	}
	return nil
}

func (s *Service) CloneDatabase(ctx context.Context, id, source, name string) error {
	if err := s.writable(ctx, id); err != nil {
		return err
	}
	if err := validDBName("name", name); err != nil {
		return err
	}
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	return s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		var owner string
		err := conn.QueryRow(ctx, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", source).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		resume, err := s.quietDB(ctx, r, source, false)
		if err != nil {
			return fmt.Errorf("%w: the pooler did not release %s within %s: %w", ErrBusy, source, poolerQuietWait, err)
		}
		defer resume()
		var busy int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", source).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return fmt.Errorf("%w: %d connections to %s; a clone needs the source to be idle", ErrBusy, busy, source)
		}
		rows, err := conn.Query(ctx, "SELECT pg_get_userbyid(a.grantee) FROM pg_database d, aclexplode(d.datacl) a WHERE d.datname = $1 AND a.privilege_type = 'CONNECT' AND a.grantee <> 0", source)
		if err != nil {
			return sqlErr(err)
		}
		grantees, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return sqlErr(err)
		}
		if _, err = conn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE %s OWNER %s", ident(name), ident(source), ident(owner))); err != nil {
			return sqlErr(err)
		}
		stmts := []string{fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", ident(name))}
		for _, g := range grantees {
			stmts = append(stmts, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident(name), ident(g)))
		}
		for _, q := range stmts {
			if _, err := conn.Exec(ctx, q); err != nil {
				_, _ = conn.Exec(context.WithoutCancel(ctx), "DROP DATABASE "+ident(name))
				return sqlErr(err)
			}
		}
		return nil
	})
}

func (s *Service) dropDatabase(ctx context.Context, r db.PgInstance, name string) error {
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return err
	}
	defer closeConn(conn)
	if name == r.Dbname {
		return invalid("database", "the maintenance database cannot be dropped")
	}
	var version, limit int
	if err := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int, datconnlimit FROM pg_database WHERE datname = $1", name).Scan(&version, &limit); err != nil {
		return sqlErr(err)
	}
	if resume, err := s.quietDB(ctx, r, name, true); err == nil {
		defer resume()
	}
	if version >= 130000 {
		_, err = conn.Exec(ctx, "DROP DATABASE "+ident(name)+" WITH (FORCE)")
		return sqlErr(err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s CONNECTION LIMIT 0", ident(name))); err != nil {
		return sqlErr(err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", name); err != nil {
		return sqlErr(err)
	}
	if _, err = conn.Exec(ctx, "DROP DATABASE "+ident(name)); err != nil {
		_, _ = conn.Exec(context.WithoutCancel(ctx), fmt.Sprintf("ALTER DATABASE %s CONNECTION LIMIT %d", ident(name), limit))
		return sqlErr(err)
	}
	return nil
}

func (s *Service) Extensions(ctx context.Context, id, database string) ([]PgExtension, error) {
	var out []PgExtension
	err := s.with(ctx, id, database, func(conn *pgx.Conn, _ db.PgInstance) error {
		rows, err := conn.Query(ctx, "SELECT name, default_version, coalesce(installed_version, ''), coalesce(comment, '') FROM pg_available_extensions WHERE name <> 'plpgsql' ORDER BY name")
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PgExtension, error) {
			var e PgExtension
			return e, row.Scan(&e.Name, &e.Default, &e.Installed, &e.Comment)
		})
		return err
	})
	return out, err
}

func (s *Service) SetExtension(ctx context.Context, id, database, name string, enabled bool) error {
	if err := s.writable(ctx, id); err != nil {
		return err
	}
	return s.with(ctx, id, database, func(conn *pgx.Conn, _ db.PgInstance) error {
		var ok bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = $1)", name).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return invalid("name", "extension %s is not available", name)
		}
		q := "CREATE EXTENSION IF NOT EXISTS " + ident(name)
		if !enabled {
			q = "DROP EXTENSION IF EXISTS " + ident(name)
		}
		_, err := conn.Exec(ctx, q)
		return sqlErr(err)
	})
}

func (s *Service) Roles(ctx context.Context, id string) ([]PgRole, error) {
	var out []PgRole
	err := s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		rows, err := conn.Query(ctx, `SELECT r.rolname, r.rolsuper, r.rolcanlogin, r.rolcreatedb, r.rolcreaterole, r.rolreplication, r.rolconnlimit, nullif(r.rolvaliduntil, 'infinity'),
			coalesce(array(SELECT d.datname FROM pg_database d, aclexplode(d.datacl) a WHERE a.grantee = r.oid AND a.privilege_type = 'CONNECT' AND d.datdba <> r.oid ORDER BY 1), '{}'),
			coalesce(array(SELECT b.rolname FROM pg_auth_members m JOIN pg_roles b ON b.oid = m.roleid WHERE m.member = r.oid ORDER BY 1), '{}'),
			coalesce(array(SELECT datname FROM pg_database WHERE datdba = r.oid AND NOT datistemplate ORDER BY 1), '{}')
			FROM pg_roles r WHERE r.rolname !~ '^pg_' AND r.rolname !~ '^`+replRolePrefix+`' AND r.rolname NOT IN ('`+readerRole+`', '`+poolerRole+`') ORDER BY r.rolsuper DESC, r.rolname`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PgRole, error) {
			var p PgRole
			var until sql.NullTime
			err := row.Scan(&p.Name, &p.Superuser, &p.Login, &p.CreateDB, &p.CreateRol, &p.Repl, &p.ConnLimit, &until, &p.Connects, &p.MemberOf, &p.Owns)
			if until.Valid {
				t := until.Time
				p.ValidTo = &t
			}
			p.Managed = p.Name == r.Username
			return p, err
		})
		if err != nil {
			return err
		}
		secrets, err := s.deps.Store.Q.ListPgSecrets(ctx, r.ID)
		if err != nil {
			return err
		}
		for i := range out {
			for _, sec := range secrets {
				if sec.Role == out[i].Name {
					t := sec.RotatedAt
					out[i].Managed, out[i].RotatedAt = true, &t
				}
			}
		}
		return nil
	})
	return out, err
}

func (s *Service) CreateRole(ctx context.Context, id string, in PgRoleInput) (*PgCredentials, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, err
	}
	if err := validIdent("name", in.Name); err != nil {
		return nil, err
	}
	login := in.Login == nil || *in.Login
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	creds := &PgCredentials{Role: in.Name}
	err = s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) (err error) {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", in.Name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return invalid("name", "role %s exists", in.Name)
		}
		q := fmt.Sprintf("CREATE ROLE %s %s %s CONNECTION LIMIT %d", ident(in.Name), map[bool]string{true: "LOGIN", false: "NOLOGIN"}[login], map[bool]string{true: "CREATEDB", false: "NOCREATEDB"}[in.CreateDB], connLimit(in.ConnLimit))
		if login {
			creds.Password = generatePassword()
			secret, err := passwordClause(creds.Password)
			if err != nil {
				return err
			}
			q += " PASSWORD " + secret
		}
		if _, err := conn.Exec(ctx, q); err != nil {
			return sqlErr(err)
		}
		if login {
			defer s.dropNewRole(ctx, conn, r.ID, in.Name, &err)
			return s.storeSecret(ctx, r.ID, in.Name, creds.Password)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, database := range in.ReadOnly {
		if err := s.grantReadOnly(ctx, id, database, in.Name); err != nil {
			creds.Warning = fmt.Sprintf("read access to %s was not granted: %v", in.ReadOnly[i], err)
			break
		}
	}
	return creds, nil
}

func connLimit(n *int) int {
	if n == nil {
		return -1
	}
	return *n
}

func (s *Service) grantReadOnly(ctx context.Context, id, database, role string) error {
	return s.with(ctx, id, database, func(conn *pgx.Conn, _ db.PgInstance) error {
		var owner string
		if err := conn.QueryRow(ctx, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = current_database()").Scan(&owner); err != nil {
			return err
		}
		for _, q := range []string{
			fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", ident(database), ident(role)),
			fmt.Sprintf("GRANT USAGE ON SCHEMA public TO %s", ident(role)),
			fmt.Sprintf("GRANT SELECT ON ALL TABLES IN SCHEMA public TO %s", ident(role)),
			fmt.Sprintf("GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO %s", ident(role)),
			fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA public GRANT SELECT ON TABLES TO %s", ident(owner), ident(role)),
		} {
			if _, err := conn.Exec(ctx, q); err != nil {
				return sqlErr(err)
			}
		}
		return nil
	})
}

func (s *Service) UpdateRole(ctx context.Context, id, role string, in PgRoleUpdate) error {
	if err := s.writable(ctx, id); err != nil {
		return err
	}
	return s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		if err := validRole(ctx, conn, "role", role); err != nil {
			return err
		}
		if role == r.Username {
			return invalid("role", "the panel's own role cannot be changed")
		}
		q := fmt.Sprintf("ALTER ROLE %s %s %s CONNECTION LIMIT %d", ident(role), map[bool]string{true: "LOGIN", false: "NOLOGIN"}[in.Login], map[bool]string{true: "CREATEDB", false: "NOCREATEDB"}[in.CreateDB], in.ConnLimit)
		_, err := conn.Exec(ctx, q)
		return sqlErr(err)
	})
}

func (s *Service) RotatePassword(ctx context.Context, id, role string) (string, error) {
	if err := s.writable(ctx, id); err != nil {
		return "", err
	}
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	return s.rotatePassword(ctx, id, role)
}

func (s *Service) rotatePassword(ctx context.Context, id, role string) (string, error) {
	pw := generatePassword()
	err := s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		if err := validRole(ctx, conn, "role", role); err != nil {
			return err
		}
		secret, err := passwordClause(pw)
		if err != nil {
			return err
		}
		remember, revert, err := s.passwordStore(ctx, r, role, pw)
		if err != nil {
			return err
		}
		return rotate(remember, func() error {
			_, err := conn.Exec(ctx, fmt.Sprintf("ALTER ROLE %s PASSWORD %s", ident(role), secret))
			return sqlErr(err)
		}, revert)
	})
	return pw, err
}

func passwordClause(pw string) (string, error) {
	verifier, err := scramVerifier(pw)
	if err != nil {
		return "", err
	}
	return literal(verifier), nil
}

func rotate(remember, alter func() error, revert func()) error {
	if err := remember(); err != nil {
		return err
	}
	if err := alter(); err != nil {
		revert()
		return err
	}
	return nil
}

func (s *Service) passwordStore(ctx context.Context, r db.PgInstance, role, pw string) (remember func() error, revert func(), err error) {
	bg := context.WithoutCancel(ctx)
	if role == r.Username {
		sealed, err := s.deps.Box.Seal([]byte(pw), "pg-instance:"+r.ID)
		if err != nil {
			return nil, nil, err
		}
		return func() error {
				return s.deps.Store.Q.SetPgPassword(bg, db.SetPgPasswordParams{Password: sealed, UpdatedAt: s.now().UTC(), ID: r.ID})
			}, func() {
				store.LogErr("restore role password", s.deps.Store.Q.SetPgPassword(bg, db.SetPgPasswordParams{Password: r.Password, UpdatedAt: s.now().UTC(), ID: r.ID}))
			}, nil
	}
	old, err := s.deps.Store.Q.GetPgSecret(ctx, db.GetPgSecretParams{InstanceID: r.ID, Role: role})
	known := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	return func() error { return s.storeSecret(ctx, r.ID, role, pw) }, func() {
		if known {
			store.LogErr("restore role password", s.deps.Store.Q.UpsertPgSecret(bg, db.UpsertPgSecretParams{InstanceID: r.ID, Role: role, Password: old.Password, RotatedAt: old.RotatedAt}))
			return
		}
		store.LogErr("drop role password", s.deps.Store.Q.DeletePgSecret(bg, db.DeletePgSecretParams{InstanceID: r.ID, Role: role}))
	}, nil
}

func (s *Service) DropRole(ctx context.Context, id, role string) error {
	if err := s.writable(ctx, id); err != nil {
		return err
	}
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		if role == r.Username {
			return invalid("role", "the panel's own role cannot be dropped")
		}
		var owns []string
		err := conn.QueryRow(ctx, "SELECT coalesce(array(SELECT datname FROM pg_database WHERE datdba = (SELECT oid FROM pg_roles WHERE rolname = $1)), '{}')", role).Scan(&owns)
		if err != nil {
			return err
		}
		if len(owns) > 0 {
			return fmt.Errorf("%w: %s owns %s", ErrBusy, role, strings.Join(owns, ", "))
		}
		_, err = conn.Exec(ctx, "DROP ROLE "+ident(role))
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "2BP01" {
			var owns bool
			if serr := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_shdepend d JOIN pg_roles r ON r.oid = d.refobjid WHERE r.rolname = $1 AND d.deptype = 'o')", role).Scan(&owns); serr != nil {
				return sqlErr(serr)
			}
			if !owns {
				if err := s.revokeReadOnly(ctx, id, conn, role); err != nil {
					return err
				}
				_, err = conn.Exec(ctx, "DROP ROLE "+ident(role))
			}
		}
		if err != nil {
			return sqlErr(err)
		}
		return s.deps.Store.Q.DeletePgSecret(context.WithoutCancel(ctx), db.DeletePgSecretParams{InstanceID: r.ID, Role: role})
	})
}

func (s *Service) revokeReadOnly(ctx context.Context, id string, conn *pgx.Conn, role string) error {
	names, err := databases(ctx, conn)
	if err != nil {
		return sqlErr(err)
	}
	for _, database := range names {
		_ = s.with(ctx, id, database, func(dbc *pgx.Conn, _ db.PgInstance) error {
			var owner string
			if err := dbc.QueryRow(ctx, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = current_database()").Scan(&owner); err != nil {
				return err
			}
			for _, q := range []string{
				fmt.Sprintf("ALTER DEFAULT PRIVILEGES FOR ROLE %s IN SCHEMA public REVOKE SELECT ON TABLES FROM %s", ident(owner), ident(role)),
				fmt.Sprintf("REVOKE ALL ON ALL TABLES IN SCHEMA public FROM %s", ident(role)),
				fmt.Sprintf("REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM %s", ident(role)),
				fmt.Sprintf("REVOKE ALL ON SCHEMA public FROM %s", ident(role)),
				fmt.Sprintf("REVOKE ALL ON DATABASE %s FROM %s", ident(database), ident(role)),
			} {
				_, _ = dbc.Exec(ctx, q)
			}
			return nil
		})
	}
	return nil
}

func (s *Service) Activity(ctx context.Context, id string) ([]PgActivity, error) {
	var out []PgActivity
	var r db.PgInstance
	err := s.with(ctx, id, "", func(conn *pgx.Conn, row db.PgInstance) error {
		r = row
		rows, err := conn.Query(ctx, `SELECT pid, coalesce(datname, ''), coalesce(usename, ''), coalesce(application_name, ''), coalesce(host(client_addr), ''), coalesce(state, ''),
			coalesce(wait_event_type || ': ' || wait_event, ''), query_start,
			extract(epoch FROM now() - coalesce(CASE WHEN state = 'idle in transaction' THEN xact_start END, query_start))::float8
			FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid() AND state IS DISTINCT FROM 'idle'
			ORDER BY query_start NULLS LAST`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PgActivity, error) {
			var a PgActivity
			var start sql.NullTime
			var dur sql.NullFloat64
			err := row.Scan(&a.PID, &a.Database, &a.User, &a.App, &a.Client, &a.State, &a.Wait, &start, &dur)
			if start.Valid {
				t := start.Time
				a.Started = &t
			}
			a.Duration = dur.Float64
			if a.Wait == "Client: ClientRead" {
				a.Wait = ""
			}
			return a, err
		})
		return err
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	if addrs := s.poolerAddrs(ctx, r); len(addrs) > 0 {
		for i := range out {
			out[i].Pooled = addrs[out[i].Client]
		}
	}
	return out, nil
}

func (s *Service) Signal(ctx context.Context, id string, pid int, terminate bool) (bool, error) {
	var ok bool
	err := s.with(ctx, id, "", func(conn *pgx.Conn, _ db.PgInstance) error {
		fn := "pg_cancel_backend"
		if terminate {
			fn = "pg_terminate_backend"
		}
		return sqlErr(conn.QueryRow(ctx, "SELECT coalesce((SELECT "+fn+"(pid) FROM pg_stat_activity WHERE pid = $1 AND backend_type = 'client backend' AND pid <> pg_backend_pid()), false)", pid).Scan(&ok))
	})
	return ok, err
}
