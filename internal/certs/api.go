package certs

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type empty struct{}

type idIn struct {
	ID string `path:"id" format:"uuid"`
}

type certOut struct {
	Body Certificate
}

type certsOut struct {
	Body struct {
		Items []Certificate `json:"items"`
	}
}

type certBody struct {
	Name        string   `json:"name,omitempty" maxLength:"40" doc:"Immutable slug; required on create"`
	Source      Source   `json:"source,omitempty" enum:"acme,upload,selfsigned" doc:"Required on create; cannot be changed"`
	Spec        CertSpec `json:"spec"`
	Certificate string   `json:"certificate,omitempty" maxLength:"65536" doc:"PEM chain, leaf first (upload only)"`
	PrivateKey  string   `json:"private_key,omitempty" maxLength:"65536" doc:"PEM private key (upload only)"`
}

type createIn struct {
	Body certBody
}

type updateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body certBody
}

type certChangeBody struct {
	Certificate *Certificate `json:"certificate"`
	JobID       string       `json:"job_id,omitempty" doc:"Issuance job, when one was started"`
}

type certChangeOut struct {
	Body certChangeBody
}

type eabItem struct {
	CA           string `json:"ca"`
	DirectoryURL string `json:"directory_url,omitempty" maxLength:"512"`
	KID          string `json:"kid" maxLength:"256"`
	HMAC         string `json:"hmac,omitempty" maxLength:"512" doc:"Write-only; omit to keep the stored value"`
	HasHMAC      bool   `json:"has_hmac" readOnly:"true"`
}

type certSettingsBody struct {
	Email      string    `json:"email" maxLength:"320" doc:"ACME account contact; optional for Let's Encrypt"`
	CARoots    string    `json:"ca_roots" maxLength:"65536" doc:"Extra PEM roots trusted for ACME directories (private CAs)"`
	DNSServers []string  `json:"dns_servers" maxItems:"8" doc:"Resolvers used to find the zone and nameservers for DNS-01, IP or IP:port; empty uses the system resolvers"`
	EAB        []eabItem `json:"eab" maxItems:"20"`
	CAs        []CA      `json:"cas,omitempty" readOnly:"true" doc:"Built-in ACME CAs; use ca=custom with directory_url for others"`
}

type certSettingsOut struct {
	Body certSettingsBody
}

type settingsIn struct {
	Body certSettingsBody
}

type providersOut struct {
	Body struct {
		Items []DNSProvider `json:"items"`
	}
}

type credentialBody struct {
	Name     string            `json:"name" minLength:"1" maxLength:"64"`
	Provider string            `json:"provider" maxLength:"64"`
	Values   map[string]string `json:"values" doc:"Field values keyed by DNS provider field key; omit a secret on update to keep it"`
	Zones    []string          `json:"zones,omitempty" maxItems:"50" doc:"DNS zones this credential manages, such as example.com; certificates the panel creates for domains in them use the dns challenge. Omit on update to keep them, send an empty list to clear them"`
}

type revokeIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Reason  string `json:"reason,omitempty" enum:"unspecified,affiliation_changed,superseded,cessation_of_operation" default:"unspecified"`
		Reissue bool   `json:"reissue,omitempty" doc:"Start a new issuance right after the revocation"`
	}
}

type chainOut struct {
	Body CertChain
}

type dnsTestIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Domain string `json:"domain" minLength:"1" maxLength:"253" doc:"A domain in a zone the credential manages"`
	}
}

type credentialIn struct {
	Body credentialBody
}

type credentialUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body credentialBody
}

type credentialOut struct {
	Body Credential
}

type credentialsOut struct {
	Body struct {
		Items []Credential `json:"items"`
	}
}

