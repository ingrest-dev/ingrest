package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/upstream"

	"github.com/ingrest-dev/ingrest/internal/metrics"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	PoolerImage       = upstream.Pgbouncer
	PoolerPort        = 6432
	JobPooler         = "postgres.pooler"
	poolerRole        = "ingrest_pooler"
	poolerUID         = 998
	poolerGID         = 996
	poolerSpecVersion = "5"
	labelPoolerSpec   = "dev.ingrest.postgres.pooler.spec"
	poolerPanel       = 5
	poolerWait        = 30 * time.Second
	poolerPortFirst   = 6432
	poolerPortLast    = 6531
	poolerApply       = "apply"
	poolerRemove      = "remove"
	poolerStopSignal  = "SIGINT"
	poolerStopWait    = 30
	poolerPGSocket    = "/run/postgresql"
)

var ErrPoolerOff = errors.New("the pooler is off for this instance")

type PgPoolerDatabase struct {
	Name     string `json:"name" minLength:"1" maxLength:"63"`
	PoolMode string `json:"pool_mode" enum:"session,transaction"`
}

type PgPoolerSettings struct {
	PoolMode         string             `json:"pool_mode,omitempty" enum:"transaction,session," doc:"Pool mode of databases not listed in databases; default transaction"`
	MaxClientConn    int                `json:"max_client_conn,omitempty" minimum:"0" maximum:"10000" doc:"Client connections the pooler accepts; default 500"`
	DefaultPoolSize  int                `json:"default_pool_size,omitempty" minimum:"0" maximum:"1000" doc:"Server connections per database and user pair; default 10"`
	MaxDBConnections int                `json:"max_db_connections,omitempty" minimum:"0" maximum:"10000" doc:"Server connections per database, at most budget; default 20 or budget if smaller"`
	Databases        []PgPoolerDatabase `json:"databases,omitempty" maxItems:"200" doc:"Databases with their own pool mode"`
}

type PgPooler struct {
	Enabled      bool             `json:"enabled"`
	Settings     PgPoolerSettings `json:"settings"`
	Host         string           `json:"host,omitempty" doc:"Address of the pooler on the instance network"`
	Port         int              `json:"port,omitempty" doc:"Port published on 127.0.0.1"`
	Image        string           `json:"image,omitempty"`
	Version      string           `json:"version,omitempty"`
	ServerSocket bool             `json:"server_socket,omitempty" doc:"The pooler reaches the server over its unix socket; otherwise over TCP on the instance network, because the server or pooler container predates the socket mount (recreate it) or pg_hba.conf is not a panel preset or has a local trust rule"`
	Upgrade      bool             `json:"upgrade,omitempty" doc:"The container runs an older pinned image or container spec; applying the settings again recreates it"`
	State        string           `json:"state" enum:"running,stopped,missing,off,unknown"`
	Budget       *int             `json:"budget,omitempty" doc:"Server connections the pooler may use: max_connections minus superuser_reserved_connections minus 5 for the panel; missing while the server cannot be reached"`
	Pooled       []PgLink         `json:"pooled" doc:"Links that connect through the pooler"`
}

type PoolerParams struct {
	ID       string `json:"id"`
	Action   string `json:"action"`
	First    bool   `json:"first,omitempty"`
	Previous string `json:"previous,omitempty"`
	Image    string `json:"image,omitempty"`
}

func PoolerName(instance string) string {
	return "ingrest-pgb-" + instance
}

func (s *Service) poolerDir(id string) string {
	return filepath.Join(s.deps.Data, "postgres", id, "pooler")
}

func poolerHba(maintenance string) string {
	return fmt.Sprintf("local %s %s scram-sha-256\nlocal all %s reject\nhost %s %s samenet scram-sha-256\nhost all %s all reject\n", maintenance, poolerRole, poolerRole, maintenance, poolerRole, poolerRole)
}

func socketHba(content, maintenance string) bool {
	if !strings.Contains(content, poolerHba(maintenance)) {
		return false
	}
	for l := range strings.Lines(content) {
		if f := strings.Fields(l); len(f) > 3 && f[0] == "local" && f[3] == "trust" {
			return false
		}
	}
	return true
}

func (s *Service) socketMounted(r db.PgInstance, st *engine.ContainerState) bool {
	return st != nil && st.Mounts[pgSocketMount] == s.socketDir(r.ID)
}

func (s *Service) serverSocket(ctx context.Context, r db.PgInstance, st *engine.ContainerState, conn *pgx.Conn) (bool, error) {
	if !s.socketMounted(r, st) {
		return false, nil
	}
	content, err := hbaFile(ctx, conn)
	if err != nil {
		return false, err
	}
	preset, _ := parseHba(content)
	return preset != "unknown" && socketHba(content, r.Dbname), nil
}

func poolerVersion(image string) string {
	v := ImageVersion(image)
	if i := strings.LastIndex(v, "-"); i > 0 {
		return v[:i]
	}
	return v
}

func defaultsOf(in PgPoolerSettings, budget int) PgPoolerSettings {
	if in.PoolMode == "" {
		in.PoolMode = "transaction"
	}
	if in.MaxClientConn == 0 {
		in.MaxClientConn = 500
	}
	if in.MaxDBConnections == 0 {
		in.MaxDBConnections = max(1, min(20, budget))
	}
	if in.DefaultPoolSize == 0 {
		in.DefaultPoolSize = min(10, in.MaxDBConnections)
	}
	if in.Databases == nil {
		in.Databases = []PgPoolerDatabase{}
	}
	return in
}

