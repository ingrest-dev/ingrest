package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	stoppedKey = "postgres.stopped"
	DriftEvery = time.Minute
)

func authFailed(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "28P01" || pe.Code == "28000")
}

func (s *Service) Drift(ctx context.Context, _ bool) error {
	s.resumeLeftovers(ctx)
	return s.checkDrift(ctx)
}

func (s *Service) checkDrift(ctx context.Context) error {
	if s.deps.Drift == nil {
		return nil
	}
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return fmt.Errorf("list postgres instances: %w", err)
	}
	stopped, err := s.stoppedIDs(ctx)
	if err != nil {
		return fmt.Errorf("read stopped postgres instances: %w", err)
	}
	active := s.activeJobs(ctx)
	keys := map[string]bool{}
	for _, r := range rows {
		key := "pg." + r.ID
		keys[key] = true
		keys[poolerDriftKey(r.ID)] = true
		if s.busyIn(active, r.ID, r.Name) {
			keys["pg.pitr."+r.ID] = true
			s.keepReplicaKeys(ctx, r.ID, keys)
			continue
		}
		pr := &probe{s: s, r: r}
		s.checkInstance(ctx, r, key, slices.Contains(stopped, r.ID), keys, pr)
		pr.close()
	}
	s.crashed.Range(func(k, _ any) bool {
		if !keys["pg."+k.(string)] {
			s.crashed.Delete(k)
		}
		return true
	})
	s.slotDown.Range(func(k, _ any) bool {
		if !keys[replicaDriftKey(k.(string))] {
			s.slotDown.Delete(k)
		}
		return true
	})
	s.deps.Drift.ClearPrefix("pg.", func(k string) bool { return keys[k] })
	return nil
}

func (s *Service) submitRepair(ctx context.Context, mark string, spec jobs.Spec) {
	if _, err := s.runner.Submit(ctx, spec); err != nil {
		s.crashed.Delete(mark)
		store.LogErr("queue repair of "+spec.Target, err)
	}
}

func (s *Service) checkInstance(ctx context.Context, r db.PgInstance, key string, stopped bool, keys map[string]bool, pr *probe) {
	sb, err := s.standbyRow(ctx, r.ID)
	if err != nil {
		return
	}
	if f, err := s.fenced(ctx, r.ID); err != nil {
		return
	} else if f != nil {
		s.checkFenced(ctx, r, key)
		return
	}
	standby := sb != nil && sb.State != standbyPromoted
	if standby && sb.State != standbyStreaming {
		if sb.State == standbyFailed {
			s.deps.Drift.Set(drift.Item{Key: key, Code: "pg_standby_failed", Args: []string{r.Name, sb.Error}, Link: "/database/" + r.ID})
		}
		return
	}
	if !standby {
		s.retryDbSwap(ctx, r)
	}
	s.checkPitr(ctx, r, keys, pr)
	it := drift.Item{Key: key, Args: []string{r.Name}, Link: "/database/" + r.ID}
	var server *engine.ContainerState
	if r.Kind == KindManaged {
		st, err := s.containerState(ctx, r)
		switch {
		case err != nil:
			return
		case st == nil:
			it.Code = "pg_missing"
			s.deps.Drift.Set(it)
			if _, seen := s.crashed.LoadOrStore(r.ID, true); !seen && s.runner != nil && !stopped {
				s.submitRepair(ctx, r.ID, jobs.Spec{Kind: JobAction, Target: r.Name, LockKey: "pg:" + r.ID, Params: ActionParams{ID: r.ID, Action: actionRepair}, Actor: "system"})
			}
			return
		case !stopped && crashed(st, s.now(), func() error { _, err := pr.open(ctx); return err }):
			it.Code = "pg_crashing"
			s.deps.Drift.Set(it)
			if _, seen := s.crashed.LoadOrStore(r.ID, true); !seen && s.runner != nil {
				s.submitRepair(ctx, r.ID, jobs.Spec{Kind: JobAction, Target: r.Name, LockKey: "pg:" + r.ID, Params: ActionParams{ID: r.ID, Action: actionRepair}, Actor: "system"})
			}
			return
		case !st.Running:
			if stopped {
				s.deps.Drift.Clear(key)
			} else {
				it.Code = "pg_stopped"
				s.deps.Drift.Set(it)
			}
			return
		case stopped:
			s.markStopped(ctx, r.ID, false)
		}
		server = st
		s.checkPooler(ctx, r, keys, server, pr)
	}
	conn, err := pr.open(ctx)
	s.crashed.Delete(r.ID)
	switch {
	case authFailed(err):
		it.Code = "pg_auth"
		s.deps.Drift.Set(it)
	case err == nil && standby && !s.receiving(ctx, r.ID, conn):
		it.Code, it.Args = "pg_standby_down", []string{r.Name, sb.Host}
		s.deps.Drift.Set(it)
	case err == nil:
		s.deps.Drift.Clear(key)
	}
	switch {
	case err == nil && !standby:
		s.checkReplicas(ctx, r, conn, keys)
	case err != nil:
		s.keepReplicaKeys(ctx, r.ID, keys)
	}
}

