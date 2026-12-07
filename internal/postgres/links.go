package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type PgLink struct {
	Database string `json:"database"`
	Role     string `json:"role,omitempty"`
	Kind     string `json:"kind" enum:"library,backup"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Pooled   bool   `json:"pooled,omitempty" doc:"Connects through the pooler"`
}

type PgLinkUpdate struct {
	Kind  string `json:"kind,omitempty" enum:"library"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	JobID string `json:"job_id,omitempty"`
	Error string `json:"error,omitempty"`
}

func (s *Service) Links(ctx context.Context, id string) ([]PgLink, error) {
	if s.deps.Links == nil {
		return []PgLink{}, nil
	}
	out, err := s.deps.Links(ctx, id)
	if out == nil {
		out = []PgLink{}
	}
	return out, err
}

func (s *Service) RotateLinked(ctx context.Context, id, role, actor string) (string, []PgLinkUpdate, error) {
	if err := s.writable(ctx, id); err != nil {
		return "", nil, err
	}
	unlock, err := s.lockRoles(ctx, id)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	pw, err := s.rotatePassword(ctx, id, role)
	if err != nil {
		return "", nil, err
	}
	updates := []PgLinkUpdate{}
	if s.deps.Rotated != nil {
		updates = s.deps.Rotated(context.WithoutCancel(ctx), id, role, pw, actor)
	}
	return pw, updates, nil
}

type Conn struct {
	Host     string
	Port     int
	Pooler   string
	Database string
	Role     string
	Password string
	SSLMode  string
}

func (c Conn) Env() map[string]string {
	pgURL := func(host string, port int) string {
		u := url.URL{Scheme: "postgres", User: url.UserPassword(c.Role, c.Password), Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: "/" + c.Database, RawQuery: "sslmode=" + c.SSLMode}
		return u.String()
	}
	host, port := c.Host, c.Port
	if c.Pooler != "" {
		host, port = c.Pooler, PoolerPort
	}
	return map[string]string{
		"DATABASE_URL": pgURL(host, port), "DATABASE_DIRECT_URL": pgURL(c.Host, c.Port),
		"DB_HOST": host, "DB_PORT": strconv.Itoa(port), "DB_NAME": c.Database, "DB_USER": c.Role, "DB_PASSWORD": c.Password,
		"PGHOST": host, "PGPORT": strconv.Itoa(port), "PGDATABASE": c.Database, "PGUSER": c.Role, "PGPASSWORD": c.Password, "PGSSLMODE": c.SSLMode,
	}
}

func (s *Service) PoolerReady(ctx context.Context, id string) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	return s.poolerReady(ctx, r)
}

func (s *Service) poolerReady(ctx context.Context, r db.PgInstance) error {
	if r.Kind != KindManaged {
		return errors.New("the pooler is only available for managed instances")
	}
	if _, err := s.poolerRow(ctx, r.ID); errors.Is(err, ErrPoolerOff) {
		return fmt.Errorf("the pooler of instance %s is off; turn it on on the PostgreSQL page or connect directly", r.Name)
	} else if err != nil {
		return err
	}
	return nil
}
