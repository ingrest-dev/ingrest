package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	runRolePrefix  = "ingrest_run_"
	runHbaUser     = "/^" + runRolePrefix
	dropRunTimeout = 30 * time.Second
	endRunWait     = 5 * time.Second
	runRoleSpare   = time.Minute
	maxOwnerTries  = 20
)

type runLogin struct{ name, password, owner string }

type dbRights struct {
	owner                           string
	ownerSuper, adminSuper, standby bool
}

const superLike = "EXISTS (SELECT 1 FROM pg_roles s WHERE s.rolsuper AND pg_has_role(%s, s.oid, 'MEMBER'))"

func rightsOf(ctx context.Context, conn *pgx.Conn, database string) (dbRights, error) {
	var out dbRights
	err := conn.QueryRow(ctx, "SELECT pg_get_userbyid(d.datdba), "+fmt.Sprintf(superLike, "d.datdba")+`,
		(SELECT rolsuper FROM pg_roles WHERE rolname = current_user), pg_is_in_recovery()
		FROM pg_database d WHERE d.datname = $1`, pgx.QueryExecModeSimpleProtocol, database).Scan(&out.owner, &out.ownerSuper, &out.adminSuper, &out.standby)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, &MissingDBError{Name: database, Err: err}
	}
	return out, err
}

func plainOwner(ctx context.Context, conn *pgx.Conn, database, owner string) (name string, created bool, err error) {
	var adminSuper, ownerSuper bool
	err = conn.QueryRow(ctx, "SELECT (SELECT rolsuper FROM pg_roles WHERE rolname = current_user), "+fmt.Sprintf(superLike, "o.oid")+" FROM pg_roles o WHERE o.rolname = $1", owner).Scan(&adminSuper, &ownerSuper)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, invalid("owner", "role %s does not exist", owner)
	}
	if err != nil || !adminSuper || !ownerSuper {
		return owner, false, err
	}
	base := database
	if strings.HasPrefix(base, "pg_") {
		base += "_owner"
	}
	for i := range maxOwnerTries {
		name = base
		if i > 0 {
			name = fmt.Sprintf("%s_owner%d", database[:min(len(database), 50)], i)
		}
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", name).Scan(&exists); err != nil {
			return "", false, err
		}
		if !exists {
			_, err := conn.Exec(ctx, "CREATE ROLE "+ident(name)+" NOLOGIN")
			return name, err == nil, sqlErr(err)
		}
	}
	return "", false, invalid("owner", "%s has administrator rights and cannot own restored objects; create an ordinary role and choose it as the owner", owner)
}

func runKey(id string) string { return "postgres.run_roles." + id }

func (s *Service) newRun(ctx context.Context, r db.PgInstance, owner string, ttl time.Duration) (run *runLogin, err error) {
	run = &runLogin{name: runRolePrefix + randomSuffix() + randomSuffix(), password: generatePassword(), owner: owner}
	verifier, err := scramVerifier(run.password)
	if err != nil {
		return nil, err
	}
	s.liveRuns.Store(run.name, true)
	if err := s.trackName(ctx, runKey(r.ID), run.name, true); err != nil {
		s.liveRuns.Delete(run.name)
		return nil, err
	}
	defer func() {
		if err != nil {
			s.dropRun(ctx, r, run)
		}
	}()
	return run, s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		until := ""
		if ttl > 0 {
			var at string
			if err := conn.QueryRow(ctx, "SELECT (now() + make_interval(secs => $1))::text", ttl.Seconds()).Scan(&at); err != nil {
				return sqlErr(err)
			}
			until = " VALID UNTIL " + literal(at)
		}
		return sqlErr(pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "CREATE ROLE "+ident(run.name)+" LOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD "+literal(verifier)+until); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "GRANT "+ident(owner)+" TO "+ident(run.name))
			return err
		}))
	})
}

const refusalKey = "refusal"

var grantWarnings = []string{"01006", "01007"}

func takeRefusal(pc *pgconn.PgConn) *pgconn.PgError {
	pe, _ := pc.CustomData()[refusalKey].(*pgconn.PgError)
	delete(pc.CustomData(), refusalKey)
	return pe
}