func replicaDriftKey(id string) string { return "pg.repl." + id }

func (s *Service) keepReplicaKeys(ctx context.Context, id string, keys map[string]bool) {
	rows, err := s.deps.Store.Q.ListPgReplicas(ctx, id)
	if err != nil {
		return
	}
	for _, row := range rows {
		keys[replicaDriftKey(row.ID)] = true
	}
}

func (s *Service) checkReplicas(ctx context.Context, r db.PgInstance, conn *pgx.Conn, keys map[string]bool) {
	rows, err := s.deps.Store.Q.ListPgReplicas(ctx, r.ID)
	if err != nil || len(rows) == 0 {
		return
	}
	for _, row := range rows {
		keys[replicaDriftKey(row.ID)] = true
	}
	slots := map[string]replSlot{}
	res, err := conn.Query(ctx, `SELECT slot_name, active, coalesce(wal_status, '') FROM pg_replication_slots WHERE slot_name LIKE 'ingrest\_repl\_%'`)
	if err != nil {
		return
	}
	for res.Next() {
		var name string
		var sl replSlot
		if err := res.Scan(&name, &sl.active, &sl.wal); err != nil {
			res.Close()
			return
		}
		slots[name] = sl
	}
	res.Close()
	if res.Err() != nil {
		return
	}
	s.replicaDrift(r, rows, slots)
}

type replSlot struct {
	active bool
	wal    string
}

func (s *Service) replicaDrift(r db.PgInstance, rows []db.PgReplica, slots map[string]replSlot) {
	for _, row := range rows {
		key := replicaDriftKey(row.ID)
		it := drift.Item{Key: key, Args: []string{r.Name, row.Label}, Link: "/database/" + r.ID + "#replication"}
		sl, ok := slots[row.Role]
		switch {
		case !ok || sl.wal == "lost":
			s.slotDown.Delete(row.ID)
			it.Code = "pg_slot_lost"
			s.deps.Drift.Set(it)
		case sl.active:
			s.slotDown.Delete(row.ID)
			s.deps.Drift.Clear(key)
		default:
			since, _ := s.slotDown.LoadOrStore(row.ID, s.now())
			if s.now().Sub(since.(time.Time)) >= replicaDownWait {
				it.Code = "pg_replica_down"
				s.deps.Drift.Set(it)
			}
		}
	}
}

func (s *Service) checkFenced(ctx context.Context, r db.PgInstance, key string) {
	it := drift.Item{Key: key, Code: "pg_fenced", Args: []string{r.Name}, Link: "/database/" + r.ID}
	st, err := s.containerState(ctx, r)
	if err != nil {
		return
	}
	if st != nil && st.Running {
		it.Code = "pg_fenced_running"
		if cli, err := s.client(ctx, r); err == nil {
			timeout := fenceStopWait
			_, _ = cli.ContainerStop(ctx, ContainerName(r.Name), client.ContainerStopOptions{Timeout: &timeout})
		}
	}
	s.deps.Drift.Set(it)
}

