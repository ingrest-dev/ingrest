package postgres

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobStandbySeed   = "postgres.standby.seed"
	standbyPreparing = "preparing"
	standbySeeding   = "seeding"
	standbyStreaming = "streaming"
	standbyFailed    = "failed"
	standbyPromoted  = "promoted"
	streamWait       = 2 * time.Minute
	replicaDownWait  = 5 * time.Minute
)

var (
	ErrStandby    = errors.New("the instance is a read-only standby")
	progressRe    = regexp.MustCompile(`(\d+)/(\d+) kB \((\d+)%\)`)
	standbyConfRe = regexp.MustCompile(`^\s*(archive_[a-z_]+|recovery_[a-z_]+|restore_command|primary_conninfo|primary_slot_name)\s*=`)
)

type PgStandbyInput struct {
	Name            string `json:"name" minLength:"1" maxLength:"31" doc:"Name of the standby instance on this server"`
	Major           int    `json:"major" doc:"Major version of the primary"`
	PrimaryInstance string `json:"primary_instance" format:"uuid"`
	PrimaryLabel    string `json:"primary_label" maxLength:"64" doc:"Where the primary runs, usually the node name"`
	Host            string `json:"host" minLength:"7" maxLength:"15" doc:"Advertised address of the primary"`
	Port            int    `json:"port" minimum:"1" maximum:"65535"`
}

type PgStandbyPrepared struct {
	Instance string `json:"instance" doc:"Id of the new standby instance"`
	Role     string `json:"role"`
	CSR      string `json:"csr" doc:"Certificate request for the primary to sign"`
	Source   string `json:"source" doc:"Address this server connects to the primary from, as far as its routes tell"`
}

type PgStandbySeedInput struct {
	Cert          string            `json:"cert" maxLength:"8192"`
	CA            string            `json:"ca" maxLength:"8192"`
	Host          string            `json:"host" minLength:"7" maxLength:"15"`
	Port          int               `json:"port" minimum:"1" maximum:"65535"`
	Slot          string            `json:"slot" maxLength:"63"`
	User          string            `json:"user" minLength:"1" maxLength:"63"`
	Password      string            `json:"password" minLength:"1" maxLength:"256"`
	DBName        string            `json:"dbname" minLength:"1" maxLength:"63"`
	Major         int               `json:"major"`
	StandbyParams map[string]string `json:"standby_params,omitempty"`
}

type PgStandbyInfo struct {
	PrimaryInstance string     `json:"primary_instance"`
	PrimaryLabel    string     `json:"primary_label"`
	Host            string     `json:"host"`
	Port            int        `json:"port"`
	State           string     `json:"state" enum:"preparing,seeding,streaming,failed,promoted"`
	Error           string     `json:"error,omitempty"`
	Receiver        string     `json:"receiver,omitempty" doc:"WAL receiver status: streaming, startup, stopping and so on; empty when not connected"`
	ReceivedLSN     string     `json:"received_lsn,omitempty"`
	ReplayLSN       string     `json:"replay_lsn,omitempty"`
	ReplayDelayMs   *int64     `json:"replay_delay_ms,omitempty" doc:"Time since the last replayed transaction was committed on the primary; grows while the primary is idle"`
	LastMessageAt   *time.Time `json:"last_message_at,omitempty"`
	PromotedAt      *time.Time `json:"promoted_at,omitempty"`
}

func (s *Service) standbyRow(ctx context.Context, id string) (*db.PgStandby, error) {
	sb, err := s.deps.Store.Q.GetPgStandby(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sb, nil
}

func (s *Service) activeStandby(ctx context.Context, id string) (db.PgInstance, *db.PgStandby, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return r, nil, err
	}
	sb, err := s.standbyRow(ctx, id)
	if err != nil {
		return r, nil, err
	}
	if sb == nil || sb.State == standbyPromoted {
		return r, nil, fmt.Errorf("%w: not a standby", ErrNotFound)
	}
	return r, sb, nil
}

func (s *Service) writable(ctx context.Context, id string) error {
	sb, err := s.standbyRow(ctx, id)
	if err != nil {
		return err
	}
	if sb != nil && sb.State != standbyPromoted {
		return ErrStandby
	}
	return nil
}

func sourceFor(ctx context.Context, host string, port int) string {
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp4", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return ""
	}
	defer func() { _ = c.Close() }()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}