func deployChanged(ctx context.Context, before, after *Deploy) error {
	var a, b Deploy
	if before != nil {
		a = *before
	}
	if after != nil {
		b = *after
	}
	if a.Export == b.Export && (!b.Export || a.UID == b.UID && a.GID == b.GID) && slices.Equal(a.Containers, b.Containers) && (len(b.Containers) == 0 || a.Signal == b.Signal) {
		return nil
	}
	if auth.Elevated(ctx) {
		return nil
	}
	return api.Forbidden("sudo_required", "exporting keys and restarting containers after issuance needs sudo")
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return api.Invalid("invalid_certificate", "body."+fe.Field, fe.Msg, err.Error())
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrCredentialNotFound):
		return api.NotFound()
	case errors.Is(err, ErrNameTaken):
		return api.Conflict("name_taken", err.Error())
	case errors.Is(err, ErrNotRevocable):
		return api.Conflict("not_revocable", err.Error())
	case errors.Is(err, ErrInUse), errors.Is(err, ErrCredentialInUse):
		return api.Conflict("in_use", err.Error())
	case errors.Is(err, ErrCA):
		return api.NewError(http.StatusBadGateway, "ca_failed", err.Error())
	}
	return err
}

func (s *Service) settingsView(ctx context.Context) (certSettingsBody, error) {
	st, err := s.Settings(ctx)
	if err != nil {
		return certSettingsBody{}, err
	}
	out := certSettingsBody{Email: st.Email, CARoots: st.CARoots, DNSServers: append([]string{}, st.DNSServers...), EAB: make([]eabItem, 0, len(st.EAB)), CAs: CAs}
	for _, e := range st.EAB {
		out.EAB = append(out.EAB, eabItem{CA: e.CA, DirectoryURL: e.DirectoryURL, KID: e.KID, HasHMAC: len(e.HMAC) > 0})
	}
	return out, nil
}

func (s *Service) applySettings(ctx context.Context, in certSettingsBody) error {
	cur, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	next := Settings{Email: in.Email, CARoots: in.CARoots, DNSServers: in.DNSServers, EAB: make([]EAB, 0, len(in.EAB))}
	for _, e := range in.EAB {
		item := EAB{CA: e.CA, DirectoryURL: e.DirectoryURL, KID: e.KID}
		if e.HMAC != "" {
			if item.HMAC, err = s.sealHMAC(e.HMAC); err != nil {
				return err
			}
		} else if old := cur.eabFor(CertSpec{CA: e.CA, DirectoryURL: e.DirectoryURL}); old != nil && old.KID == e.KID {
			item.HMAC = old.HMAC
		}
		next.EAB = append(next.EAB, item)
	}
	return s.SaveSettings(ctx, next)
}

