package postgres

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/hostres"

	"github.com/ingrest-dev/ingrest/internal/metrics"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/tools"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

const viewWait = 8 * time.Second

type Runtimes interface {
	Runtimes(ctx context.Context) ([]engine.Runtime, []engine.Probe)
}

type Deps struct {
	Store      *store.Store
	Box        *secrets.Box
	Engines    Runtimes
	Tools      *tools.Tools
	Storage    func(ctx context.Context, storageID, sub string) (*WalgStorage, error)
	StorageAt  func(ctx context.Context, storageID, sub string, at time.Time) (*WalgStorage, error)
	HoldRefs   func() (release func())
	Data       string
	HostMemory func() int64
	OnChange   func(op, target string)
	Links      func(ctx context.Context, instance string) ([]PgLink, error)
	Rotated    func(ctx context.Context, instance, role, password, actor string) []PgLinkUpdate
	Drift      *drift.Board
	Metrics    *metrics.Service
	History    updlog.Recorder

	HostAddrs       func() []netip.Addr
	FirewallReady   func(ctx context.Context) (bool, error)
	FirewallChanged func(ctx context.Context) error
}

type Service struct {
	deps         Deps
	mu           sync.Mutex
	confLocks    sync.Map
	crashed      sync.Map
	stoppedMu    sync.Mutex
	tempMu       sync.Mutex
	readerLocks  sync.Map
	liveRuns     sync.Map
	roleLocks    sync.Map
	admins       sync.Map
	dialAdmin    func(ctx context.Context, r db.PgInstance, p db.PgPooler, pw string) (*pgx.Conn, error)
	now          func() time.Time
	runner       *jobs.Runner
	rpcOnce      sync.Once
	rpcs         *rpcState
	pitr         pitrState
	replPorts    atomic.Value
	receiverDown sync.Map
	slotDown     sync.Map
	poolerStale  sync.Map
	pauseMu      sync.Mutex
	livePauses   map[string]int

	move       func(src, dst string) error
	clear      func(dir string) error
	chownDir   func(path string, uid, gid int) error
	chownFile  func(f *os.File, uid, gid int) error
	chownData  func(dir string, uid int) error
	ready      func(ctx context.Context, r db.PgInstance, log Logger) error
	migrate    func(ctx context.Context, cli *client.Client, r db.PgInstance, image string, major int, workVol string, log Logger) error
	recovered  func(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger, resets []string) error
	currentWAL func(ctx context.Context, cli *client.Client, r db.PgInstance) (string, error)
	walgOf     func(ctx context.Context, r db.PgInstance, p db.PgPitr, log Logger) (*walg, *WalgStorage, error)
	viewOf     func(ctx context.Context, r db.PgInstance, p db.PgPitr, at time.Time, log Logger) (*walg, *WalgStorage, error)
	replayEnd  func(ctx context.Context, cli *client.Client, r db.PgInstance) (time.Time, error)
	reopenDB   func(ctx context.Context, r db.PgInstance, target string) error
	probe      func(ctx context.Context, cli *client.Client, r db.PgInstance) (bool, string, error)
	replConf   func(ctx context.Context, r db.PgInstance, stmts []string) error
	copyBase   func(ctx context.Context, cli *client.Client, r db.PgInstance, sb *db.PgStandby, log Logger) error
	poolerCmd  func(ctx context.Context, r db.PgInstance, timeout time.Duration, command string) (bool, error)
	streamed   func(ctx context.Context, r db.PgInstance) error
	setLogin   func(ctx context.Context, cli *client.Client, r db.PgInstance, pw string) error
	unpack     func(ctx context.Context, f baseFetch) error
	tool       func(ctx context.Context, r db.PgInstance, t toolSpec, out io.Writer) error

	promoteTick  time.Duration
	stall        time.Duration
	rpcWait      time.Duration
	fetchBackoff time.Duration
	downWait     time.Duration
	driftEvery   time.Duration
	fastFail     bool
	backupHeld   func(context.Context) bool
}