func validPooler(in PgPoolerSettings, budget int) error {
	if in.PoolMode != "transaction" && in.PoolMode != "session" {
		return invalid("pool_mode", "transaction or session")
	}
	if in.MaxClientConn < 10 || in.MaxClientConn > 10000 {
		return invalid("max_client_conn", "from 10 to 10000")
	}
	if in.MaxDBConnections < 1 || in.MaxDBConnections > budget {
		return invalid("max_db_connections", "from 1 to %d: max_connections minus superuser_reserved_connections minus %d for the panel; raise max_connections for more", budget, poolerPanel)
	}
	if in.DefaultPoolSize < 1 || in.DefaultPoolSize > in.MaxDBConnections {
		return invalid("default_pool_size", "from 1 to max_db_connections (%d)", in.MaxDBConnections)
	}
	seen := map[string]bool{}
	for i, d := range in.Databases {
		if err := validDBName(fmt.Sprintf("databases[%d].name", i), d.Name); err != nil {
			return err
		}
		if seen[d.Name] {
			return invalid(fmt.Sprintf("databases[%d].name", i), "listed twice")
		}
		seen[d.Name] = true
		if d.PoolMode != "transaction" && d.PoolMode != "session" {
			return invalid(fmt.Sprintf("databases[%d].pool_mode", i), "transaction or session")
		}
	}
	return nil
}

func settingsOf(raw string) PgPoolerSettings {
	var v PgPoolerSettings
	_ = json.Unmarshal([]byte(raw), &v)
	return v
}

func poolerIni(r db.PgInstance, set PgPoolerSettings, socket bool) string {
	var b strings.Builder
	host := ContainerName(r.Name)
	if socket {
		host = poolerPGSocket
	}
	b.WriteString("[databases]\n")
	for _, d := range set.Databases {
		fmt.Fprintf(&b, "%s = host=%s port=5432 dbname=%s pool_mode=%s\n", d.Name, host, d.Name, d.PoolMode)
	}
	fmt.Fprintf(&b, "* = host=%s port=5432\n\n[pgbouncer]\n", host)
	lines := [][2]string{
		{"listen_addr", "0.0.0.0"},
		{"listen_port", strconv.Itoa(PoolerPort)},
		{"unix_socket_dir", ""},
		{"auth_type", "scram-sha-256"},
		{"auth_file", "/etc/pgbouncer/userlist.txt"},
		{"auth_user", poolerRole},
		{"auth_dbname", r.Dbname},
		{"auth_query", "SELECT uname, phash FROM ingrest.pooler_auth($1)"},
		{"admin_users", poolerRole},
		{"stats_users", poolerRole},
		{"pool_mode", set.PoolMode},
		{"max_client_conn", strconv.Itoa(set.MaxClientConn)},
		{"default_pool_size", strconv.Itoa(set.DefaultPoolSize)},
		{"max_db_connections", strconv.Itoa(set.MaxDBConnections)},
		{"max_prepared_statements", "200"},
		{"server_idle_timeout", "300"},
		{"server_lifetime", "3600"},
		{"ignore_startup_parameters", "extra_float_digits"},
		{"log_connections", "0"},
		{"log_disconnections", "0"},
		{"log_stats", "0"},
	}
	for _, l := range lines {
		fmt.Fprintf(&b, "%s = %s\n", l[0], l[1])
	}
	return b.String()
}

func poolerUserlist(pw string) string {
	return fmt.Sprintf("%q %q\n", poolerRole, pw)
}

func poolerAuthSQL(admin string) []string {
	excluded := literal(admin) + ", " + literal(readerRole) + ", " + literal(poolerRole)
	return []string{
		"CREATE SCHEMA IF NOT EXISTS ingrest",
		"ALTER SCHEMA ingrest OWNER TO " + ident(admin),
		"REVOKE ALL ON SCHEMA ingrest FROM PUBLIC",
		`CREATE OR REPLACE FUNCTION ingrest.pooler_auth(p_user text, OUT uname text, OUT phash text) RETURNS record
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog AS $fn$
  SELECT rolname::text, rolpassword FROM pg_authid
  WHERE rolname = p_user AND rolcanlogin AND NOT rolsuper AND NOT rolreplication AND NOT rolbypassrls
    AND rolname !~ '^pg_' AND rolname NOT IN (` + excluded + `)
$fn$`,
		"REVOKE ALL ON FUNCTION ingrest.pooler_auth(text) FROM PUBLIC",
		"GRANT USAGE ON SCHEMA ingrest TO " + ident(poolerRole),
		"GRANT EXECUTE ON FUNCTION ingrest.pooler_auth(text) TO " + ident(poolerRole),
	}
}

func (s *Service) poolerRow(ctx context.Context, id string) (db.PgPooler, error) {
	p, err := s.deps.Store.Q.GetPgPooler(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrPoolerOff
	}
	return p, err
}

func (s *Service) poolerPassword(p db.PgPooler) (string, error) {
	raw, err := s.deps.Box.Open(p.Password, "pg-pooler:"+p.InstanceID)
	return string(raw), err
}

func (s *Service) budget(ctx context.Context, r db.PgInstance) (int, error) {
	var out int
	err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		var err error
		out, err = budgetOf(ctx, conn)
		return err
	})
	return out, err
}