func (s *Service) PrepareStandby(ctx context.Context, in PgStandbyInput) (*PgStandbyPrepared, error) {
	host, err := ipv4Field("host", in.Host)
	if err != nil {
		return nil, err
	}
	if _, ok := CurrentImage(in.Major); !ok {
		if in.Major < DefaultMajor() {
			return nil, invalid("major", "PostgreSQL %d is not supported any more; upgrade the primary to %d first", in.Major, DefaultMajor())
		}
		return nil, invalid("major", "this server runs PostgreSQL %v; update the panel here to replicate %d", Majors(), in.Major)
	}
	if _, err := uuid.Parse(in.PrimaryInstance); err != nil {
		return nil, invalid("primary_instance", "instance id expected")
	}
	inst, err := s.PrepareManaged(ctx, PgCreateInput{Name: in.Name, Major: in.Major})
	if err != nil {
		return nil, err
	}
	role := replRole(inst.ID)
	csr, key, err := clientCSR(role)
	if err == nil {
		var sealed []byte
		if sealed, err = s.deps.Box.Seal(key, "pg-repl-key:"+inst.ID); err == nil {
			now := s.now().UTC()
			err = s.deps.Store.Q.InsertPgStandby(ctx, db.InsertPgStandbyParams{
				InstanceID: inst.ID, PrimaryInstance: in.PrimaryInstance, PrimaryLabel: strings.TrimSpace(in.PrimaryLabel), Host: host.String(), Port: int64(in.Port),
				Role: role, ClientKey: sealed, State: standbyPreparing, CreatedAt: now, UpdatedAt: now,
			})
		}
	}
	if err != nil {
		_, _ = s.Forget(context.WithoutCancel(ctx), inst.ID)
		return nil, err
	}
	s.changed("createPgInstance", in.Name)
	return &PgStandbyPrepared{Instance: inst.ID, Role: role, CSR: string(csr), Source: sourceFor(ctx, host.String(), in.Port)}, nil
}

func (s *Service) SeedStandby(ctx context.Context, id string, in PgStandbySeedInput) error {
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	r, sb, err := s.activeStandby(ctx, id)
	if err != nil {
		return err
	}
	if in.Major != int(r.Major) {
		return invalid("major", "the standby runs PostgreSQL %d, the primary %d", r.Major, in.Major)
	}
	host, err := ipv4Field("host", in.Host)
	if err != nil {
		return err
	}
	if in.Slot != sb.Role {
		return invalid("slot", "slot %s expected", sb.Role)
	}
	if err := validIdent("user", in.User); err != nil && in.User != "postgres" {
		return err
	}
	if err := verifyClient(in.CA, in.Cert, sb.Role); err != nil {
		return err
	}
	params, _ := json.Marshal(in.StandbyParams)
	pw, err := s.deps.Box.Seal([]byte(in.Password), "pg-instance:"+id)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	return s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := q.SeedPgStandby(ctx, db.SeedPgStandbyParams{Host: host.String(), Port: int64(in.Port), CaCert: in.CA, ClientCert: in.Cert, Params: string(params), State: standbySeeding, UpdatedAt: now, InstanceID: id}); err != nil {
			return err
		}
		return q.SetPgLogin(ctx, db.SetPgLoginParams{Username: in.User, Password: pw, Dbname: in.DBName, UpdatedAt: now, ID: id})
	})
}

func verifyClient(caPEM, certPEM, cn string) error {
	roots, err := poolOf(caPEM)
	if err != nil {
		return invalid("ca", "%v", err)
	}
	leaf, err := parseCertPEM(certPEM)
	if err != nil {
		return invalid("cert", "%v", err)
	}
	if leaf.Subject.CommonName != cn {
		return invalid("cert", "issued to %s, not %s", leaf.Subject.CommonName, cn)
	}
	if _, err := leaf.Verify(verifyClientOpts(roots)); err != nil {
		return invalid("cert", "%v", err)
	}
	return nil
}

func (s *Service) standbyConninfo(r db.PgInstance, sb *db.PgStandby) string {
	parts := []string{
		"host=" + sb.Host, "port=" + strconv.Itoa(int(sb.Port)), "user=" + sb.Role, "application_name=" + sb.Role,
		"sslmode=verify-full", "sslrootcert=" + tlsMount + "/ca.crt", "sslcert=" + tlsMount + "/client.crt", "sslkey=" + tlsMount + "/client.key",
		"connect_timeout=10", "keepalives_idle=30", "keepalives_interval=10", "keepalives_count=3",
	}
	if r.Major >= 17 {
		parts = append(parts, "sslnegotiation=direct")
	}
	return strings.Join(parts, " ")
}

func (s *Service) writeStandbyTLS(r db.PgInstance, sb *db.PgStandby) error {
	key, err := s.deps.Box.Open(sb.ClientKey, "pg-repl-key:"+r.ID)
	if err != nil {
		return err
	}
	return s.writeTLSFiles(r.ID, map[string][]byte{"ca.crt": []byte(sb.CaCert), "client.crt": []byte(sb.ClientCert), "client.key": key})
}

