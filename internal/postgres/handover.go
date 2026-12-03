package postgres

import (
	"context"

	"github.com/ingrest-dev/ingrest/internal/store"
)

type Handover struct {
	Name      string
	Kind      string
	Container string
	Host      string
	Port      int64
	User      string
	Password  string
	Database  string
	Pitr      bool
}

func (s *Service) Handover(ctx context.Context) ([]Handover, error) {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	pitr, err := s.deps.Store.Q.ListPgPitr(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	on := map[string]bool{}
	for _, p := range pitr {
		on[p.InstanceID] = p.Enabled == 1 || p.AppliedEnabled == 1
	}
	out := make([]Handover, 0, len(rows))
	for _, r := range rows {
		pw, err := s.password(r)
		if err != nil {
			return nil, err
		}
		h := Handover{Name: r.Name, Kind: r.Kind, Host: r.Host, Port: r.Port, User: r.Username, Password: pw, Database: r.Dbname, Pitr: on[r.ID]}
		if r.Kind == KindManaged {
			h.Container = ContainerName(r.Name)
		}
		out = append(out, h)
	}
	return out, nil
}