func NewService(deps Deps) *Service {
	s := &Service{deps: deps, now: time.Now, pitr: pitrState{pending: map[string]time.Time{}, cache: map[string]pitrCache{}, wake: make(chan struct{}, 1)}, move: moveEntries, clear: clearDir, chownDir: os.Chown, chownFile: (*os.File).Chown, chownData: chownTree}
	s.ready = s.waitReady
	s.migrate = s.runUpgradeHelper
	s.recovered = s.finishRecovery
	s.currentWAL = s.walInsertSegment
	s.walgOf = s.openWalg
	s.viewOf = s.openView
	s.replayEnd = s.lastReplay
	s.reopenDB = s.reopenDatabase
	s.probe = s.recoveryState
	s.replConf = s.replSettings
	s.copyBase = s.runBasebackup
	s.poolerCmd = s.poolerCommand
	s.streamed = s.waitStreaming
	s.setLogin = loginStatement
	s.tool = s.runTool
	s.unpack = s.unpackBase
	s.promoteTick, s.stall, s.fetchBackoff = promoteTick, promoteStall, 2*time.Second
	s.rpcWait = rpcTimeout * time.Second
	return s
}

func (s *Service) SetReplicaDownWait(d time.Duration) {
	if d > 0 {
		s.downWait = d
	}
}

func (s *Service) SetRestoreFastFail(on bool) { s.fastFail = on }

func (s *Service) SetBackupHold(held func(context.Context) bool) { s.backupHeld = held }

func (s *Service) scheduleHeld(ctx context.Context) bool {
	return s.backupHeld != nil && s.backupHeld(ctx)
}

func (s *Service) SetDriftEvery(d time.Duration) {
	if d > 0 {
		s.driftEvery = d
	}
}

func (s *Service) DriftInterval() time.Duration { return cmp.Or(s.driftEvery, DriftEvery) }

func (s *Service) changed(op, target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange(op, target)
	}
}

func (s *Service) row(ctx context.Context, id string) (db.PgInstance, error) {
	r, err := s.deps.Store.Q.GetPgInstance(ctx, id)
	return store.LocalRow(r, r.NodeID, err, ErrNotFound)
}

func (s *Service) password(r db.PgInstance) (string, error) {
	raw, err := s.deps.Box.Open(r.Password, "pg-instance:"+r.ID)
	return string(raw), err
}

func (s *Service) dumpDir(id string) string {
	return filepath.Join(s.deps.Data, "postgres", id, "dumps")
}

func generatePassword() string {
	return randutil.FromAlphabet(28, "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789")
}

func connString(host string, port int, user, password, dbname, sslmode string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: "/" + dbname}
	q := url.Values{}
	q.Set("sslmode", sslmode)
	q.Set("application_name", "ingrest")
	q.Set("connect_timeout", "5")
	u.RawQuery = q.Encode()
	return u.String()
}

const adminSearchPath = "pg_catalog, pg_temp"

func createExtension(ctx context.Context, conn *pgx.Conn, name string) error {
	return createExtensionIn(ctx, conn, dumpExtension{name: name}, "")
}

