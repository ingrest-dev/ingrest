package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (s *Service) ImportRole(ctx context.Context, id, name, password string) (bool, error) {
	if err := s.writable(ctx, id); err != nil {
		return false, err
	}
	if err := validIdent("name", name); err != nil {
		return false, err
	}
	if password == "" {
		return false, invalid("password", "a password is required")
	}
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return false, err
	}
	defer unlock()
	created := false
	err = s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) (err error) {
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		secret, err := passwordClause(password)
		if err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD %s", ident(name), secret)); err != nil {
			return sqlErr(err)
		}
		defer s.dropNewRole(ctx, conn, r.ID, name, &err)
		if err := s.storeSecret(ctx, r.ID, name, password); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

func InternalRole(name string) bool {
	return name == readerRole || name == poolerRole || strings.HasPrefix(name, replRolePrefix) || strings.HasPrefix(name, runRolePrefix)
}

func (s *Service) CreateNow(ctx context.Context, log Logger, in PgCreateInput, hold func(context.Context, string) (func(), error)) (*PgInstance, error) {
	inst, err := s.PrepareManaged(ctx, in)
	if err != nil {
		return nil, err
	}
	release, err := hold(ctx, "pg:"+inst.ID)
	if err != nil {
		if _, ferr := s.Forget(context.WithoutCancel(ctx), inst.ID); ferr != nil {
			err = errors.Join(err, fmt.Errorf("the new instance row stays: %w", ferr))
		}
		return nil, err
	}
	defer release()
	log.Logf("Creating PostgreSQL %s", in.Name)
	if err := s.RunCreate(ctx, log, inst.ID); err != nil {
		log.Logf("Creating %s failed: removing its container and volume", in.Name)
		if derr := s.RunDelete(context.WithoutCancel(ctx), log, DeleteParams{ID: inst.ID, Volume: true}); derr != nil {
			err = errors.Join(err, fmt.Errorf("the half-made instance stays: %w", derr))
		}
		return nil, err
	}
	return s.Get(ctx, inst.ID)
}