func (s *Service) RunStandbySeed(ctx context.Context, log Logger, id string) (err error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	sb, err := s.standbyRow(ctx, id)
	if err != nil {
		return err
	}
	if sb == nil || sb.State == standbyPromoted || sb.ClientCert == "" {
		return fmt.Errorf("%w: nothing to seed", ErrNotFound)
	}
	bg := context.WithoutCancel(ctx)
	defer func() {
		state, msg := standbyStreaming, ""
		if err != nil {
			state, msg = standbyFailed, err.Error()
		}
		store.LogErr("record standby state", s.deps.Store.Q.SetPgStandbyState(bg, db.SetPgStandbyStateParams{State: state, Error: msg, UpdatedAt: s.now().UTC(), InstanceID: id}))
		s.changed("updatePgInstance", r.Name)
	}()
	store.LogErr("record standby state", s.deps.Store.Q.SetPgStandbyState(bg, db.SetPgStandbyStateParams{State: standbySeeding, UpdatedAt: s.now().UTC(), InstanceID: id}))
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	name := ContainerName(r.Name)
	if err := stopAndRemove(ctx, cli, name); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	if _, err := cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	if err := s.prepareContainer(ctx, cli, r, log); err != nil {
		return err
	}
	if err := s.writeStandbyTLS(r, sb); err != nil {
		return fmt.Errorf("TLS files: %w", err)
	}
	log.Logf("Copying the data from %s:%d", sb.Host, sb.Port)
	if err := s.copyBase(ctx, cli, r, sb, log); err != nil {
		return err
	}
	dataPath, err := volumePath(ctx, cli, name)
	if err != nil {
		return err
	}
	if err := writeStandbyConf(filepath.Join(dataPath, pgdataRel(int(r.Major))), s.standbyConninfo(r, sb), sb.Role, hbaContent("private", r.Username, r.Dbname, nil, false, nil)); err != nil {
		return err
	}
	if err := s.chownData(dataPath, pgUID); err != nil {
		return err
	}
	log.Logf("Starting the standby")
	if err := s.startContainer(ctx, cli, r, log); err != nil {
		return err
	}
	if err := s.ready(ctx, r, log); err != nil {
		return err
	}
	log.Logf("Waiting for WAL streaming from the primary")
	return s.streamed(ctx, r)
}

func (s *Service) runBasebackup(ctx context.Context, cli *client.Client, r db.PgInstance, sb *db.PgStandby, log Logger) error {
	target := dataTarget(int(r.Major))
	pgdata := target
	if rel := pgdataRel(int(r.Major)); rel != "" {
		pgdata = target + "/" + rel
	}
	cmd := []string{"pg_basebackup", "-d", s.standbyConninfo(r, sb), "-D", pgdata, "-X", "stream", "-S", sb.Role, "--checkpoint=fast", "--compress=server-zstd", "-P", "-v"}
	cfg := &container.Config{Image: r.Image, Cmd: cmd, User: "postgres", Labels: map[string]string{labelSystem: "true", labelComp: "postgres-tool", labelPG: r.ID}}
	hc := &container.HostConfig{
		NetworkMode: container.NetworkMode(ContainerName(r.Name)),
		LogConfig:   engine.LogConfig(),
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: ContainerName(r.Name), Target: target},
			{Type: mount.TypeBind, Source: s.tlsDir(r.ID), Target: tlsMount, ReadOnly: true},
		},
	}
	res, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc})
	if err != nil {
		return fmt.Errorf("create pg_basebackup container: %w", err)
	}
	defer engine.ForceRemove(context.WithoutCancel(ctx), cli, res.ID, true)
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return err
	}
	logs, err := cli.ContainerLogs(ctx, res.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return err
	}
	pw := &progressLog{log: log}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = stdcopy.StdCopy(pw, pw, logs)
	}()
	code, err := waitExit(ctx, cli, res.ID)
	_ = logs.Close()
	<-done
	pw.flush()
	if err == nil && code != 0 {
		return fmt.Errorf("pg_basebackup exited with status %d: %s", code, pw.last)
	}
	return err
}

type progressLog struct {
	log  Logger
	buf  []byte
	step int
	last string
}

func (p *progressLog) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := slices.IndexFunc(p.buf, func(c byte) bool { return c == '\n' || c == '\r' })
		if i < 0 {
			return len(b), nil
		}
		p.line(string(p.buf[:i]))
		p.buf = p.buf[i+1:]
	}
}

func (p *progressLog) flush() {
	if len(p.buf) > 0 {
		p.line(string(p.buf))
		p.buf = nil
	}
}