func (s *Service) receiving(ctx context.Context, id string, conn *pgx.Conn) bool {
	var status string
	err := conn.QueryRow(ctx, "SELECT coalesce((SELECT status FROM pg_stat_wal_receiver), '')").Scan(&status)
	if err == nil && status == "streaming" {
		s.receiverDown.Delete(id)
		return true
	}
	since, _ := s.receiverDown.LoadOrStore(id, s.now())
	return s.now().Sub(since.(time.Time)) < streamWait
}

type probe struct {
	s     *Service
	r     db.PgInstance
	conn  *pgx.Conn
	err   error
	tried bool
}

func (p *probe) open(ctx context.Context) (*pgx.Conn, error) {
	if !p.tried {
		p.tried = true
		p.conn, p.err = p.s.connect(ctx, p.r, "")
	}
	return p.conn, p.err
}

func (p *probe) close() {
	if p.conn != nil {
		closeConn(p.conn)
		p.conn = nil
	}
}

func (s *Service) activeJobs(ctx context.Context) []*jobs.Job {
	if s.runner == nil {
		return nil
	}
	var out []*jobs.Job
	for _, st := range []jobs.Status{jobs.StatusQueued, jobs.StatusRunning} {
		list, err := s.runner.List(ctx, jobs.ListFilter{Status: string(st), Limit: 200})
		if err == nil {
			out = append(out, list...)
		}
	}
	return out
}

func (s *Service) busyIn(active []*jobs.Job, id, name string) bool {
	if s.runner == nil {
		return false
	}
	if s.runner.Held("pg:" + id) {
		return true
	}
	for _, j := range active {
		if strings.HasPrefix(j.Kind, "postgres.") && (j.Target == name || strings.HasPrefix(j.Target, name+"/")) {
			return true
		}
	}
	return false
}

func (s *Service) busy(ctx context.Context, id, name string) bool {
	if s.runner == nil {
		return false
	}
	return s.runner.Held("pg:"+id) || s.busyIn(s.activeJobs(ctx), id, name)
}

func (s *Service) stoppedIDs(ctx context.Context) ([]string, error) {
	var ids []string
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, stoppedKey, &ids); err != nil && !errors.Is(err, store.ErrDamaged) {
		return nil, err
	}
	return ids, nil
}

func (s *Service) serving(ctx context.Context, id string) error {
	if err := s.startable(ctx, id); err != nil {
		return err
	}
	ids, err := s.stoppedIDs(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(ids, id) {
		return ErrStopped
	}
	return nil
}

func (s *Service) markStopped(ctx context.Context, id string, on bool) {
	s.stoppedMu.Lock()
	defer s.stoppedMu.Unlock()
	ids, err := s.stoppedIDs(ctx)
	if err != nil {
		store.LogErr("read stopped postgres instances", err)
		return
	}
	ids = slices.DeleteFunc(ids, func(v string) bool { return v == id })
	if on {
		ids = append(ids, id)
	}
	store.LogErr("save stopped postgres instances", store.SaveJSON(context.WithoutCancel(ctx), s.deps.Store.Q, stoppedKey, ids))
}

func (s *Service) RestoreAccess(ctx context.Context, id string) (string, error) {
	if err := s.writable(ctx, id); err != nil {
		return "", err
	}
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return "", err
	}
	release, err := s.exclusive(id)
	if err != nil {
		return "", err
	}
	defer release()
	cli, err := s.client(ctx, r)
	if err != nil {
		return "", err
	}
	pw, err := s.password(r)
	if err != nil {
		return "", err
	}
	if err := s.setLogin(ctx, cli, r, pw); err != nil {
		return r.Name, err
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return r.Name, err
	}
	closeConn(conn)
	s.deps.Drift.Clear("pg." + r.ID)
	return r.Name, nil
}

func (s *Service) relogin(ctx context.Context, cli *client.Client, id string) (db.PgInstance, error) {
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return db.PgInstance{}, err
	}
	defer unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return db.PgInstance{}, err
	}
	pw, err := s.password(r)
	if err != nil {
		return db.PgInstance{}, err
	}
	return r, s.setLogin(ctx, cli, r, pw)
}