func budgetOf(ctx context.Context, conn *pgx.Conn) (int, error) {
	var maxConn, reserved int
	if err := conn.QueryRow(ctx, "SELECT current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int").Scan(&maxConn, &reserved); err != nil {
		return 0, err
	}
	return max(0, maxConn-reserved-poolerPanel), nil
}

func (s *Service) pooledLinks(ctx context.Context, id string) ([]PgLink, error) {
	links, err := s.Links(ctx, id)
	if err != nil {
		return nil, err
	}
	out := []PgLink{}
	for _, l := range links {
		if l.Pooled {
			out = append(out, l)
		}
	}
	return out, nil
}

func (s *Service) Pooler(ctx context.Context, id string) (*PgPooler, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &PgPooler{State: "off", Pooled: []PgLink{}}
	known := 20
	if b, err := s.budget(ctx, r); err == nil {
		out.Budget, known = &b, b
	}
	if out.Pooled, err = s.pooledLinks(ctx, id); err != nil {
		return nil, err
	}
	p, err := s.poolerRow(ctx, id)
	if errors.Is(err, ErrPoolerOff) {
		out.Settings = defaultsOf(PgPoolerSettings{}, known)
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Enabled, out.Settings = true, defaultsOf(settingsOf(p.Settings), known)
	out.Host, out.Port, out.Image, out.Version = PoolerName(r.Name), int(p.Port), p.Image, poolerVersion(p.Image)
	if ini, err := os.ReadFile(filepath.Join(s.poolerDir(r.ID), "pgbouncer.ini")); err == nil {
		out.ServerSocket = strings.Contains(string(ini), "host="+poolerPGSocket+" ")
	}
	var labels map[string]string
	out.State, labels = s.poolerState(ctx, r)
	if out.State == "running" {
		out.Upgrade = components.Outdated(p.Image, CurrentPooler()) || labels[labelPoolerSpec] != poolerSpec(p)
	}
	return out, nil
}

func (s *Service) poolerState(ctx context.Context, r db.PgInstance) (string, map[string]string) {
	rt, err := s.pickRuntime(ctx, r.Runtime)
	if err != nil {
		return "unknown", nil
	}
	st, err := rt.Container(ctx, PoolerName(r.Name))
	switch {
	case cerrdefs.IsNotFound(err) || err == nil && st == nil:
		return "missing", nil
	case err != nil:
		return "unknown", nil
	case st.Running:
		return "running", st.Labels
	}
	return "stopped", nil
}

func (s *Service) SavePooler(ctx context.Context, id string, in PgPoolerSettings) (*PgPooler, bool, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, false, err
	}
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, false, err
	}
	budget, err := s.budget(ctx, r)
	if err != nil {
		return nil, false, err
	}
	in = defaultsOf(in, budget)
	if err := validPooler(in, budget); err != nil {
		return nil, false, err
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, false, err
	}
	created, err := s.storePooler(ctx, id, raw)
	if err != nil {
		return nil, false, err
	}
	p, err := s.Pooler(ctx, id)
	return p, created, err
}

func CurrentPooler() string { return components.Image("pgbouncer", PoolerImage) }

func (s *Service) storePooler(ctx context.Context, id string, raw []byte) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := store.Now()
	p, err := s.poolerRow(ctx, id)
	switch {
	case errors.Is(err, ErrPoolerOff):
		port, err := s.poolerPort(ctx)
		if err != nil {
			return false, err
		}
		sealed, err := s.deps.Box.Seal([]byte(generatePassword()), "pg-pooler:"+id)
		if err != nil {
			return false, err
		}
		return true, s.deps.Store.Q.InsertPgPooler(ctx, db.InsertPgPoolerParams{InstanceID: id, Port: int64(port), Image: CurrentPooler(), Password: sealed, Settings: string(raw), CreatedAt: now, UpdatedAt: now})
	case err != nil:
		return false, err
	}
	image := CurrentPooler()
	if !components.Outdated(p.Image, image) {
		image = p.Image
	}
	return false, s.deps.Store.Q.UpdatePgPooler(ctx, db.UpdatePgPoolerParams{Port: p.Port, Image: image, Settings: string(raw), UpdatedAt: now, InstanceID: id})
}

func (s *Service) setPoolerImage(ctx context.Context, id, image string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.poolerRow(ctx, id)
	if err != nil || p.Image == image {
		return err
	}
	return s.deps.Store.Q.UpdatePgPooler(ctx, db.UpdatePgPoolerParams{Port: p.Port, Image: image, Settings: p.Settings, UpdatedAt: store.Now(), InstanceID: id})
}

func (s *Service) restorePooler(ctx context.Context, log Logger, r db.PgInstance, previous string) error {
	if err := s.setPoolerImage(ctx, r.ID, previous); err != nil {
		return err
	}
	log.Logf("Returning the pooler to %s", ImageVersion(previous))
	return s.applyPooler(ctx, log, r)
}

