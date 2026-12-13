package registries

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/lazyre"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var (
	ErrNotFound  = errors.New("registry not found")
	ErrNameTaken = errors.New("registry name already exists")
	ErrInvalid   = errors.New("invalid registry")

	hostRe = lazyre.New(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?$`)
)

type Registry struct {
	ID          string
	NodeID      string
	Name        string
	Host        string
	Username    string
	HasPassword bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type Spec struct {
	Name     string
	Host     string
	Username string
	Password *string
}

type Service struct {
	st  *store.Store
	box *secrets.Box
}

func NewService(st *store.Store, box *secrets.Box) *Service { return &Service{st: st, box: box} }

func (s *Spec) normalize() error {
	s.Name = strings.TrimSpace(s.Name)
	s.Host = strings.ToLower(strings.TrimSpace(s.Host))
	s.Username = strings.TrimSpace(s.Username)
	if s.Name == "" || utf8.RuneCountInString(s.Name) > 64 {
		return errors.Join(ErrInvalid, errors.New("name must be 1 to 64 characters"))
	}
	if !hostRe().MatchString(s.Host) {
		return errors.Join(ErrInvalid, errors.New("host must be a hostname with optional port, e.g. ghcr.io"))
	}
	if len(s.Username) > 256 {
		return errors.Join(ErrInvalid, errors.New("username is too long"))
	}
	return nil
}

func (s *Service) List(ctx context.Context) ([]Registry, error) {
	rows, err := s.st.Q.ListRegistries(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Registry, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*Registry, error) {
	r, err := s.st.Q.GetRegistry(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	reg := fromRow(r)
	return &reg, nil
}

func (s *Service) Credential(ctx context.Context, id string) (*Registry, string, error) {
	r, err := s.st.Q.GetRegistry(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	reg := fromRow(r)
	if r.Password == nil {
		return &reg, "", nil
	}
	pw, err := s.box.Open(r.Password, "registry:"+id)
	if err != nil {
		return nil, "", err
	}
	return &reg, string(pw), nil
}

func (s *Service) Create(ctx context.Context, spec Spec) (*Registry, error) {
	if err := spec.normalize(); err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	pw, err := s.seal(id, spec.Password)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	err = s.st.Q.CreateRegistry(ctx, db.CreateRegistryParams{
		ID: id, NodeID: store.LocalNode, Name: spec.Name, Host: spec.Host, Username: spec.Username, Password: pw, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		return nil, uniqueErr(err)
	}
	return s.Get(ctx, id)
}

func (s *Service) Update(ctx context.Context, id string, spec Spec) (*Registry, error) {
	if err := spec.normalize(); err != nil {
		return nil, err
	}
	cur, err := s.st.Q.GetRegistry(ctx, id)
	if err != nil {
		return nil, ErrNotFound
	}
	pw := cur.Password
	if spec.Password == nil && len(cur.Password) > 0 && !strings.EqualFold(cur.Host, spec.Host) {
		return nil, errors.Join(ErrInvalid, errors.New("enter the password again: the stored one is only sent to "+cur.Host))
	}
	if spec.Password != nil {
		if pw, err = s.seal(id, spec.Password); err != nil {
			return nil, err
		}
	}
	n, err := s.st.Q.UpdateRegistry(ctx, db.UpdateRegistryParams{
		Name: spec.Name, Host: spec.Host, Username: spec.Username, Password: pw, UpdatedAt: store.Now(), ID: id,
	})
	if err != nil {
		return nil, uniqueErr(err)
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	return s.Get(ctx, id)
}

func (s *Service) Delete(ctx context.Context, id string) error {
	n, err := s.st.Q.DeleteRegistry(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Service) seal(id string, pw *string) ([]byte, error) {
	if pw == nil || *pw == "" {
		return nil, nil
	}
	return s.box.Seal([]byte(*pw), "registry:"+id)
}

func uniqueErr(err error) error {
	if store.IsUniqueViolation(err) {
		return ErrNameTaken
	}
	return err
}

func fromRow(r db.Registry) Registry {
	return Registry{
		ID: r.ID, NodeID: r.NodeID, Name: r.Name, Host: r.Host, Username: r.Username,
		HasPassword: r.Password != nil, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}
