package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	replRolePrefix = "ingrest_repl_"
	maxSources     = 8
)

var (
	ErrHasReplicas = errors.New("the instance has replicas")
	standbyParams  = []string{"max_connections", "max_worker_processes", "max_wal_senders", "max_prepared_transactions", "max_locks_per_transaction"}
)

type PgReplica struct {
	ID              string     `json:"id"`
	ReplicaInstance string     `json:"replica_instance" doc:"Instance id of the standby on its own server"`
	Label           string     `json:"label" doc:"Where the standby runs, usually the node name"`
	Role            string     `json:"role" doc:"Replication role and slot name"`
	Sources         []string   `json:"sources" doc:"Addresses the standby connects from; only they pass the firewall"`
	State           string     `json:"state" enum:"streaming,catchup,startup,backup,stopping,disconnected,lost,unknown" doc:"WAL sender state, disconnected without a connection, lost when the slot passed max_slot_wal_keep_size"`
	ClientAddr      string     `json:"client_addr,omitempty"`
	LagBytes        *int64     `json:"lag_bytes,omitempty" doc:"WAL written on this server and not yet replayed by the standby"`
	ReplayLagMs     *int64     `json:"replay_lag_ms,omitempty"`
	RetainedBytes   *int64     `json:"retained_bytes,omitempty" doc:"WAL this server keeps for the slot"`
	ReplyAt         *time.Time `json:"reply_at,omitempty" doc:"Last status message from the standby"`
	CreatedAt       time.Time  `json:"created_at"`
}

type PgReplicaInput struct {
	ReplicaInstance string   `json:"replica_instance" format:"uuid"`
	Label           string   `json:"label" maxLength:"64"`
	CSR             string   `json:"csr" maxLength:"4096" doc:"PEM certificate request of the standby, common name ingrest_repl_<12 hex>"`
	Sources         []string `json:"sources" minItems:"1" maxItems:"8" doc:"IPv4 addresses the standby connects from"`
}

type PgReplicaGrant struct {
	Replica       PgReplica         `json:"replica"`
	Cert          string            `json:"cert" doc:"Client certificate for the standby"`
	CA            string            `json:"ca" doc:"CA that signed this server's certificate"`
	Host          string            `json:"host"`
	Port          int               `json:"port"`
	Slot          string            `json:"slot"`
	User          string            `json:"user" doc:"Admin user of the instance"`
	Password      string            `json:"password" doc:"Admin password of the instance; the standby has the same catalog"`
	DBName        string            `json:"dbname"`
	Major         int               `json:"major"`
	StandbyParams map[string]string `json:"standby_params" doc:"Settings a standby must not set lower than this server"`
}

func replRole(replicaInstance string) string {
	hex := strings.ReplaceAll(replicaInstance, "-", "")
	return replRolePrefix + hex[len(hex)-12:]
}