func createExtensionIn(ctx context.Context, conn *pgx.Conn, e dumpExtension, owner string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cascade := ""
	if e.cascade {
		cascade = " CASCADE"
	}
	if e.schema == "" {
		schema, err := extensionSchema(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_catalog.set_config('search_path', $1, true)", ident(schema)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+ident(e.name)+cascade); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)", e.schema).Scan(&exists); err != nil {
		return err
	}
	stmts := []string{fmt.Sprintf("CREATE EXTENSION IF NOT EXISTS %s WITH SCHEMA %s%s", ident(e.name), ident(e.schema), cascade)}
	if !exists {
		stmts = []string{"CREATE SCHEMA " + ident(e.schema), stmts[0], fmt.Sprintf("ALTER SCHEMA %s OWNER TO %s", ident(e.schema), ident(owner))}
	}
	for _, q := range stmts {
		if _, err := tx.Exec(ctx, q); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func extensionSchema(ctx context.Context, tx pgx.Tx) (string, error) {
	var def, user string
	if err := tx.QueryRow(ctx, "SELECT reset_val, current_user FROM pg_catalog.pg_settings WHERE name = 'search_path'").Scan(&def, &user); err != nil {
		return "", err
	}
	names, _ := splitIdents(def)
	for _, n := range names {
		if n == "$user" {
			n = user
		}
		if n == "pg_catalog" || strings.HasPrefix(n, "pg_temp") {
			continue
		}
		var super bool
		err := tx.QueryRow(ctx, "SELECT r.rolsuper FROM pg_catalog.pg_namespace n JOIN pg_catalog.pg_roles r ON r.oid = n.nspowner WHERE n.nspname = $1", n).Scan(&super)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		if super {
			return n, nil
		}
	}
	return "public", nil
}

func (s *Service) connect(ctx context.Context, r db.PgInstance, dbname string) (*pgx.Conn, error) {
	pw, err := s.password(r)
	if err != nil {
		return nil, err
	}
	if dbname == "" {
		dbname = r.Dbname
	}
	cfg, err := pgx.ParseConfig(connString(r.Host, int(r.Port), r.Username, pw, dbname, r.Sslmode))
	if err != nil {
		return nil, err
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgconn.PgConn) error {
		return c.Exec(ctx, "SET search_path = "+adminSearchPath).Close()
	}
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, connFailure(err, func() error { return s.connState(ctx, r) })
	}
	return conn, nil
}

func (s *Service) down(ctx context.Context, r db.PgInstance) bool {
	if r.Kind != KindManaged {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	st, err := s.containerState(ctx, r)
	return err == nil && (st == nil || !st.Running)
}

func (s *Service) connState(ctx context.Context, r db.PgInstance) error {
	if r.Kind != KindManaged {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	switch {
	case s.down(ctx, r):
		return ErrStopped
	case s.busy(ctx, r.ID, r.Name):
		return ErrJobActive
	}
	return nil
}

func connFailure(err error, probe func() error) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && !strings.HasPrefix(pe.Code, "57P") {
		return &ConnError{Err: err}
	}
	return &ConnError{Err: err, probe: probe}
}

type ConnError struct {
	Err   error
	Lost  bool
	probe func() error
}

func (e *ConnError) Error() string {
	if e.Lost {
		return "connection lost: " + e.Err.Error()
	}
	return "cannot connect: " + e.Err.Error()
}
func (e *ConnError) Unwrap() error { return e.Err }

func (e *ConnError) state() error {
	if e.probe == nil {
		return nil
	}
	return e.probe()
}

type MissingDBError struct {
	Name string
	Err  error
}

func (e *MissingDBError) Error() string   { return "database " + e.Name + " does not exist" }
func (e *MissingDBError) Unwrap() []error { return []error{ErrMissing, e.Err} }

func missingDB(err error, name string) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "3D000" && name != "" {
		return &MissingDBError{Name: name, Err: pe}
	}
	return err
}

func maintenanceDB(err error, name string) error {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok && pe.Code == "3D000" {
		return fielderr.New(pe, "dbname", "database %s does not exist", name)
	}
	return err
}

func closeConn(c *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.Close(ctx)
}

func (s *Service) with(ctx context.Context, id, dbname string, fn func(conn *pgx.Conn, r db.PgInstance) error) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	return s.withRow(ctx, r, dbname, func(conn *pgx.Conn) error { return fn(conn, r) })
}

func (s *Service) withRow(ctx context.Context, r db.PgInstance, dbname string, fn func(conn *pgx.Conn) error) error {
	conn, err := s.connect(ctx, r, dbname)
	if err != nil {
		return missingDB(err, dbname)
	}
	defer closeConn(conn)
	err = fn(conn)
	if lostOn(ctx, conn, err) {
		return s.connLost(ctx, r, err)
	}
	return err
}

func lostOn(ctx context.Context, conn *pgx.Conn, err error) bool {
	return err != nil && conn.IsClosed() && ctx.Err() == nil && lostConn(err)
}

func (s *Service) connLost(ctx context.Context, r db.PgInstance, err error) error {
	return &ConnError{Err: err, Lost: true, probe: func() error { return s.connState(ctx, r) }}
}

func lostConn(err error) bool {
	if tooLarge(err) {
		return false
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return strings.HasPrefix(pe.Code, "57P")
	}
	if se, ok := errors.AsType[*SQLError](err); ok {
		return strings.HasPrefix(se.Code, "57P")
	}
	return true
}

func (s *Service) List(ctx context.Context) ([]PgInstance, error) {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]PgInstance, len(rows))
	var wg sync.WaitGroup
	for i, r := range rows {
		wg.Go(func() { out[i] = s.view(ctx, r) })
	}
	wg.Wait()
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*PgInstance, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	v := s.view(ctx, r)
	return &v, nil
}