func Register(r *api.Registry, s *Service) {
	tag := "Certificates"
	api.Register(r, api.Op{
		ID: "listCertificates", Method: http.MethodGet, Path: "/certificates", Tag: tag, Scope: "certificates:read", ReadOnly: true,
		Summary: "List certificates",
	}, func(ctx context.Context, _ *empty) (*certsOut, error) {
		list, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &certsOut{}
		out.Body.Items = list
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getCertificateSettings", Method: http.MethodGet, Path: "/certificates/settings", Tag: tag, Scope: "certificates:read", ReadOnly: true,
		Summary: "ACME account settings and built-in CAs",
	}, func(ctx context.Context, _ *empty) (*certSettingsOut, error) {
		body, err := s.settingsView(ctx)
		if err != nil {
			return nil, err
		}
		return &certSettingsOut{Body: body}, nil
	})

	api.Register(r, api.Op{
		ID: "updateCertificateSettings", Method: http.MethodPut, Path: "/certificates/settings", Tag: tag, Scope: "certificates:write", Idempotent: true,
		Summary: "Update ACME account settings",
	}, func(ctx context.Context, in *settingsIn) (*certSettingsOut, error) {
		if err := s.applySettings(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		body, err := s.settingsView(ctx)
		if err != nil {
			return nil, err
		}
		return &certSettingsOut{Body: body}, nil
	})

	api.Register(r, api.Op{
		ID: "getCertificate", Method: http.MethodGet, Path: "/certificates/{id}", Tag: tag, Scope: "certificates:read", ReadOnly: true,
		Summary: "Get a certificate",
	}, func(ctx context.Context, in *idIn) (*certOut, error) {
		c, err := s.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &certOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "createCertificate", Method: http.MethodPost, Path: "/certificates", Tag: tag, Scope: "certificates:write", Status: http.StatusCreated, External: true, SudoIf: "export or containers change",
		Summary:     "Create a certificate",
		Description: "ACME certificates are issued by a background job (job_id). Upload and self-signed certificates are ready immediately.",
	}, func(ctx context.Context, in *createIn) (*certChangeOut, error) {
		if err := deployChanged(ctx, nil, in.Body.Spec.Deploy); err != nil {
			return nil, err
		}
		c, jobID, err := s.Create(ctx, Input{Name: in.Body.Name, Source: in.Body.Source, Spec: in.Body.Spec, Certificate: in.Body.Certificate, PrivateKey: in.Body.PrivateKey}, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.ID)
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "source", string(c.Source))
		audit.Detail(ctx, "domains", c.Spec.Domains)
		return &certChangeOut{Body: certChangeBody{Certificate: c, JobID: jobID}}, nil
	})

	api.Register(r, api.Op{
		ID: "updateCertificate", Method: http.MethodPut, Path: "/certificates/{id}", Tag: tag, Scope: "certificates:write", Idempotent: true, Destructive: true, External: true, SudoIf: "export or containers change",
		Summary:     "Update a certificate",
		Description: "Changing domains, CA, challenge or key type re-issues the certificate; the current one keeps serving until then.",
	}, func(ctx context.Context, in *updateIn) (*certChangeOut, error) {
		before, err := s.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		if err := deployChanged(ctx, before.Spec.Deploy, in.Body.Spec.Deploy); err != nil {
			return nil, err
		}
		c, jobID, err := s.Update(ctx, in.ID, Input{Spec: in.Body.Spec, Certificate: in.Body.Certificate, PrivateKey: in.Body.PrivateKey}, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "diff", audit.Diff(before.Spec, c.Spec))
		return &certChangeOut{Body: certChangeBody{Certificate: c, JobID: jobID}}, nil
	})

	api.Register(r, api.Op{
		ID: "renewCertificate", Method: http.MethodPost, Path: "/certificates/{id}/renew", Tag: tag, Scope: "certificates:write", Status: http.StatusAccepted, External: true,
		Summary: "Issue or renew an ACME certificate now",
	}, func(ctx context.Context, in *idIn) (*api.Accepted, error) {
		c, err := s.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		if c.Source != SourceACME {
			return nil, api.Conflict("not_acme", "only ACME certificates can be renewed")
		}
		jobID, err := s.Submit(ctx, c.ID, auth.ActorOf(ctx))
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "job", jobID)
		return api.NewAccepted(jobID, "queued"), nil
	})

	api.Register(r, api.Op{
		ID: "deleteCertificate", Method: http.MethodDelete, Path: "/certificates/{id}", Tag: tag, Scope: "certificates:write", Destructive: true, Idempotent: true,
		Summary:     "Delete a certificate",
		Description: "Fails while sites use the certificate.",
	}, func(ctx context.Context, in *idIn) (*empty, error) {
		c, err := s.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", c.Name)
		return nil, apiErr(s.Delete(ctx, in.ID))
	})

	api.Register(r, api.Op{
		ID: "revokeCertificate", Method: http.MethodPost, Path: "/certificates/{id}/revoke", Tag: tag, Scope: "certificates:write", Destructive: true, Sudo: true, External: true,
		Summary:     "Revoke an ACME certificate",
		Description: "Asks the CA to revoke the current certificate. Sites keep the revoked file until a new one is issued; reissue starts that job right away. Automatic renewal skips revoked certificates.",
	}, func(ctx context.Context, in *revokeIn) (*certChangeOut, error) {
		jobID, err := s.Revoke(ctx, in.ID, in.Body.Reason, in.Body.Reissue, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		c, err := s.Get(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "reason", in.Body.Reason)
		audit.Detail(ctx, "serial", c.Serial)
		return &certChangeOut{Body: certChangeBody{Certificate: c, JobID: jobID}}, nil
	})

	api.Register(r, api.Op{
		ID: "getCertificateChain", Method: http.MethodGet, Path: "/certificates/{id}/chain", Tag: tag, Scope: "certificates:read", ReadOnly: true,
		Summary:     "Certificate chain",
		Description: "Certificates from the leaf to the root, verified against the system roots and the extra CA roots from the settings.",
	}, func(ctx context.Context, in *idIn) (*chainOut, error) {
		ch, err := s.Chain(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &chainOut{Body: *ch}, nil
	})

	dtag := "DNS credentials"
	api.Register(r, api.Op{
		ID: "listDNSProviders", Method: http.MethodGet, Path: "/dns-providers", Tag: dtag, Scope: "certificates:read", ReadOnly: true,
		Summary: "DNS providers available for the dns-01 challenge",
	}, func(context.Context, *empty) (*providersOut, error) {
		out := &providersOut{}
		out.Body.Items = DNSProviders
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listDNSCredentials", Method: http.MethodGet, Path: "/dns-credentials", Tag: dtag, Scope: "certificates:read", ReadOnly: true,
		Summary: "List DNS credentials",
	}, func(ctx context.Context, _ *empty) (*credentialsOut, error) {
		list, err := s.Credentials(ctx)
		if err != nil {
			return nil, err
		}
		out := &credentialsOut{}
		out.Body.Items = list
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createDNSCredential", Sudo: true, Method: http.MethodPost, Path: "/dns-credentials", Tag: dtag, Scope: "certificates:write", Status: http.StatusCreated,
		Summary: "Store DNS provider credentials (encrypted)",
	}, func(ctx context.Context, in *credentialIn) (*credentialOut, error) {
		c, err := s.CreateCredential(ctx, CredentialInput(in.Body))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.ID)
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "provider", c.Provider)
		return &credentialOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "updateDNSCredential", Sudo: true, Method: http.MethodPut, Path: "/dns-credentials/{id}", Tag: dtag, Scope: "certificates:write", Idempotent: true,
		Summary: "Update DNS provider credentials",
	}, func(ctx context.Context, in *credentialUpdateIn) (*credentialOut, error) {
		c, err := s.UpdateCredential(ctx, in.ID, CredentialInput(in.Body))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "name", c.Name)
		audit.Detail(ctx, "provider", c.Provider)
		return &credentialOut{Body: *c}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteDNSCredential", Sudo: true, Method: http.MethodDelete, Path: "/dns-credentials/{id}", Tag: dtag, Scope: "certificates:write", Destructive: true, Idempotent: true,
		Summary: "Delete DNS provider credentials",
	}, func(ctx context.Context, in *idIn) (*empty, error) {
		return nil, apiErr(s.DeleteCredential(ctx, in.ID))
	})

	api.Register(r, api.Op{
		ID: "testDNSCredential", Method: http.MethodPost, Path: "/dns-credentials/{id}/test", Tag: dtag, Scope: "certificates:write", Status: http.StatusAccepted, External: true,
		Summary:     "Test DNS credentials",
		Description: "Creates a TXT record _acme-challenge.<domain> through the provider, waits until every authoritative nameserver answers with it and removes it.",
	}, func(ctx context.Context, in *dnsTestIn) (*api.Accepted, error) {
		jobID, err := s.SubmitDNSTest(ctx, in.ID, in.Body.Domain, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "domain", in.Body.Domain)
		audit.Detail(ctx, "job", jobID)
		return api.NewAccepted(jobID, "queued"), nil
	})
}