func (s *Service) connectRun(ctx context.Context, r db.PgInstance, run *runLogin, database string, notice pgconn.NoticeHandler) (*pgx.Conn, error) {
	user, pw := run.name, run.password
	if user == "" {
		var err error
		if pw, err = s.password(r); err != nil {
			return nil, err
		}
		user = r.Username
	}
	cfg, err := pgx.ParseConfig(connString(r.Host, int(r.Port), user, pw, database, r.Sslmode))
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["role"] = run.owner
	cfg.OnNotice = func(c *pgconn.PgConn, n *pgconn.Notice) {
		if slices.Contains(grantWarnings, n.Code) {
			c.CustomData()[refusalKey] = (*pgconn.PgError)(n)
		}
		if notice != nil {
			notice(c, n)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if noHbaRule(err) && r.Kind == KindManaged && s.refreshHba(ctx, r) {
		conn, err = pgx.ConnectConfig(ctx, cfg)
	}
	if noHbaRule(err) {
		hint := "add one for the panel address"
		if r.Kind == KindManaged {
			hint = "apply the access preset of this instance again"
		}
		return nil, &SQLError{Msg: fmt.Sprintf("pg_hba.conf has no rule for the temporary roles %s*, which the panel uses instead of the administrator; %s", runRolePrefix, hint)}
	}
	if err != nil {
		return nil, connFailure(err, func() error { return s.connState(ctx, r) })
	}
	return conn, nil
}

func noHbaRule(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "28000"
}

func (s *Service) refreshHba(ctx context.Context, r db.PgInstance) bool {
	h, err := s.hbaOf(ctx, r)
	if err != nil || h.Preset != hbaPresetOwn || strings.Contains(h.Content, runHbaUser) {
		return false
	}
	if _, err := s.setHba(ctx, r, PgHbaInput{Preset: h.Preset, Extra: h.Extra}); err != nil {
		slog.Warn("access preset not refreshed", "instance", r.ID, "err", err)
		return false
	}
	return true
}

func (s *Service) dropRun(ctx context.Context, r db.PgInstance, run *runLogin) {
	if run == nil || run.name == "" {
		return
	}
	defer s.liveRuns.Delete(run.name)
	if err := s.removeRun(ctx, r, run.name); err != nil {
		slog.Warn("temporary role not removed, the panel tries again", "instance", r.ID, "role", run.name, "err", err)
	}
}

func (s *Service) removeRun(ctx context.Context, r db.PgInstance, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropRunTimeout)
	defer cancel()
	err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", name).Scan(&exists); err != nil || !exists {
			return err
		}
		if _, err := conn.Exec(ctx, "ALTER ROLE "+ident(name)+" NOLOGIN"); err != nil {
			return err
		}
		if err := endSessions(ctx, conn, name); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, "DROP ROLE "+ident(name))
		if pe, ok := errors.AsType[*pgconn.PgError](err); !ok || pe.Code != "2BP01" {
			return err
		}
		if err := s.handOver(ctx, r, conn, name); err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "DROP ROLE "+ident(name))
		return err
	})
	if err != nil {
		return sqlErr(err)
	}
	return s.trackName(ctx, runKey(r.ID), name, false)
}

func endSessions(ctx context.Context, conn *pgx.Conn, role string) error {
	for deadline := time.Now().Add(endRunWait); ; {
		var left int
		if err := conn.QueryRow(ctx, "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE usename = $1", role).Scan(&left); err != nil || left == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d sessions of %s do not end", left, role)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Service) handOver(ctx context.Context, r db.PgInstance, conn *pgx.Conn, name string) error {
	var owner string
	if err := conn.QueryRow(ctx, "SELECT pg_get_userbyid(m.roleid) FROM pg_auth_members m JOIN pg_roles u ON u.oid = m.member WHERE u.rolname = $1 LIMIT 1", name).Scan(&owner); err != nil {
		return fmt.Errorf("find the owner behind %s: %w", name, err)
	}
	rows, err := conn.Query(ctx, `SELECT DISTINCT coalesce(b.datname, current_database()) FROM pg_shdepend d JOIN pg_roles u ON u.oid = d.refobjid LEFT JOIN pg_database b ON b.oid = d.dbid
		WHERE d.refclassid = 'pg_authid'::regclass AND u.rolname = $1`, name)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, database := range names {
		if err := s.withRow(ctx, r, database, func(c *pgx.Conn) error {
			for _, q := range []string{"REASSIGN OWNED BY " + ident(name) + " TO " + ident(owner), "DROP OWNED BY " + ident(name)} {
				if _, err := c.Exec(ctx, q); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("%s: %w", database, sqlErr(err))
		}
	}
	return nil
}

func (s *Service) dropLeftRuns(ctx context.Context, r db.PgInstance) {
	names, err := s.trackedNames(ctx, runKey(r.ID))
	if err != nil {
		store.LogErr("read temporary roles", err)
		return
	}
	for _, name := range names {
		if _, live := s.liveRuns.Load(name); live {
			continue
		}
		if err := s.removeRun(ctx, r, name); err != nil {
			slog.Debug("temporary role stays", "instance", r.ID, "role", name, "err", err)
		}
	}
}

func (s *Service) sweepRuns(ctx context.Context) {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return
	}
	for _, r := range rows {
		s.dropLeftRuns(ctx, r)
	}
}
