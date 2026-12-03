package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobStandbyPromote = "postgres.standby.promote"
	promoteCatchUp    = 60 * time.Second
)

var lsnRe = regexp.MustCompile(`^[0-9A-Fa-f]{1,8}/[0-9A-Fa-f]{1,8}$`)

type PgPromoteInput struct {
	WaitLSN        string `json:"wait_lsn,omitempty" maxLength:"17" doc:"Shutdown checkpoint of the fenced primary: the standby replays up to it first, so nothing is lost"`
	PrimaryStopped bool   `json:"primary_stopped,omitempty" doc:"Without wait_lsn: confirms the primary is down and will not come back as primary; changes it did not send are lost"`
}

type PromoteParams struct {
	ID      string `json:"id"`
	WaitLSN string `json:"wait_lsn,omitempty"`
}

func (s *Service) PreparePromote(ctx context.Context, id string, in PgPromoteInput) (*PromoteParams, error) {
	_, sb, err := s.activeStandby(ctx, id)
	if err != nil {
		return nil, err
	}
	if sb.State != standbyStreaming {
		return nil, invalid("state", "the data copy did not finish: there is nothing to promote")
	}
	if in.WaitLSN != "" && !lsnRe.MatchString(in.WaitLSN) {
		return nil, invalid("wait_lsn", "an LSN such as 0/3000028 expected")
	}
	if in.WaitLSN == "" && !in.PrimaryStopped {
		return nil, invalid("primary_stopped", "fence the primary first or confirm it is down")
	}
	return &PromoteParams{ID: id, WaitLSN: in.WaitLSN}, nil
}

func (s *Service) RunPromote(ctx context.Context, log Logger, p PromoteParams) error {
	r, _, err := s.activeStandby(ctx, p.ID)
	if err != nil {
		return err
	}
	var recovering bool
	if err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		return conn.QueryRow(ctx, "SELECT pg_is_in_recovery()").Scan(&recovering)
	}); err != nil {
		return err
	}
	switch {
	case !recovering:
		log.Logf("%s already left recovery: finishing the promotion", r.Name)
	case p.WaitLSN != "":
		log.Logf("Waiting for the standby to replay the primary's last WAL up to %s", p.WaitLSN)
		if err := s.replayedTo(ctx, r, p.WaitLSN); err != nil {
			return err
		}
	default:
		log.Logf("Promoting without waiting: changes the primary did not send are lost")
	}
	err = s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		if recovering {
			log.Logf("Promoting %s", r.Name)
			var ok bool
			if err := conn.QueryRow(ctx, "SELECT pg_promote(true, 60)").Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("the server did not finish recovery within 60 seconds")
			}
		}
		for _, q := range []string{"ALTER SYSTEM RESET primary_conninfo", "ALTER SYSTEM RESET primary_slot_name", "SELECT pg_reload_conf()"} {
			if _, err := conn.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	now := s.now().UTC()
	if err := s.deps.Store.Q.PromotePgStandby(context.WithoutCancel(ctx), db.PromotePgStandbyParams{PromotedAt: sql.NullTime{Time: now, Valid: true}, UpdatedAt: now, InstanceID: p.ID}); err != nil {
		return err
	}
	s.changed("updatePgInstance", r.Name)
	if err := s.firewallChanged(context.WithoutCancel(ctx)); err != nil {
		log.Logf("The firewall could not be refreshed: %v", err)
	}
	log.Logf("%s is the primary now and accepts writes", r.Name)
	log.Logf("Point the apps at it and turn on PITR here: its archive starts a new chain")
	return nil
}

func (s *Service) replayedTo(ctx context.Context, r db.PgInstance, lsn string) error {
	deadline := time.Now().Add(promoteCatchUp)
	at := ""
	for {
		var done bool
		err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
			return conn.QueryRow(ctx, "SELECT coalesce(pg_last_wal_replay_lsn() >= $1::pg_lsn, false), coalesce(pg_last_wal_replay_lsn()::text, '')", lsn).Scan(&done, &at)
		})
		if err == nil && done {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the standby replayed up to %q, not %s, in %s: the primary stays fenced; unfence it to bring it back or promote again with the primary marked down", at, lsn, promoteCatchUp)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