func (s *Service) SubmitPoolerUpgrade(ctx context.Context, id, actor string) (string, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return "", err
	}
	if s.busy(ctx, r.ID, r.Name) {
		return "", ErrJobActive
	}
	p, err := s.poolerRow(ctx, id)
	if err != nil {
		return "", err
	}
	want := CurrentPooler()
	if !components.Outdated(p.Image, want) {
		return "", nil
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobPooler, Target: r.Name, LockKey: "pg:" + id, Actor: actor, Params: PoolerParams{ID: id, Action: poolerApply, Image: want}})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) SubmitUpgrade(ctx context.Context, id, actor string) (string, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return "", err
	}
	if err := s.startable(ctx, r.ID); err != nil {
		return "", err
	}
	if s.busy(ctx, r.ID, r.Name) {
		return "", ErrJobActive
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobUpgrade, Target: r.Name, LockKey: "pg:" + r.ID, Params: r.ID, Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) poolerPort(ctx context.Context) (int, error) {
	used := map[int]bool{}
	rows, err := s.deps.Store.Q.ListPgPoolers(ctx)
	if err != nil {
		return 0, err
	}
	for _, p := range rows {
		used[int(p.Port)] = true
	}
	inst, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return 0, err
	}
	for _, r := range inst {
		if r.Kind == KindManaged {
			used[int(r.Port)] = true
		}
	}
	for p := poolerPortFirst; p <= poolerPortLast; p++ {
		if !used[p] && hostres.PortFree(ctx, "127.0.0.1", p) {
			return p, nil
		}
	}
	return 0, invalid("port", "no free port between %d and %d", poolerPortFirst, poolerPortLast)
}

func (s *Service) RunPooler(ctx context.Context, log Logger, p PoolerParams) error {
	r, err := s.managedRow(ctx, p.ID)
	if err != nil {
		return err
	}
	switch p.Action {
	case poolerApply:
		if p.Image != "" {
			cur, err := s.poolerRow(ctx, p.ID)
			if err != nil {
				return err
			}
			if !components.Outdated(cur.Image, p.Image) {
				log.Logf("The pooler already runs %s", ImageLabel(cur.Image))
				return nil
			}
			p.Previous = cur.Image
			log.Logf("Upgrading the pooler from %s to %s", ImageLabel(cur.Image), ImageLabel(p.Image))
		}
		err := s.applyPoolerAt(ctx, log, r, p.Image)
		if err == nil && p.Image != "" {
			err = s.setPoolerImage(context.WithoutCancel(ctx), p.ID, p.Image)
		}
		if err != nil && p.First {
			log.Logf("The pooler did not start, it stays off: %v", err)
			if derr := s.dropPooler(context.WithoutCancel(ctx), log, r); derr != nil {
				log.Logf("Cleanup failed: %v", derr)
			}
		}
		if err != nil && !p.First && p.Previous != "" {
			if rerr := s.restorePooler(context.WithoutCancel(ctx), log, r, p.Previous); rerr != nil {
				err = errors.Join(err, fmt.Errorf("restore %s: %w", ImageVersion(p.Previous), rerr))
			}
		}
		return err
	case poolerRemove:
		return s.dropPooler(ctx, log, r)
	}
	return invalid("action", "unknown action")
}

func (s *Service) ensurePoolerAuth(ctx context.Context, r db.PgInstance, database, pw string) error {
	verifier, err := scramVerifier(pw)
	if err != nil {
		return err
	}
	return s.withRow(ctx, r, database, func(conn *pgx.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if err := dropForeignLookup(ctx, tx, r.Username); err != nil {
				return sqlErr(err)
			}
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT count(*) > 0 FROM pg_roles WHERE rolname = $1", poolerRole).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				if _, err := tx.Exec(ctx, "CREATE ROLE "+ident(poolerRole)+" LOGIN"); err != nil {
					return sqlErr(err)
				}
			}
			stmts := append([]string{"ALTER ROLE " + ident(poolerRole) + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD " + literal(verifier)}, poolerAuthSQL(r.Username)...)
			for _, q := range stmts {
				if _, err := tx.Exec(ctx, q); err != nil {
					return sqlErr(err)
				}
			}
			return nil
		})
	})
}