func (s *Service) view(ctx context.Context, r db.PgInstance) PgInstance {
	v := s.viewState(ctx, r)
	if r.Kind == KindManaged {
		v.Standby = s.standbyInfo(ctx, r, v.State == "running")
		v.Fenced, _ = s.fenced(ctx, r.ID)
		v.UnfencedAt = s.unfencedAt(ctx, r.ID)
		if rows, err := s.deps.Store.Q.ListPgReplicas(ctx, r.ID); err == nil {
			v.Replicas = len(rows)
		}
		v.Components = s.components(ctx, r)
	}
	return v
}

func (s *Service) components(ctx context.Context, r db.PgInstance) *PgComponents {
	c := &PgComponents{Pitr: "off", Pooler: "off"}
	if p, err := s.pitrRow(ctx, r.ID); err == nil {
		if p.Enabled == 1 {
			c.Pitr = "on"
		}
		if it, ok := s.deps.Drift.Get("pg.pitr." + r.ID); ok {
			c.Pitr = "failing"
			if len(it.Args) > 1 {
				c.PitrError = it.Args[1]
			}
		}
	}
	if _, err := s.poolerRow(ctx, r.ID); err == nil {
		pctx, cancel := context.WithTimeout(ctx, viewWait)
		defer cancel()
		c.Pooler, _ = s.poolerState(pctx, r)
	}
	return c
}

