package certs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var ErrIDTaken = errors.New("the id is taken on this server")

type CredentialImport struct {
	ID       string
	Name     string
	Provider string
	Values   map[string]string
	Zones    []string
}

func (s *Service) ImportCredential(ctx context.Context, in CredentialImport) (*Credential, error) {
	if !store.ValidID(in.ID) {
		return nil, invalid("id", "not a uuid")
	}
	ci := CredentialInput{Name: in.Name, Provider: in.Provider, Values: in.Values, Zones: in.Zones}
	p, err := cleanCredential(&ci)
	if err != nil {
		return nil, err
	}
	if err := p.validate(ci.Values); err != nil {
		return nil, err
	}
	if _, err := s.credentialRow(ctx, in.ID); err == nil {
		return nil, ErrIDTaken
	} else if !errors.Is(err, ErrCredentialNotFound) {
		return nil, err
	}
	sealed, err := s.sealCredential(in.ID, ci.Values)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	err = s.st.Q.InsertDNSCredential(ctx, db.InsertDNSCredentialParams{ID: in.ID, Name: ci.Name, Provider: ci.Provider, Secrets: sealed, Zones: zonesJSON(ci.Zones), CreatedAt: now, UpdatedAt: now})
	if store.IsUniqueViolation(err) {
		return nil, invalid("name", "already used")
	}
	if err != nil {
		return nil, err
	}
	return s.Credential(ctx, in.ID)
}

type CertImport struct {
	ID     string
	Name   string
	Source Source
	Spec   CertSpec
	Chain  []byte
	Key    []byte
}

func (s *Service) Import(ctx context.Context, in CertImport) (*Certificate, error) {
	if !store.ValidID(in.ID) {
		return nil, invalid("id", "not a uuid")
	}
	if err := validName(in.Name); err != nil {
		return nil, err
	}
	in.Spec.Deploy = nil
	if err := normalize(in.Source, &in.Spec); err != nil {
		return nil, err
	}
	if err := s.checkCredential(ctx, in.Spec); err != nil {
		return nil, err
	}
	if _, err := validatePair(in.Chain, in.Key); err != nil {
		return nil, err
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok, err := s.Exists(ctx, in.ID); err != nil {
		return nil, err
	} else if ok {
		return nil, ErrIDTaken
	}
	dir := s.dir(in.ID)
	if _, err := os.Lstat(dir); err == nil {
		return nil, ErrIDTaken
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := writePair(dir, in.Chain, in.Key, -1, 0); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	now := store.Now()
	err = s.st.Q.InsertCertificate(ctx, db.InsertCertificateParams{
		ID: in.ID, NodeID: store.LocalNode, Name: in.Name, Source: string(in.Source), Spec: string(spec),
		Status: StatusPending, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			err = ErrNameTaken
		}
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	if err := s.install(ctx, in.ID, in.Chain, in.Key, io.Discard); err != nil {
		_, derr := s.st.Q.DeleteCertificate(context.WithoutCancel(ctx), in.ID)
		return nil, errors.Join(err, derr, os.RemoveAll(dir))
	}
	return s.Get(ctx, in.ID)
}