func dropForeignLookup(ctx context.Context, tx pgx.Tx, admin string) error {
	rows, err := tx.Query(ctx, "SELECT p.oid::regprocedure::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'ingrest' AND p.proname = 'pooler_auth' AND pg_get_userbyid(p.proowner) <> $1", admin)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, n := range names {
		if _, err := tx.Exec(ctx, "DROP ROUTINE "+n+" CASCADE"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ensurePoolerHba(ctx context.Context, log Logger, r db.PgInstance) error {
	cur, err := s.hbaOf(ctx, r)
	if err != nil {
		return err
	}
	if cur.Preset == "unknown" {
		log.Logf("pg_hba.conf has no panel preset, so the pooler rules are not added; make sure its rules let %s reach database %s from the instance network", poolerRole, r.Dbname)
		return nil
	}
	if strings.Contains(cur.Content, poolerHba(r.Dbname)) {
		return nil
	}
	log.Logf("Adding the pooler rules to pg_hba.conf (preset %s)", cur.Preset)
	_, err = s.setHba(ctx, r, PgHbaInput{Preset: cur.Preset, Extra: cur.Extra})
	return err
}

func fitBudget(in PgPoolerSettings, budget int) (PgPoolerSettings, bool) {
	limit := max(1, budget)
	if in.MaxDBConnections <= limit {
		return in, false
	}
	in.MaxDBConnections = limit
	in.DefaultPoolSize = min(in.DefaultPoolSize, limit)
	return in, true
}

func poolerSettings(ctx context.Context, conn *pgx.Conn, p db.PgPooler) (PgPoolerSettings, bool, error) {
	budget, err := budgetOf(ctx, conn)
	if err != nil {
		return PgPoolerSettings{}, false, err
	}
	set, cut := fitBudget(defaultsOf(settingsOf(p.Settings), budget), budget)
	return set, cut, nil
}

func (s *Service) syncPoolerConf(ctx context.Context, r db.PgInstance, p db.PgPooler, server *engine.ContainerState, conn *pgx.Conn) error {
	set, _, err := poolerSettings(ctx, conn, p)
	if err != nil {
		return err
	}
	socket, err := s.serverSocket(ctx, r, server, conn)
	if err != nil {
		return err
	}
	return s.pushPoolerConf(ctx, r, p, set, socket)
}

func (s *Service) pushPoolerConf(ctx context.Context, r db.PgInstance, p db.PgPooler, set PgPoolerSettings, socket bool) error {
	cur, err := os.ReadFile(filepath.Join(s.poolerDir(r.ID), "pgbouncer.ini"))
	if _, stale := s.poolerStale.Load(r.ID); !stale && err == nil && string(cur) == poolerIni(r, set, socket) {
		return nil
	}
	pw, err := s.poolerPassword(p)
	if err != nil {
		return err
	}
	if err := s.writePoolerFiles(r, set, pw, socket); err != nil {
		return err
	}
	if err := s.poolerAdmin(ctx, r, p, pw, "RELOAD"); err != nil {
		return err
	}
	s.poolerStale.Delete(r.ID)
	return nil
}

func (s *Service) writePoolerFiles(r db.PgInstance, set PgPoolerSettings, pw string, socket bool) error {
	s.poolerStale.Store(r.ID, true)
	dir := s.poolerDir(r.ID)
	if err := s.ownedDir(dir, 0o700, poolerUID, poolerGID); err != nil {
		return err
	}
	files := [][2]string{{"userlist.txt", poolerUserlist(pw)}, {"pgbouncer.ini", poolerIni(r, set, socket)}}
	for _, f := range files {
		if err := s.writeOwned(dir, f[0], strings.NewReader(f[1]), 0o600, poolerUID, poolerGID); err != nil {
			return err
		}
	}
	return nil
}

func poolerSpec(p db.PgPooler) string {
	h := sha256.Sum256([]byte(poolerSpecVersion + "|" + p.Image + "|" + strconv.Itoa(int(p.Port))))
	return hex.EncodeToString(h[:8])
}

func (s *Service) applyPooler(ctx context.Context, log Logger, r db.PgInstance) error {
	return s.applyPoolerAt(ctx, log, r, "")
}

func (s *Service) applyPoolerAt(ctx context.Context, log Logger, r db.PgInstance, image string) error {
	p, err := s.poolerRow(ctx, r.ID)
	if err != nil {
		return err
	}
	if image != "" {
		p.Image = image
	}
	pw, err := s.poolerPassword(p)
	if err != nil {
		return err
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if err := pull(ctx, cli, p.Image, log); err != nil {
		return err
	}
	log.Logf("Preparing role %s and the lookup function", poolerRole)
	if err := s.ensurePoolerAuth(ctx, r, "", pw); err != nil {
		return err
	}
	if err := s.ensurePoolerHba(ctx, log, r); err != nil {
		return err
	}
	if err := s.ensureSocketDir(r.ID); err != nil {
		return err
	}
	server, err := s.containerState(ctx, r)
	if err != nil {
		return err
	}
	var set PgPoolerSettings
	var cut, socket bool
	err = s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		if set, cut, err = poolerSettings(ctx, conn, p); err != nil {
			return err
		}
		socket, err = s.serverSocket(ctx, r, server, conn)
		return err
	})
	if err != nil {
		return err
	}
	if cut {
		log.Logf("max_db_connections lowered to %d: max_connections leaves no more for the pooler", set.MaxDBConnections)
	}
	if socket {
		log.Logf("The pooler reaches the server over its unix socket")
	} else {
		log.Logf("The pooler reaches the server over TCP: the server container predates the socket mount (recreate the instance to use it) or pg_hba.conf is not a current panel preset")
	}
	if err := s.writePoolerFiles(r, set, pw, socket); err != nil {
		return err
	}
	name := PoolerName(r.Name)
	spec := poolerSpec(p)
	rt, err := s.pickRuntime(ctx, r.Runtime)
	if err != nil {
		return err
	}
	st, err := rt.Container(ctx, name)
	if err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	if st != nil && st.Running && st.Labels[labelPoolerSpec] == spec {
		log.Logf("Reloading the pooler configuration")
		if err := s.poolerAdmin(ctx, r, p, pw, "RELOAD"); err != nil {
			return err
		}
	} else {
		if st != nil {
			log.Logf("Recreating %s", name)
			s.dropAdmin(r.ID)
			if err := stopPooler(ctx, cli, name); err != nil {
				return err
			}
		}
		if err := s.startPooler(ctx, cli, r, p, spec, log); err != nil {
			return err
		}
	}
	if err := s.waitPooler(ctx, r, p, pw); err != nil {
		return err
	}
	s.poolerStale.Delete(r.ID)
	log.Logf("Pooler %s answers on %s:%d and 127.0.0.1:%d", poolerVersion(p.Image), name, PoolerPort, p.Port)
	s.changed("updatePgPooler", r.Name)
	return nil
}

func (s *Service) startPooler(ctx context.Context, cli *client.Client, r db.PgInstance, p db.PgPooler, spec string, log Logger) error {
	name := PoolerName(r.Name)
	port, err := network.ParsePort(strconv.Itoa(PoolerPort) + "/tcp")
	if err != nil {
		return err
	}
	nofile := int64(65536)
	cfg := &container.Config{
		Image:        p.Image,
		User:         strconv.Itoa(poolerUID) + ":" + strconv.Itoa(poolerGID),
		Labels:       map[string]string{labelSystem: "true", labelComp: "pgbouncer", labelPG: r.ID, labelPoolerSpec: spec},
		ExposedPorts: network.PortSet{port: struct{}{}},
		StopSignal:   poolerStopSignal,
	}
	hc := &container.HostConfig{
		RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		NetworkMode:    container.NetworkMode(ContainerName(r.Name)),
		LogConfig:      engine.LogConfig(),
		PortBindings:   network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: strconv.Itoa(int(p.Port))}}},
		ReadonlyRootfs: true,
		CapDrop:        []string{"ALL"},
		SecurityOpt:    []string{"no-new-privileges"},
		Resources:      container.Resources{Memory: 64 << 20, Ulimits: []*container.Ulimit{{Name: "nofile", Soft: nofile, Hard: nofile}}},
		Mounts: []mount.Mount{
			{Type: mount.TypeBind, Source: s.poolerDir(r.ID), Target: "/etc/pgbouncer", ReadOnly: true},
			{Type: mount.TypeBind, Source: s.socketDir(r.ID), Target: poolerPGSocket, ReadOnly: true},
		},
	}
	return createAndStart(ctx, cli, log, name, cfg, hc)
}