func (s *Service) viewState(ctx context.Context, r db.PgInstance) PgInstance {
	ctx, cancel := context.WithTimeout(ctx, viewWait)
	defer cancel()
	v := PgInstance{ID: r.ID, Name: r.Name, Kind: r.Kind, Major: int(r.Major), Image: r.Image, Runtime: r.Runtime, Host: r.Host, Port: int(r.Port), User: r.Username, SSLMode: r.Sslmode, DBName: r.Dbname, State: "unknown", CreatedAt: r.CreatedAt}
	if in, err := intentOf(r); err == nil && in != nil {
		v.Interrupted = strings.ReplaceAll(in.Op, "_", " ")
		v.InterruptedVolumes = in.volumes()
	}
	if r.Kind == KindManaged {
		v.Container = ContainerName(r.Name)
		v.Network = ContainerName(r.Name)
		if img, ok := CurrentImage(int(r.Major)); ok && components.Outdated(r.Image, img) {
			v.Upgrade = ImageVersion(img)
		}
		for _, m := range Majors() {
			if m > int(r.Major) {
				v.Majors = append(v.Majors, m)
			}
		}
		if r.PrevVolume != "" {
			v.Previous = &PgPrevious{Major: int(r.PrevMajor), Image: r.PrevImage, Volume: r.PrevVolume}
		}
		st, err := s.containerState(ctx, r)
		switch {
		case err != nil:
			v.State, v.Error = "unknown", err.Error()
			return v
		case st == nil:
			v.State, v.Recreate = "missing", true
			return v
		case !st.Running:
			v.State = "stopped"
			return v
		}
		ep, _ := s.activeEndpoint(ctx, r.ID)
		v.Recreate = v.Upgrade == "" && (st.Labels[labelSpec] != specVersion || st.Labels[labelEndpoint] != endpointLabel(ep))
		v.StartedAt = &st.Started
	}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := s.connect(sctx, r, "")
	if err != nil {
		v.State, v.Error, v.AuthFailed = "unreachable", err.Error(), authFailed(err)
		return v
	}
	defer closeConn(conn)
	v.State = "running"
	var num int
	var hit sql.NullFloat64
	err = conn.QueryRow(sctx, `SELECT current_setting('server_version'), current_setting('server_version_num')::int, current_setting('max_connections')::int,
		(SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'),
		(SELECT coalesce(sum(pg_database_size(datname)), 0)::bigint FROM pg_database WHERE datallowconn AND has_database_privilege(datname, 'CONNECT')),
		(SELECT count(*) FROM pg_database WHERE NOT datistemplate),
		(SELECT sum(blks_hit)::float8 / nullif(sum(blks_hit + blks_read), 0) FROM pg_stat_database),
		coalesce((SELECT array_agg(name ORDER BY name) FROM pg_settings WHERE pending_restart), '{}')`).
		Scan(&v.Version, &num, &v.MaxConn, &v.Connections, &v.Size, &v.Databases, &hit, &v.Pending)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.Version, _, _ = strings.Cut(v.Version, " ")
	v.CacheHit = hit.Float64
	if major := num / 10000; major != int(r.Major) {
		v.Major = major
		if r.Kind == KindExternal {
			_ = s.deps.Store.Q.SetPgVersion(context.WithoutCancel(ctx), db.SetPgVersionParams{Major: int64(major), Image: r.Image, UpdatedAt: r.UpdatedAt, ID: r.ID})
		}
	}
	return v
}

func unique(err error) error {
	if store.IsUniqueViolation(err) {
		return invalid("name", "an instance with this name exists")
	}
	return err
}

func (s *Service) PrepareManaged(ctx context.Context, in PgCreateInput) (*PgInstance, error) {
	if in.Major == 0 {
		in.Major = DefaultMajor()
	}
	image, ok := CurrentImage(in.Major)
	if !ok {
		return nil, invalid("major", "supported versions: %v", Majors())
	}
	return s.prepareManaged(ctx, in, image)
}