func loginStatement(ctx context.Context, cli *client.Client, r db.PgInstance, pw string) error {
	secret, err := passwordClause(pw)
	if err != nil {
		return err
	}
	stmt := fmt.Sprintf("ALTER ROLE %s WITH LOGIN PASSWORD %s", ident(r.Username), secret)
	var out strings.Builder
	cmd := []string{"sh", "-c", `printf '%s' "$INGREST_SQL" | psql -X -q -v ON_ERROR_STOP=1 -h /var/run/postgresql -U "$INGREST_USER" -d postgres`}
	env := []string{"INGREST_SQL=" + stmt, "INGREST_USER=" + r.Username}
	if err := execIn(ctx, cli, ContainerName(r.Name), cmd, env, &out); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

func pitrHealth(p db.PgPitr, a *PgArchiver, panel *PgArchiveStat, now, next time.Time) string {
	enabled := p.Enabled == 1
	if m := pitrMismatch(enabled, a); m != "" {
		return m
	}
	if !enabled {
		return ""
	}
	if m := timeoutMismatch(a, int(p.ArchiveTimeout)); m != "" {
		return m
	}
	switch {
	case p.AppliedEnabled != 1:
		return "archiving is not on yet"
	case p.StorageID != p.AppliedStorage:
		return "the switch to another storage is not applied: base backups and WAL stay in the previous storage, apply the settings again"
	case panel != nil && panel.Error != "":
		return "WAL upload fails: " + panel.Error
	case a != nil && a.FailedAt != nil && (a.LastAt == nil || a.FailedAt.After(*a.LastAt)):
		return "WAL archiving fails since " + a.FailedAt.UTC().Format(time.RFC3339)
	case p.LastError != "":
		return p.LastError
	case now.After(next.Add(pitrOverdue)):
		return "the base backup is overdue since " + next.UTC().Format(time.RFC3339)
	}
	return ""
}

func (s *Service) checkPitr(ctx context.Context, r db.PgInstance, keys map[string]bool, pr *probe) {
	if r.Kind != KindManaged {
		return
	}
	p, err := s.pitrRow(ctx, r.ID)
	if err != nil {
		return
	}
	key := "pg.pitr." + r.ID
	keys[key] = true
	next, nerr := s.nextPitrBackup(p)
	if nerr != nil {
		next = s.now()
	}
	var a *PgArchiver
	if conn, err := pr.open(ctx); err == nil {
		a = archiverOf(ctx, conn)
	}
	if p.Enabled == 1 && staleTimeout(a, int(p.ArchiveTimeout)) {
		if err := s.setArchiveTimeout(ctx, r, int(p.ArchiveTimeout)); err == nil {
			a.Timeout = int(p.ArchiveTimeout)
		}
	}
	msg := pitrHealth(p, a, s.archiveStat(r.ID), s.now(), next)
	if msg == "" && nerr != nil && p.Enabled == 1 {
		msg = "the base backup schedule " + p.Schedule + " never runs: choose another one"
	}
	if msg == "" && p.Enabled == 1 && p.AppliedEnabled == 1 {
		if st, err := s.storage(ctx, p.AppliedStorage, r.ID); err == nil {
			msg = uploadHealth(st.Stage, s.now())
		}
	}
	if msg != "" {
		s.deps.Drift.Set(drift.Item{Key: key, Code: "pitr_failing", Args: []string{r.Name, msg}, Link: "/database/" + r.ID})
		return
	}
	s.deps.Drift.Clear(key)
}

const uploadLate = 30 * time.Minute

func uploadHealth(g *WalgStage, now time.Time) string {
	switch {
	case g == nil:
		return ""
	case !g.Bound && g.Size > 0:
		return "WAL-G files on this server are not bound to the storage: download them from the storage on the PITR tab"
	case g.Error != "":
		return "upload to the storage fails: " + g.Error
	case g.PushedAt != nil && now.Sub(*g.PushedAt) > uploadLate:
		return "upload to the storage is late since " + g.PushedAt.UTC().Format(time.RFC3339)
	}
	return ""
}