func parseSources(list []string) ([]string, error) {
	if len(list) == 0 || len(list) > maxSources {
		return nil, invalid("sources", "1 to %d addresses", maxSources)
	}
	var out []string
	for i, v := range list {
		a, err := netip.ParseAddr(strings.TrimSpace(v))
		if err != nil || !a.Unmap().Is4() || !a.IsGlobalUnicast() {
			return nil, invalid(fmt.Sprintf("sources[%d]", i), "unicast IPv4 address expected")
		}
		if s := a.Unmap().String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func replicaSources(row db.PgReplica) []string {
	var out []string
	_ = json.Unmarshal([]byte(row.Sources), &out)
	return out
}

func (s *Service) replicaHba(ctx context.Context, id string) ([]replicaHba, error) {
	rows, err := s.deps.Store.Q.ListPgReplicas(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]replicaHba, 0, len(rows))
	for _, r := range rows {
		out = append(out, replicaHba{Role: r.Role, Sources: replicaSources(r)})
	}
	return out, nil
}

func (s *Service) rewriteHba(ctx context.Context, r db.PgInstance) error {
	cur, err := s.hbaOf(ctx, r)
	if err != nil {
		return err
	}
	if cur.Preset == "unknown" {
		return fmt.Errorf("%w: pg_hba.conf was edited by hand; choose an access preset first", ErrEndpoint)
	}
	_, err = s.setHba(ctx, r, PgHbaInput{Preset: cur.Preset, Extra: cur.Extra})
	return err
}

func (s *Service) AddReplica(ctx context.Context, id string, in PgReplicaInput) (*PgReplicaGrant, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, err
	}
	release, err := s.exclusive(id)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(in.ReplicaInstance); err != nil || in.ReplicaInstance == id {
		return nil, invalid("replica_instance", "id of the standby instance expected")
	}
	srcs, err := parseSources(in.Sources)
	if err != nil {
		return nil, err
	}
	ep, err := s.activeEndpoint(ctx, id)
	if err != nil {
		return nil, err
	}
	if ep == nil {
		return nil, fmt.Errorf("%w: turn on the replication endpoint first", ErrEndpoint)
	}
	if st, err := s.containerState(ctx, r); err != nil || st == nil || st.Labels[labelEndpoint] != endpointLabel(ep) {
		return nil, errors.Join(fmt.Errorf("%w: the endpoint job has not finished", ErrEndpoint), err)
	}
	if b := s.endpointBlockers(ctx, r); len(b) > 0 {
		return nil, fmt.Errorf("%w: %s blocks replicas", ErrEndpoint, strings.Join(b, ", "))
	}
	role := replRole(in.ReplicaInstance)
	caKey, err := s.deps.Box.Open(ep.CaKey, "pg-ca:"+id)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	cert, err := signClient(keyPair{cert: []byte(ep.CaCert), key: caKey}, []byte(in.CSR), role, now)
	if err != nil {
		return nil, err
	}
	fp, err := certFingerprint(cert)
	if err != nil {
		return nil, err
	}
	pw, err := s.password(r)
	if err != nil {
		return nil, err
	}
	srcJSON, _ := json.Marshal(srcs)
	row := db.PgReplica{ID: uuid.Must(uuid.NewV7()).String(), InstanceID: id, ReplicaInstance: in.ReplicaInstance, Label: strings.TrimSpace(in.Label), Role: role, Sources: string(srcJSON), CertFp: fp, CreatedAt: now}
	grant := &PgReplicaGrant{
		Cert: string(cert), CA: ep.CaCert, Host: ep.Advertise, Port: int(ep.Port), Slot: role,
		User: r.Username, Password: pw, DBName: r.Dbname, Major: int(r.Major), StandbyParams: map[string]string{},
	}
	var undo []func(context.Context) error
	fail := func(err error) (*PgReplicaGrant, error) {
		uctx := context.WithoutCancel(ctx)
		for i := len(undo) - 1; i >= 0; i-- {
			if uerr := undo[i](uctx); uerr != nil {
				err = errors.Join(err, uerr)
			}
		}
		return nil, err
	}
	err = s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1) OR EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = $1)", role).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return invalid("replica_instance", "role or slot %s already exists", role)
		}
		for _, p := range standbyParams {
			var v string
			if err := conn.QueryRow(ctx, "SELECT current_setting($1)", p).Scan(&v); err != nil {
				return err
			}
			grant.StandbyParams[p] = v
		}
		if _, err := conn.Exec(ctx, "CREATE ROLE "+ident(role)+" WITH LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT CONNECTION LIMIT 4"); err != nil {
			return sqlErr(err)
		}
		undo = append(undo, func(ctx context.Context) error { return s.dropReplObjects(ctx, r, role) })
		_, err := conn.Exec(ctx, "SELECT pg_create_physical_replication_slot($1, true)", role)
		return sqlErr(err)
	})
	if err != nil {
		return fail(err)
	}
	if err := s.deps.Store.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams(row)); err != nil {
		return fail(err)
	}
	undo = append(undo, func(ctx context.Context) error {
		if err := s.deps.Store.Q.DeletePgReplica(ctx, db.DeletePgReplicaParams{InstanceID: id, ID: row.ID}); err != nil {
			return err
		}
		return errors.Join(s.rewriteHba(ctx, r), s.firewallChanged(ctx))
	})
	if err := s.rewriteHba(ctx, r); err != nil {
		return fail(err)
	}
	if err := s.firewallChanged(ctx); err != nil {
		return fail(fmt.Errorf("firewall: %w", err))
	}
	grant.Replica = replicaView(row)
	s.changed("addPgReplica", r.Name)
	return grant, nil
}

func (s *Service) dropReplObjects(ctx context.Context, r db.PgInstance, role string) error {
	return s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, err := conn.Exec(ctx, "SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE slot_name = $1 AND active_pid IS NOT NULL", role)
			if err == nil {
				_, err = conn.Exec(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", role)
			}
			if err == nil || time.Now().After(deadline) {
				if err != nil {
					return sqlErr(err)
				}
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		if _, err := conn.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = $1", role); err != nil {
			return sqlErr(err)
		}
		_, err := conn.Exec(ctx, "DROP ROLE IF EXISTS "+ident(role))
		return sqlErr(err)
	})
}

func (s *Service) RemoveReplica(ctx context.Context, id, rid string) error {
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	row, err := s.deps.Store.Q.GetPgReplica(ctx, db.GetPgReplicaParams{InstanceID: id, ID: rid})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := s.dropReplObjects(ctx, r, row.Role); err != nil {
		return err
	}
	if err := s.deps.Store.Q.DeletePgReplica(ctx, db.DeletePgReplicaParams{InstanceID: id, ID: rid}); err != nil {
		return err
	}
	err = errors.Join(s.firewallChanged(ctx), s.rewriteHba(ctx, r))
	s.changed("deletePgReplica", r.Name)
	return err
}