func (s *Service) prepareManaged(ctx context.Context, in PgCreateInput, image string) (*PgInstance, error) {
	if err := validName(in.Name); err != nil {
		return nil, err
	}
	rt, err := s.pickRuntime(ctx, in.Runtime)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	used := map[int]bool{}
	for _, r := range rows {
		if r.Kind == KindManaged {
			used[int(r.Port)] = true
		}
	}
	if in.Port == 0 {
		for p := 5432; p < 5532; p++ {
			if !used[p] && hostres.PortFree(ctx, "127.0.0.1", p) {
				in.Port = p
				break
			}
		}
		if in.Port == 0 {
			return nil, invalid("port", "no free port between 5432 and 5531")
		}
	} else if used[in.Port] || !hostres.PortFree(ctx, "127.0.0.1", in.Port) {
		return nil, invalid("port", "port %d is in use", in.Port)
	}
	if st, err := rt.Container(ctx, ContainerName(in.Name)); err == nil && st != nil {
		return nil, invalid("name", "container %s already exists", ContainerName(in.Name))
	}
	if cli, err := s.client(ctx, db.PgInstance{Runtime: string(rt.Kind())}); err == nil {
		if _, err := cli.VolumeInspect(ctx, ContainerName(in.Name), client.VolumeInspectOptions{}); err == nil {
			return nil, invalid("name", "volume %s already exists; remove it or pick another name", ContainerName(in.Name))
		}
	}
	id := uuid.Must(uuid.NewV7()).String()
	sealed, err := s.deps.Box.Seal([]byte(generatePassword()), "pg-instance:"+id)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	if err := unique(s.deps.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{
		ID: id, NodeID: store.LocalNode, Name: in.Name, Kind: KindManaged, Major: int64(in.Major), Image: image, Runtime: string(rt.Kind()),
		Host: "127.0.0.1", Port: int64(in.Port), Username: "postgres", Password: sealed, Sslmode: "disable", Dbname: "postgres", CreatedAt: now, UpdatedAt: now,
	})); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func (s *Service) Connect(ctx context.Context, in PgConnectInput) (*PgInstance, error) {
	if err := validName(in.Name); err != nil {
		return nil, err
	}
	if in.Password == nil {
		return nil, invalid("password", "enter the password")
	}
	r, err := s.external(in, nil)
	if err != nil {
		return nil, err
	}
	r.ID = uuid.Must(uuid.NewV7()).String()
	if r.Password, err = s.deps.Box.Seal([]byte(*in.Password), "pg-instance:"+r.ID); err != nil {
		return nil, err
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return nil, maintenanceDB(err, r.Dbname)
	}
	var num int
	err = conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&num)
	closeConn(conn)
	if err != nil {
		return nil, err
	}
	r.Major = int64(num / 10000)
	now := store.Now()
	if err := unique(s.deps.Store.Q.InsertPgInstance(ctx, db.InsertPgInstanceParams{
		ID: r.ID, NodeID: store.LocalNode, Name: r.Name, Kind: KindExternal, Major: r.Major, Host: r.Host, Port: r.Port, Username: r.Username, Password: r.Password, Sslmode: r.Sslmode, Dbname: r.Dbname, CreatedAt: now, UpdatedAt: now,
	})); err != nil {
		return nil, err
	}
	return s.Get(ctx, r.ID)
}

func (s *Service) external(in PgConnectInput, old *db.PgInstance) (db.PgInstance, error) {
	in.Host = strings.TrimSpace(in.Host)
	if err := validHost("host", in.Host); err != nil {
		return db.PgInstance{}, err
	}
	if in.Port == 0 {
		in.Port = 5432
	}
	if in.SSLMode == "" {
		in.SSLMode = "prefer"
	}
	if in.DBName == "" {
		in.DBName = "postgres"
	}
	r := db.PgInstance{Name: in.Name, Kind: KindExternal, Host: in.Host, Port: int64(in.Port), Username: strings.TrimSpace(in.User), Sslmode: in.SSLMode, Dbname: in.DBName}
	if old != nil {
		r.ID, r.Major, r.Password, r.CreatedAt = old.ID, old.Major, old.Password, old.CreatedAt
	}
	return r, nil
}