func (p *progressLog) line(l string) {
	l = strings.TrimSpace(l)
	if l == "" {
		return
	}
	if m := progressRe.FindStringSubmatch(l); m != nil {
		pct, _ := strconv.Atoi(m[3])
		if pr, ok := p.log.(interface{ Progress(int) }); ok {
			pr.Progress(pct)
		}
		if pct/10 <= p.step && pct != 100 {
			return
		}
		p.step = pct / 10
	}
	p.last = l
	p.log.Logf("%s", l)
}

func writeStandbyConf(pgdata, conninfo, slot, hba string) error {
	root, err := os.OpenRoot(pgdata)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"postgresql.conf" + goodSuffix, "postgresql.auto.conf" + goodSuffix, "recovery.signal"} {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	var keep []string
	if f, err := root.Open("postgresql.auto.conf"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if !standbyConfRe.MatchString(sc.Text()) {
				keep = append(keep, sc.Text())
			}
		}
		_ = f.Close()
		if err := sc.Err(); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	keep = append(keep, "primary_conninfo = '"+strings.ReplaceAll(conninfo, "'", "''")+"'", "primary_slot_name = '"+slot+"'")
	if err := root.WriteFile("postgresql.auto.conf", []byte(strings.Join(keep, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	if err := root.WriteFile("pg_hba.conf", []byte(hba), 0o600); err != nil {
		return err
	}
	return root.WriteFile("standby.signal", nil, 0o600)
}

func (s *Service) waitStreaming(ctx context.Context, r db.PgInstance) error {
	deadline := time.Now().Add(streamWait)
	status := ""
	for time.Now().Before(deadline) {
		err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
			return conn.QueryRow(ctx, "SELECT coalesce((SELECT status FROM pg_stat_wal_receiver), '')").Scan(&status)
		})
		if err == nil && status == "streaming" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("the standby started but does not stream WAL (receiver %q): check the primary's firewall and the source addresses", status)
}

func (s *Service) standbyInfo(ctx context.Context, r db.PgInstance, running bool) *PgStandbyInfo {
	sb, err := s.standbyRow(ctx, r.ID)
	if err != nil || sb == nil {
		return nil
	}
	out := &PgStandbyInfo{PrimaryInstance: sb.PrimaryInstance, PrimaryLabel: sb.PrimaryLabel, Host: sb.Host, Port: int(sb.Port), State: sb.State, Error: sb.Error}
	if sb.PromotedAt.Valid {
		t := sb.PromotedAt.Time
		out.PromotedAt = &t
	}
	if !running || sb.State == standbyPromoted {
		return out
	}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = s.withRow(sctx, r, "", func(conn *pgx.Conn) error {
		var delay sql.NullInt64
		var msg sql.NullTime
		var recv, replay sql.NullString
		err := conn.QueryRow(sctx, `SELECT coalesce((SELECT status FROM pg_stat_wal_receiver), ''), (SELECT flushed_lsn::text FROM pg_stat_wal_receiver),
			pg_last_wal_replay_lsn()::text, (extract(epoch FROM now() - pg_last_xact_replay_timestamp()) * 1000)::bigint,
			(SELECT last_msg_receipt_time FROM pg_stat_wal_receiver)`).Scan(&out.Receiver, &recv, &replay, &delay, &msg)
		out.ReceivedLSN, out.ReplayLSN, out.ReplayDelayMs = recv.String, replay.String, nullInt(delay)
		if msg.Valid {
			t := msg.Time
			out.LastMessageAt = &t
		}
		return err
	})
	return out
}

func (s *Service) StandbyNeeds(ctx context.Context) []netip.AddrPort {
	rows, err := s.deps.Store.Q.ListPgStandbys(ctx, store.LocalNode)
	if err != nil {
		return nil
	}
	var out []netip.AddrPort
	for _, sb := range rows {
		if ap, err := netip.ParseAddrPort(net.JoinHostPort(sb.Host, strconv.Itoa(int(sb.Port)))); err == nil && sb.State != standbyPromoted {
			out = append(out, ap)
		}
	}
	return out
}

func (s *Service) SetStandbyLogin(ctx context.Context, id, password string) error {
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	sb, err := s.standbyRow(ctx, id)
	if err != nil {
		return err
	}
	if sb == nil {
		return fmt.Errorf("%w: not a standby", ErrNotFound)
	}
	pw, err := s.deps.Box.Seal([]byte(password), "pg-instance:"+id)
	if err != nil {
		return err
	}
	if err := s.deps.Store.Q.SetPgLogin(ctx, db.SetPgLoginParams{Username: r.Username, Password: pw, Dbname: r.Dbname, UpdatedAt: s.now().UTC(), ID: id}); err != nil {
		return err
	}
	s.changed("updatePgInstance", r.Name)
	return nil
}