func stopPooler(ctx context.Context, cli *client.Client, name string) error {
	return stopRemove(ctx, cli, name, poolerStopSignal, poolerStopWait)
}

func (s *Service) adminConn(ctx context.Context, r db.PgInstance, p db.PgPooler, pw string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(connString("127.0.0.1", int(p.Port), poolerRole, pw, "pgbouncer", "disable"))
	if err != nil {
		return nil, err
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, &ConnError{Err: err}
	}
	return conn, nil
}

func (s *Service) poolerAdmin(ctx context.Context, r db.PgInstance, p db.PgPooler, pw, command string) error {
	conn, err := s.adminConn(ctx, r, p, pw)
	if err != nil {
		return err
	}
	defer closeConn(conn)
	_, err = conn.Exec(ctx, command)
	if err != nil {
		return fmt.Errorf("pooler %s %s: %w", r.Name, strings.Fields(command)[0], err)
	}
	return nil
}

func (s *Service) waitPooler(ctx context.Context, r db.PgInstance, p db.PgPooler, pw string) error {
	deadline := time.Now().Add(poolerWait)
	var last error
	for time.Now().Before(deadline) {
		if last = s.poolerAdmin(ctx, r, p, pw, "SHOW VERSION"); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("the pooler does not answer: %w", last)
}

func (s *Service) dropPooler(ctx context.Context, log Logger, r db.PgInstance) error {
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	name := PoolerName(r.Name)
	log.Logf("Removing container %s", name)
	s.dropAdmin(r.ID)
	if err := stopPooler(ctx, cli, name); err != nil {
		return err
	}
	if err := os.RemoveAll(s.poolerDir(r.ID)); err != nil {
		return err
	}
	err = s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		for _, q := range []string{"DROP FUNCTION IF EXISTS ingrest.pooler_auth(text)", "DROP ROLE IF EXISTS " + ident(poolerRole)} {
			if _, err := conn.Exec(ctx, q); err != nil {
				return sqlErr(err)
			}
		}
		_, _ = conn.Exec(ctx, "DROP SCHEMA IF EXISTS ingrest")
		return nil
	})
	if err != nil {
		log.Logf("Role %s and the lookup function stay: %v", poolerRole, err)
	}
	if err := s.deps.Store.Q.DeletePgPooler(context.WithoutCancel(ctx), r.ID); err != nil {
		return err
	}
	if s.deps.Drift != nil {
		s.deps.Drift.Clear(poolerDriftKey(r.ID))
	}
	log.Logf("Pooler of %s is off", r.Name)
	s.changed("deletePgPooler", r.Name)
	return nil
}