func replicaView(row db.PgReplica) PgReplica {
	return PgReplica{ID: row.ID, ReplicaInstance: row.ReplicaInstance, Label: row.Label, Role: row.Role, Sources: replicaSources(row), State: "unknown", CreatedAt: row.CreatedAt}
}

func (s *Service) replicas(ctx context.Context, r db.PgInstance) ([]PgReplica, error) {
	rows, err := s.deps.Store.Q.ListPgReplicas(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	out := make([]PgReplica, 0, len(rows))
	for _, row := range rows {
		out = append(out, replicaView(row))
	}
	if len(out) == 0 {
		return out, nil
	}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = s.withRow(sctx, r, "", func(conn *pgx.Conn) error {
		rows, err := conn.Query(sctx, `SELECT s.slot_name, coalesce(w.state, ''), coalesce(host(w.client_addr), ''),
			(pg_current_wal_lsn() - w.replay_lsn)::bigint, (extract(epoch FROM w.replay_lag) * 1000)::bigint,
			CASE WHEN s.restart_lsn IS NULL THEN NULL ELSE (pg_current_wal_lsn() - s.restart_lsn)::bigint END,
			w.reply_time, coalesce(s.wal_status, '')
			FROM pg_replication_slots s LEFT JOIN pg_stat_replication w ON w.pid = s.active_pid
			WHERE s.slot_name LIKE 'ingrest\_repl\_%'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var slot, state, addr, wal string
			var lag, lagMs, kept sql.NullInt64
			var reply sql.NullTime
			if err := rows.Scan(&slot, &state, &addr, &lag, &lagMs, &kept, &reply, &wal); err != nil {
				return err
			}
			i := slices.IndexFunc(out, func(p PgReplica) bool { return p.Role == slot })
			if i < 0 {
				continue
			}
			p := &out[i]
			p.ClientAddr = addr
			switch {
			case wal == "lost":
				p.State = "lost"
			case state == "":
				p.State = "disconnected"
			default:
				p.State = state
			}
			p.LagBytes, p.ReplayLagMs, p.RetainedBytes = nullInt(lag), nullInt(lagMs), nullInt(kept)
			if reply.Valid {
				t := reply.Time
				p.ReplyAt = &t
			}
		}
		return rows.Err()
	})
	return out, nil
}

func nullInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func (s *Service) noReplicas(ctx context.Context, id, op string) error {
	has, err := s.hasReplicas(ctx, id)
	if err != nil {
		return err
	}
	if has {
		return fmt.Errorf("%w: %s would break them; remove the replicas first", ErrHasReplicas, op)
	}
	return nil
}

func (s *Service) hasReplicas(ctx context.Context, id string) (bool, error) {
	rows, err := s.deps.Store.Q.ListPgReplicas(ctx, id)
	return len(rows) > 0, err
}

func (s *Service) replicaSourcesByInstance(ctx context.Context) (map[string][]netip.Addr, error) {
	rows, err := s.deps.Store.Q.ListNodePgReplicas(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := map[string][]netip.Addr{}
	for _, r := range rows {
		for _, v := range replicaSources(r) {
			if a, err := netip.ParseAddr(v); err == nil {
				out[r.InstanceID] = append(out[r.InstanceID], a)
			}
		}
	}
	return out, nil
}

type ReplicaLag struct {
	InstanceID string
	Instance   string
	ReplicaID  string
	Label      string
	Lag        float64
	LagBytes   int64
	Unknown    bool
}

func replicaBehind(p PgReplica, now time.Time) float64 {
	lag := 0.0
	if p.ReplayLagMs != nil {
		lag = float64(*p.ReplayLagMs) / 1000
	}
	if p.LagBytes != nil && *p.LagBytes > 0 && p.ReplyAt != nil {
		lag = max(lag, now.Sub(*p.ReplyAt).Seconds())
	}
	return lag
}

func (s *Service) ReplicaLags(ctx context.Context) ([]ReplicaLag, error) {
	rows, err := s.deps.Store.Q.ListNodePgReplicas(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := []ReplicaLag{}
	done := map[string]bool{}
	for _, row := range rows {
		if done[row.InstanceID] {
			continue
		}
		done[row.InstanceID] = true
		r, err := s.row(ctx, row.InstanceID)
		if err != nil {
			continue
		}
		if f, err := s.fenced(ctx, r.ID); err != nil || f != nil {
			continue
		}
		list, err := s.replicas(ctx, r)
		if err != nil {
			continue
		}
		busy := s.busy(ctx, r.ID, r.Name)
		for _, p := range list {
			l := ReplicaLag{InstanceID: r.ID, Instance: r.Name, ReplicaID: p.ID, Label: p.Label}
			switch {
			case busy, p.State == "unknown", p.State == "disconnected", p.State == "lost":
				l.Unknown = true
			default:
				l.Lag = replicaBehind(p, s.now())
				if p.LagBytes != nil {
					l.LagBytes = max(*p.LagBytes, 0)
				}
			}
			out = append(out, l)
		}
	}
	return out, nil
}