func (s *Service) Update(ctx context.Context, id string, in PgConnectInput) (*PgInstance, error) {
	old, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if old.Kind != KindExternal {
		return nil, ErrExternal
	}
	if err := validName(in.Name); err != nil {
		return nil, err
	}
	r, err := s.external(in, &old)
	if err != nil {
		return nil, err
	}
	if in.Password == nil && needsPassword(old, r) {
		return nil, invalid("password", "enter the password again when the address, the user or a weaker TLS mode is set")
	}
	if in.Password != nil {
		if r.Password, err = s.deps.Box.Seal([]byte(*in.Password), "pg-instance:"+id); err != nil {
			return nil, err
		}
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return nil, maintenanceDB(err, r.Dbname)
	}
	closeConn(conn)
	if err := unique(s.deps.Store.Q.UpdatePgInstance(ctx, db.UpdatePgInstanceParams{Name: r.Name, Major: r.Major, Image: "", Host: r.Host, Port: r.Port, Username: r.Username, Password: r.Password, Sslmode: r.Sslmode, Dbname: r.Dbname, UpdatedAt: store.Now(), ID: id})); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

var sslRank = map[string]int{"disable": 0, "allow": 1, "prefer": 2, "require": 3, "verify-ca": 4, "verify-full": 5}

func needsPassword(old, next db.PgInstance) bool {
	return next.Host != old.Host || next.Port != old.Port || next.Username != old.Username || sslRank[next.Sslmode] < sslRank[old.Sslmode]
}

func (s *Service) Forget(ctx context.Context, id string) (string, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", err
	}
	if r.Kind == KindExternal {
		s.dropReader(ctx, r)
		s.dropLeftRuns(ctx, r)
	}
	if err := s.keepPitrKey(ctx, r); err != nil {
		return "", err
	}
	ep, eerr := s.endpointRow(ctx, id)
	sb, serr := s.standbyRow(ctx, id)
	if err := s.deps.Store.Q.DeletePgInstance(ctx, id); err != nil {
		return "", err
	}
	for _, key := range []string{tempKey(id), runKey(id), fenceKey(id), unfencedKey(id), pausedKey(id)} {
		store.LogErr("forget instance setting", s.deps.Store.Q.DeleteSetting(ctx, key))
	}
	if ep != nil || sb != nil || eerr != nil || serr != nil {
		if err := s.firewallChanged(ctx); err != nil {
			slog.Warn("firewall after removing a PostgreSQL instance", "instance", r.Name, "err", err)
		}
	}
	s.readerLocks.Delete(id)
	s.roleLocks.Delete(id)
	s.markStopped(ctx, id, false)
	_ = os.RemoveAll(filepath.Join(s.deps.Data, "postgres", id))
	return r.Name, nil
}

func (s *Service) Credentials(ctx context.Context, id, role string) (string, *time.Time, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", nil, err
	}
	if role == r.Username {
		pw, err := s.password(r)
		return pw, nil, err
	}
	sec, err := s.deps.Store.Q.GetPgSecret(ctx, db.GetPgSecretParams{InstanceID: id, Role: role})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	raw, err := s.deps.Box.Open(sec.Password, "pg-role:"+id+":"+role)
	return string(raw), &sec.RotatedAt, err
}

func (s *Service) storeSecret(ctx context.Context, id, role, password string) error {
	sealed, err := s.deps.Box.Seal([]byte(password), "pg-role:"+id+":"+role)
	if err != nil {
		return err
	}
	return s.deps.Store.Q.UpsertPgSecret(context.WithoutCancel(ctx), db.UpsertPgSecretParams{InstanceID: id, Role: role, Password: sealed, RotatedAt: store.Now()})
}

type PgEndpoint struct {
	Mode string `json:"mode" enum:"container,host,ssh,pooler,pooler_host" doc:"pooler and pooler_host go through PgBouncer in transaction mode unless the database is listed with session mode"`
	Host string `json:"host"`
	Port int    `json:"port"`
	URL  string `json:"url" doc:"Connection URL without the password"`
	Note string `json:"note,omitempty"`
}

func (s *Service) Endpoints(ctx context.Context, id, database, role string) ([]PgEndpoint, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if role == "" {
		role = database
	}
	mk := func(mode, host string, port int, ssl string) PgEndpoint {
		u := url.URL{Scheme: "postgres", User: url.User(role), Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: "/" + database, RawQuery: "sslmode=" + ssl}
		return PgEndpoint{Mode: mode, Host: host, Port: port, URL: u.String()}
	}
	if r.Kind == KindExternal {
		return []PgEndpoint{mk("host", r.Host, int(r.Port), r.Sslmode)}, nil
	}
	out := []PgEndpoint{mk("container", ContainerName(r.Name), 5432, "disable"), mk("host", "127.0.0.1", int(r.Port), "disable")}
	ssh := mk("ssh", "localhost", 15432, "disable")
	ssh.Note = fmt.Sprintf("ssh -L 15432:127.0.0.1:%d <user>@<server>", r.Port)
	out = append(out, ssh)
	if p, err := s.poolerRow(ctx, id); err == nil {
		out = append(out, mk("pooler", PoolerName(r.Name), PoolerPort, "disable"), mk("pooler_host", "127.0.0.1", int(p.Port), "disable"))
	}
	return out, nil
}