func (s *Service) forgetPooler(ctx context.Context, id string) error {
	s.dropAdmin(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deps.Store.Q.DeletePgPooler(ctx, id)
}

func (s *Service) dropPoolerContainer(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) {
	name := PoolerName(r.Name)
	if _, err := cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err == nil {
		log.Logf("Removed container %s", name)
	} else if !cerrdefs.IsNotFound(err) {
		log.Logf("Container %s kept: %v", name, err)
	}
	_ = os.RemoveAll(s.poolerDir(r.ID))
}

type PgPool struct {
	Database  string  `json:"database"`
	User      string  `json:"user"`
	Mode      string  `json:"pool_mode"`
	Active    int     `json:"clients_active"`
	Waiting   int     `json:"clients_waiting"`
	ServerAct int     `json:"servers_active"`
	ServerIdl int     `json:"servers_idle"`
	MaxWait   float64 `json:"max_wait" doc:"Seconds the oldest waiting client has waited"`
}

func (s *Service) PoolerPools(ctx context.Context, id string) ([]PgPool, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.poolerRow(ctx, id)
	if err != nil {
		return nil, err
	}
	pw, err := s.poolerPassword(p)
	if err != nil {
		return nil, err
	}
	out := []PgPool{}
	err = s.adminQuery(ctx, r, p, pw, func(ctx context.Context, conn *pgx.Conn) error {
		out = out[:0]
		rows, err := conn.Query(ctx, "SHOW POOLS")
		if err != nil {
			return fmt.Errorf("pooler %s: %w", r.Name, err)
		}
		defer rows.Close()
		for rows.Next() {
			col := rawColumns(rows)
			if col["database"] == "pgbouncer" || col["user"] == poolerRole {
				continue
			}
			num := func(k string) int { n, _ := strconv.Atoi(col[k]); return n }
			pool := PgPool{Database: col["database"], User: col["user"], Mode: col["pool_mode"], Active: num("cl_active"), Waiting: num("cl_waiting"), ServerAct: num("sv_active"), ServerIdl: num("sv_idle")}
			pool.MaxWait = float64(num("maxwait")) + float64(num("maxwait_us"))/1e6
			out = append(out, pool)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

const (
	poolerPauseWait = 15 * time.Second
	poolerQuietWait = 10 * time.Second
)

func (s *Service) poolerCommand(ctx context.Context, r db.PgInstance, timeout time.Duration, command string) (bool, error) {
	p, err := s.poolerRow(ctx, r.ID)
	if errors.Is(err, ErrPoolerOff) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	pw, err := s.poolerPassword(p)
	if err != nil {
		return true, err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	return true, s.poolerAdmin(cctx, r, p, pw, command)
}

func (s *Service) holdPooler(ctx context.Context, log Logger, r db.PgInstance) func(ok bool) {
	s.notePause(ctx, r.ID, "RESUME", true)
	on, err := s.poolerCmd(ctx, r, poolerPauseWait, "PAUSE")
	if !on {
		s.notePause(ctx, r.ID, "RESUME", false)
		return func(bool) {}
	}
	var ce *ConnError
	switch {
	case errors.As(err, &ce):
		log.Logf("Pooler not paused, its clients get errors meanwhile: %v", err)
	case err != nil:
		log.Logf("Pooler still pausing after %s: running queries finish or fail when the server stops, new clients wait", poolerPauseWait)
	default:
		log.Logf("Pooler paused: its clients wait up to the query wait timeout")
	}
	return func(ok bool) {
		bg := context.WithoutCancel(ctx)
		if ok {
			if cur, err := s.row(bg, r.ID); err == nil {
				if err := s.refreshPoolerAuth(bg, log, cur); err != nil {
					log.Logf("Pooler login lookup not refreshed: %v", err)
				}
			}
		}
		if _, err := s.poolerCmd(bg, r, poolerPauseWait, "RESUME"); err != nil {
			log.Logf("Pooler not resumed: %v", err)
			return
		}
		s.notePause(bg, r.ID, "RESUME", false)
		log.Logf("Pooler resumed")
	}
}

func (s *Service) refreshPoolerAuth(ctx context.Context, log Logger, r db.PgInstance) error {
	if err := s.poolerAuthIn(ctx, r, ""); err != nil {
		return err
	}
	return s.ensurePoolerHba(ctx, log, r)
}

func (s *Service) poolerAuthIn(ctx context.Context, r db.PgInstance, database string) error {
	p, err := s.poolerRow(ctx, r.ID)
	if err != nil {
		return err
	}
	pw, err := s.poolerPassword(p)
	if err != nil {
		return err
	}
	return s.ensurePoolerAuth(ctx, r, database, pw)
}

func (s *Service) quietDB(ctx context.Context, r db.PgInstance, database string, kill bool) (func(), error) {
	if !identRe.MatchString(database) {
		return func() {}, nil
	}
	command := "PAUSE " + database
	if kill {
		command = "KILL " + database
	}
	undo := "RESUME " + database
	live := s.livePause(r.ID, undo)
	resume := func() {
		defer live()
		bg := context.WithoutCancel(ctx)
		if _, err := s.poolerCmd(bg, r, poolerQuietWait, undo); err == nil {
			s.notePause(bg, r.ID, undo, false)
		}
	}
	s.notePause(ctx, r.ID, undo, true)
	on, err := s.poolerCmd(ctx, r, poolerQuietWait, command)
	var ce *ConnError
	if !on || errors.As(err, &ce) {
		s.notePause(ctx, r.ID, undo, false)
		live()
		return func() {}, nil
	}
	if err != nil {
		resume()
		return nil, err
	}
	return resume, nil
}

func (s *Service) poolMode(ctx context.Context, r db.PgInstance, database string) string {
	p, err := s.poolerRow(ctx, r.ID)
	if err != nil {
		return ""
	}
	set := defaultsOf(settingsOf(p.Settings), 1)
	for _, d := range set.Databases {
		if d.Name == database {
			return d.PoolMode
		}
	}
	return set.PoolMode
}

func (s *Service) holdDB(ctx context.Context, log Logger, r db.PgInstance, database string) (func(), error) {
	if s.poolMode(ctx, r, database) == "transaction" {
		resume, err := s.quietDB(ctx, r, database, false)
		if err == nil {
			return resume, nil
		}
		log.Logf("Pooler did not pause %s within %s, disconnecting its clients: %v", database, poolerQuietWait, err)
	}
	return s.quietDB(ctx, r, database, true)
}

func (s *Service) checkPooler(ctx context.Context, r db.PgInstance, keys map[string]bool, server *engine.ContainerState, pr *probe) {
	key := poolerDriftKey(r.ID)
	p, err := s.poolerRow(ctx, r.ID)
	if errors.Is(err, ErrPoolerOff) {
		s.deps.Drift.Clear(key)
		return
	}
	keys[key] = true
	if err != nil {
		return
	}
	rt, err := s.pickRuntime(ctx, r.Runtime)
	if err != nil {
		return
	}
	st, err := rt.Container(ctx, PoolerName(r.Name))
	if err != nil && !cerrdefs.IsNotFound(err) {
		return
	}
	code := ""
	switch {
	case st != nil && s.poolerLooping(ctx, r, p, st):
		code = "pg_pooler_crashing"
	case st == nil || !st.Running:
		code = "pg_pooler_down"
	}
	if code == "" {
		s.deps.Drift.Clear(key)
		s.crashed.Delete("pooler." + r.ID)
		if st.Labels[labelPoolerSpec] == poolerSpec(p) {
			if conn, err := pr.open(ctx); err == nil {
				store.LogErr("sync pooler config of "+r.Name, s.syncPoolerConf(ctx, r, p, server, conn))
			}
		}
		return
	}
	s.deps.Drift.Set(drift.Item{Key: key, Code: code, Args: []string{r.Name}, Link: "/database/" + r.ID + "#pooler"})
	if _, seen := s.crashed.LoadOrStore("pooler."+r.ID, true); !seen && s.runner != nil {
		s.submitRepair(ctx, "pooler."+r.ID, jobs.Spec{Kind: JobPooler, Target: r.Name, LockKey: "pg:" + r.ID, Params: PoolerParams{ID: r.ID, Action: poolerApply}, Actor: "system"})
	}
}

func poolerDriftKey(id string) string {
	return "pg.pooler." + id
}

func (s *Service) poolerLooping(ctx context.Context, r db.PgInstance, p db.PgPooler, st *engine.ContainerState) bool {
	if st.Status == "restarting" {
		return true
	}
	if !st.Running || st.Restarts < 2 || time.Since(st.Started) > crashWindow {
		return false
	}
	pw, err := s.poolerPassword(p)
	if err != nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.poolerAdmin(cctx, r, p, pw, "SHOW VERSION") != nil
}

func (s *Service) poolerAddrs(ctx context.Context, r db.PgInstance) map[string]bool {
	if _, err := s.poolerRow(ctx, r.ID); err != nil {
		return nil
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return nil
	}
	res, err := cli.ContainerInspect(ctx, PoolerName(r.Name), client.ContainerInspectOptions{})
	if err != nil || res.Container.NetworkSettings == nil {
		return nil
	}
	out := map[string]bool{}
	for _, n := range res.Container.NetworkSettings.Networks {
		if n != nil && n.IPAddress.IsValid() {
			out[n.IPAddress.String()] = true
		}
	}
	return out
}

func statsRow(col map[string]string) (string, [3]float64, bool) {
	name := col["database"]
	if name == "pgbouncer" || !identRe.MatchString(name) {
		return "", [3]float64{}, false
	}
	num := func(k string) float64 { n, _ := strconv.ParseFloat(col[k], 64); return n }
	return name, [3]float64{num("avg_xact_count"), num("avg_query_count"), num("avg_wait_time") / 1000}, true
}

func rawColumns(rows pgx.Rows) map[string]string {
	col := map[string]string{}
	raw := rows.RawValues()
	for i, f := range rows.FieldDescriptions() {
		if i < len(raw) {
			col[f.Name] = string(raw[i])
		}
	}
	return col
}

func PoolerSeries(id string) string { return "pgb:" + id + "/" }

func (s *Service) PoolerGauges(ctx context.Context) []metrics.Gauge {
	rows, err := s.deps.Store.Q.ListPgPoolers(ctx)
	if err != nil {
		return nil
	}
	var out []metrics.Gauge
	for _, p := range rows {
		r, err := s.row(ctx, p.InstanceID)
		if err != nil || s.busy(ctx, r.ID, r.Name) {
			continue
		}
		stats, err := s.poolerStats(ctx, r, p)
		if err != nil {
			continue
		}
		for database, v := range stats {
			prefix := PoolerSeries(r.ID) + database
			out = append(out,
				metrics.Gauge{Series: prefix + ".tps", Value: v[0]},
				metrics.Gauge{Series: prefix + ".qps", Value: v[1]},
				metrics.Gauge{Series: prefix + ".wait", Value: v[2]},
			)
		}
	}
	return out
}

func (s *Service) poolerStats(ctx context.Context, r db.PgInstance, p db.PgPooler) (map[string][3]float64, error) {
	pw, err := s.poolerPassword(p)
	if err != nil {
		return nil, err
	}
	var out map[string][3]float64
	err = s.adminQuery(ctx, r, p, pw, func(ctx context.Context, conn *pgx.Conn) error {
		out = map[string][3]float64{}
		rows, err := conn.Query(ctx, "SHOW STATS")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if name, v, ok := statsRow(rawColumns(rows)); ok {
				out[name] = v
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type PoolWait struct {
	InstanceID string
	Instance   string
	Unknown    bool
	PgPool
}

func (s *Service) PoolWaits(ctx context.Context) ([]PoolWait, error) {
	rows, err := s.deps.Store.Q.ListPgPoolers(ctx)
	if err != nil {
		return nil, err
	}
	out := []PoolWait{}
	for _, p := range rows {
		r, err := s.row(ctx, p.InstanceID)
		if err != nil {
			continue
		}
		if s.busy(ctx, r.ID, r.Name) {
			out = append(out, PoolWait{InstanceID: r.ID, Instance: r.Name, Unknown: true})
			continue
		}
		pools, err := s.PoolerPools(ctx, r.ID)
		if err != nil {
			out = append(out, PoolWait{InstanceID: r.ID, Instance: r.Name, Unknown: true})
			continue
		}
		for _, pl := range pools {
			out = append(out, PoolWait{InstanceID: r.ID, Instance: r.Name, PgPool: pl})
		}
	}
	return out, nil
}
