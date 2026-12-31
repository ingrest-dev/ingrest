package certs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"

	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/acme/api"
	"github.com/go-acme/lego/v5/certificate"
	"github.com/go-acme/lego/v5/challenge/dns01"
	legolog "github.com/go-acme/lego/v5/log"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
)

const (
	JobIssue        = "certificates.issue"
	checkInterval   = time.Hour
	ariRefresh      = 6 * time.Hour
	selfSignedRenew = 30 * 24 * time.Hour
	maxBackoff      = 24 * time.Hour
	stopTimeout     = 10 * time.Second
)

type Runtimes interface {
	Runtimes(ctx context.Context) ([]engine.Runtime, []engine.Probe)
}

type Paths struct {
	Certs  string
	Export string
	ACME   string
}

type Hooks struct {
	InUse       func(ctx context.Context, id string) ([]string, error)
	Changed     func(ctx context.Context, id string) error
	EdgeUp      func(ctx context.Context) error
	Inbound     func(ctx context.Context) string
	OpenInbound func(ctx context.Context) (func(), bool, error)
}

type Service struct {
	st         *store.Store
	box        *secrets.Box
	runner     *jobs.Runner
	runtimes   Runtimes
	paths      Paths
	hooks      Hooks
	mu         sync.Mutex
	accountsMu sync.Mutex
	accounts   map[string]chan struct{}
	now        func() time.Time
	drift      *drift.Board
	lost       map[string]bool
	acmeWait   time.Duration
}

func (s *Service) SetACMETimeout(d time.Duration) {
	if d > 0 {
		s.acmeWait = d
	}
}

func NewService(st *store.Store, box *secrets.Box, runner *jobs.Runner, runtimes Runtimes, paths Paths) *Service {
	legolog.SetDefault(slog.Default().With("component", "acme"))
	s := &Service{st: st, box: box, runner: runner, runtimes: runtimes, paths: paths, now: func() time.Time { return time.Now().UTC() }, lost: map[string]bool{}}
	runner.Register(jobs.Kind{Name: JobIssue, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p issueParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, s.issue(ctx, p.ID, run)
	}})
	runner.Register(jobs.Kind{Name: JobDNSTest, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p dnsTestParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		if err := s.dnsTest(ctx, p, run); err != nil {
			return nil, err
		}
		var res DNSTestResult
		if zone, zerr := dns01.DefaultClient().FindZoneByFqdn(ctx, strings.TrimSuffix(p.Domain, ".")+"."); zerr == nil {
			res.Zone = dns01.UnFqdn(zone)
		}
		return res, nil
	}})
	return s
}

func (s *Service) SetHooks(h Hooks) { s.hooks = h }

type issueParams struct {
	ID string `json:"id"`
}

func nullTime(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func fromRow(row db.Certificate) (Certificate, error) {
	c := Certificate{
		ID: row.ID, NodeID: row.NodeID, Name: row.Name, Source: Source(row.Source), Status: row.Status,
		Issuer: row.Issuer, Serial: row.Serial, NotBefore: nullTime(row.NotBefore), NotAfter: nullTime(row.NotAfter),
		RenewAt: nullTime(row.RenewAt), LastError: row.LastError, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if err := json.Unmarshal([]byte(row.Subjects), &c.Subjects); err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(row.Spec), &c.Spec)
}

func (s *Service) List(ctx context.Context) ([]Certificate, error) {
	rows, err := s.st.Q.ListCertificates(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]Certificate, 0, len(rows))
	for _, r := range rows {
		c, err := fromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*Certificate, error) {
	row, err := s.st.Q.GetCertificate(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c, err := fromRow(row)
	return &c, err
}

func (s *Service) Exists(ctx context.Context, id string) (bool, error) {
	_, err := s.st.Q.GetCertificate(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) dir(id string) string { return filepath.Join(s.paths.Certs, id) }

func (s *Service) Files(id string) (chain, key string, ok bool) {
	chain, key = filepath.Join(s.dir(id), ChainFile), filepath.Join(s.dir(id), KeyFile)
	_, errC := os.Stat(chain)
	_, errK := os.Stat(key)
	return chain, key, errC == nil && errK == nil
}

type Input struct {
	Name        string
	Source      Source
	Spec        CertSpec
	Certificate string
	PrivateKey  string
}

func (s *Service) checkCredential(ctx context.Context, sp CertSpec) error {
	if sp.DNSCredential == "" {
		return nil
	}
	if _, err := s.st.Q.GetDNSCredential(ctx, sp.DNSCredential); errors.Is(err, sql.ErrNoRows) {
		return invalid("spec.dns_credential", "unknown DNS credential")
	} else if err != nil {
		return err
	}
	return nil
}

func (s *Service) Create(ctx context.Context, in Input, actor string) (*Certificate, string, error) {
	if err := validName(in.Name); err != nil {
		return nil, "", err
	}
	if err := normalize(in.Source, &in.Spec); err != nil {
		return nil, "", err
	}
	if err := s.checkCredential(ctx, in.Spec); err != nil {
		return nil, "", err
	}
	chain, key, err := s.material(in)
	if err != nil {
		return nil, "", err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, "", err
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, "", err
	}
	now := store.Now()
	err = s.st.Q.InsertCertificate(ctx, db.InsertCertificateParams{
		ID: id.String(), NodeID: store.LocalNode, Name: in.Name, Source: string(in.Source), Spec: string(spec),
		Status: StatusPending, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			return nil, "", ErrNameTaken
		}
		return nil, "", err
	}
	jobID, err := s.provision(ctx, id.String(), in.Source, chain, key, actor)
	if err != nil {
		return nil, "", err
	}
	c, err := s.Get(ctx, id.String())
	return c, jobID, err
}

func (s *Service) material(in Input) (chain, key []byte, err error) {
	switch in.Source {
	case SourceUpload:
		chain, key = []byte(in.Certificate), []byte(in.PrivateKey)
		_, err = validatePair(chain, key)
	case SourceSelfSigned:
		chain, key, err = selfSigned(in.Spec.Domains, in.Spec.KeyType)
	}
	return chain, key, err
}

func (s *Service) provision(ctx context.Context, id string, src Source, chain, key []byte, actor string) (string, error) {
	if src == SourceACME {
		return s.Submit(ctx, id, actor)
	}
	return "", s.install(ctx, id, chain, key, io.Discard)
}

func issuanceChanged(a, b CertSpec) bool {
	return !slices.Equal(a.Domains, b.Domains) || a.CA != b.CA || a.DirectoryURL != b.DirectoryURL ||
		a.Challenge != b.Challenge || a.DNSCredential != b.DNSCredential || a.KeyType != b.KeyType
}

func (s *Service) Update(ctx context.Context, id string, in Input, actor string) (*Certificate, string, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, "", err
	}
	in.Source = cur.Source
	if err := normalize(in.Source, &in.Spec); err != nil {
		return nil, "", err
	}
	if err := s.checkCredential(ctx, in.Spec); err != nil {
		return nil, "", err
	}
	reissue := issuanceChanged(cur.Spec, in.Spec) || (in.Source == SourceUpload && in.Certificate != "")
	var chain, key []byte
	if reissue {
		if chain, key, err = s.material(in); err != nil {
			return nil, "", err
		}
	}
	spec, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, "", err
	}
	if _, err := s.st.Q.UpdateCertificateSpec(ctx, db.UpdateCertificateSpecParams{Spec: string(spec), Status: cur.Status, UpdatedAt: store.Now(), ID: id}); err != nil {
		return nil, "", err
	}
	jobID := ""
	if reissue {
		if jobID, err = s.provision(ctx, id, in.Source, chain, key, actor); err != nil {
			return nil, "", err
		}
	} else {
		if err := s.restoreRenewal(ctx, cur); err != nil {
			return nil, "", err
		}
		if err := s.syncExport(cur, in.Spec.Deploy); err != nil {
			return nil, "", err
		}
	}
	c, err := s.Get(ctx, id)
	return c, jobID, err
}

func (s *Service) syncExport(c *Certificate, d *Deploy) error {
	dir := filepath.Join(s.paths.Export, c.Name)
	if d == nil || !d.Export {
		return os.RemoveAll(dir)
	}
	chain, key, err := readPair(s.dir(c.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.paths.Export, 0o711); err != nil {
		return err
	}
	return writePair(dir, chain, key, exportUID(d), d.GID)
}

func exportUID(d *Deploy) int {
	if d.UID != 0 || d.GID != 0 {
		return d.UID
	}
	return -1
}

func (s *Service) restoreRenewal(ctx context.Context, c *Certificate) error {
	if c.RenewAt == nil {
		return nil
	}
	return s.st.Q.SetCertificateRenewal(ctx, db.SetCertificateRenewalParams{RenewAt: store.NullTime(*c.RenewAt), AriCheckedAt: sql.NullTime{}, ID: c.ID})
}

func (s *Service) Delete(ctx context.Context, id string) error {
	c, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if s.hooks.InUse != nil {
		sites, err := s.hooks.InUse(ctx, id)
		if err != nil {
			return err
		}
		if len(sites) > 0 {
			return fmt.Errorf("%w: %v", ErrInUse, sites)
		}
	}
	if _, err := s.st.Q.DeleteCertificate(ctx, id); err != nil {
		return err
	}
	return errors.Join(os.RemoveAll(s.dir(id)), os.RemoveAll(filepath.Join(s.paths.Export, c.Name)))
}

func (s *Service) Submit(ctx context.Context, id, actor string) (string, error) {
	if err := s.st.Q.SetCertificateAttempt(ctx, db.SetCertificateAttemptParams{LastAttemptAt: store.NullTime(s.now()), ID: id}); err != nil {
		return "", err
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobIssue, Target: id, LockKey: "certificate:" + id, Params: issueParams{ID: id}, Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) issue(ctx context.Context, id string, out io.Writer) (err error) {
	c, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if c.Source != SourceACME {
		return fmt.Errorf("certificate %s is not issued via ACME", c.Name)
	}
	defer func() {
		if err != nil {
			status := StatusFailed
			if c.Status == StatusValid && c.NotAfter != nil && c.NotAfter.After(s.now()) {
				status = StatusValid
			}
			ferr := s.st.Q.SetCertificateFailed(context.WithoutCancel(ctx), db.SetCertificateFailedParams{Status: status, LastError: err.Error(), UpdatedAt: store.Now(), ID: id})
			err = errors.Join(err, ferr)
		}
	}()
	settings, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	hc, ca := watchCA(settings.httpClient(), directoryURL(c.Spec))
	fmt.Fprintf(out, "CA: %s\n", directoryURL(c.Spec))
	req := certificate.ObtainRequest{Domains: c.Spec.Domains, KeyType: legoKeyType(c.Spec.KeyType), Bundle: true}
	if chain, _, err := readPair(s.dir(id)); err == nil && slices.Equal(c.Subjects, c.Spec.Domains) {
		if info, err := inspect(chain); err == nil {
			if certID, err := api.MakeARICertID(info.Leaf); err == nil {
				req.ReplacesCertID = certID
			}
		}
	}
	opened, closeWindow := false, func() {}
	var werr error
	if c.Spec.Challenge != ChallengeDNS && s.hooks.OpenInbound != nil {
		var closeFn func()
		var ok bool
		closeFn, ok, werr = s.hooks.OpenInbound(ctx)
		if closeFn != nil {
			closeWindow = sync.OnceFunc(closeFn)
		}
		defer closeWindow()
		switch {
		case werr != nil:
			fmt.Fprintf(out, "firewall: could not open tcp/80 for CA validation: %v\n", werr)
		case ok:
			opened = true
			fmt.Fprintln(out, "firewall: tcp/80 is open to all sources for CA validation (geo_block, asn_block and block lists skipped); it closes after the order, in 10 minutes at the latest")
		}
	}
	res, err := s.obtain(ctx, c, settings, hc, req, out)
	if req.ReplacesCertID != "" && replacesRejected(err) {
		fmt.Fprintf(out, "the CA rejected the renewal link to the current certificate (%v), ordering a new one\n", err)
		req.ReplacesCertID = ""
		res, err = s.obtain(ctx, c, settings, hc, req, out)
	}
	if accountGone(err) {
		fmt.Fprintln(out, "the CA no longer knows the ACME account, registering a new one")
		if err := s.st.Q.DeleteACMEAccount(ctx, db.DeleteACMEAccountParams{DirectoryUrl: directoryURL(c.Spec), Email: settings.Email}); err != nil {
			return err
		}
		res, err = s.obtain(ctx, c, settings, hc, req, out)
	}
	closeWindow()
	if err != nil {
		if caUnreachable(err, directoryURL(c.Spec), ca.down.Load()) {
			return fmt.Errorf("%w; the CA could not be reached from this server: check outbound rules and DNS", err)
		}
		if c.Spec.Challenge != ChallengeDNS && !opened && s.hooks.Inbound != nil && validationBlocked(err) {
			if hint := s.hooks.Inbound(ctx); hint != "" {
				if werr != nil {
					return fmt.Errorf("%w; the firewall drops some sources by geo_block, asn_block or block lists and tcp/80 could not be opened for validation (%w); use a DNS credential with the domain's zone to validate over DNS", err, werr)
				}
				return fmt.Errorf("%w; %s", err, hint)
			}
		}
		return err
	}
	fmt.Fprintln(out, "certificate issued")
	return s.install(ctx, id, res.Certificate, res.PrivateKey, out)
}

func (s *Service) obtain(ctx context.Context, c *Certificate, settings Settings, hc *http.Client, req certificate.ObtainRequest, out io.Writer) (*certificate.Resource, error) {
	user, err := s.account(ctx, c.Spec, settings, hc)
	if err != nil {
		return nil, err
	}
	client, err := newClient(ctx, user, directoryURL(c.Spec), hc)
	if err != nil {
		return nil, err
	}
	switch c.Spec.Challenge {
	case ChallengeDNS:
		prov, err := s.dnsProvider(ctx, c.Spec.DNSCredential)
		if err != nil {
			return nil, err
		}
		useDNSServers(settings.DNSServers)
		wait := &propagation{ctx: ctx, out: out, now: s.now}
		if err := client.Challenge.SetDNS01Provider(cleansUpAfterCancel(prov, s.acmeWait), dns01.DisableRecursiveNSsPropagationRequirement(), dns01.WrapPreCheck(wait.check)); err != nil {
			return nil, err
		}
		fmt.Fprintln(out, "challenge: dns-01")
	default:
		if s.hooks.EdgeUp != nil {
			if err := s.hooks.EdgeUp(ctx); err != nil {
				return nil, fmt.Errorf("HTTP-01 needs the web server serving port 80: %w", err)
			}
		}
		if err := client.Challenge.SetHTTP01Provider(webroot{root: s.paths.ACME}); err != nil {
			return nil, err
		}
		fmt.Fprintln(out, "challenge: http-01")
	}
	fmt.Fprintf(out, "requesting certificate for %v\n", c.Spec.Domains)
	return client.Certificate.Obtain(ctx, req)
}

func replacesRejected(err error) bool {
	var pd *acme.ProblemDetails
	if !errors.As(err, &pd) {
		return false
	}
	detail := strings.ToLower(pd.Detail)
	return pd.Type == acme.AlreadyReplacedErrorType || (pd.Type == acme.MalformedErrorType && (strings.Contains(detail, "ari") || strings.Contains(detail, "replace")))
}

func accountGone(err error) bool {
	var pd *acme.ProblemDetails
	return errors.As(err, &pd) && pd.Type == acme.AccountDoesNotExistErrorType
}

func (s *Service) install(ctx context.Context, id string, chain, key []byte, out io.Writer) error {
	c, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	info, err := inspect(chain)
	if err != nil {
		return err
	}
	if err := writePair(s.dir(id), chain, key, -1, 0); err != nil {
		return err
	}
	subjects, err := json.Marshal(info.Subjects)
	if err != nil {
		return err
	}
	renewAt := s.renewAt(ctx, c, info)
	status := StatusValid
	if info.NotAfter.Before(s.now()) {
		status = StatusExpired
	}
	err = s.st.Q.SetCertificateIssued(ctx, db.SetCertificateIssuedParams{
		Status: status, Subjects: string(subjects), Issuer: info.Issuer, Serial: info.Serial,
		NotBefore: store.NullTime(info.NotBefore), NotAfter: store.NullTime(info.NotAfter),
		RenewAt: store.NullTime(renewAt), AriCheckedAt: store.NullTime(s.now()), UpdatedAt: store.Now(), ID: id,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "valid until %s, renewal planned at %s\n", info.NotAfter.Format(time.RFC3339), renewAt.Format(time.RFC3339))
	s.afterInstall(ctx, c, chain, key, out)
	return nil
}

func (s *Service) afterInstall(ctx context.Context, c *Certificate, chain, key []byte, out io.Writer) {
	if err := s.deploy(ctx, c, chain, key, out); err != nil {
		fmt.Fprintf(out, "deploy hooks: %v\n", err)
		slog.Warn("certificate deploy hooks", "certificate", c.Name, "err", err)
	}
	if s.hooks.Changed != nil {
		if err := s.hooks.Changed(ctx, c.ID); err != nil {
			fmt.Fprintf(out, "reload sites: %v\n", err)
			slog.Warn("reload sites after certificate change", "certificate", c.Name, "err", err)
		}
	}
}

func fallbackRenewAt(src Source, info *leafInfo) time.Time {
	if src == SourceSelfSigned {
		return info.NotAfter.Add(-selfSignedRenew)
	}
	return info.NotAfter.Add(-info.NotAfter.Sub(info.NotBefore) / 3)
}

func (s *Service) renewAt(ctx context.Context, c *Certificate, info *leafInfo) time.Time {
	if c.Source != SourceACME {
		return fallbackRenewAt(c.Source, info)
	}
	if at, err := s.ariWindow(ctx, c, info); err == nil {
		return at
	} else if !errors.Is(err, api.ErrNoARI) {
		slog.Debug("ACME renewal info", "certificate", c.Name, "err", err)
	}
	return fallbackRenewAt(c.Source, info)
}

func (s *Service) ariWindow(ctx context.Context, c *Certificate, info *leafInfo) (time.Time, error) {
	settings, err := s.Settings(ctx)
	if err != nil {
		return time.Time{}, err
	}
	hc := settings.httpClient()
	user, err := s.account(ctx, c.Spec, settings, hc)
	if err != nil {
		return time.Time{}, err
	}
	client, err := newClient(ctx, user, directoryURL(c.Spec), hc)
	if err != nil {
		return time.Time{}, err
	}
	ri, err := client.Certificate.GetRenewalInfo(ctx, info.Leaf)
	if err != nil {
		return time.Time{}, err
	}
	if at := ri.ShouldRenewAt(s.now(), checkInterval); at != nil {
		return at.UTC(), nil
	}
	return ri.SuggestedWindow.Start.UTC(), nil
}

func (s *Service) deploy(ctx context.Context, c *Certificate, chain, key []byte, out io.Writer) error {
	d := c.Spec.Deploy
	if d == nil {
		return nil
	}
	var errs []error
	if d.Export {
		dir := filepath.Join(s.paths.Export, c.Name)
		if !samePair(dir, chain, key) {
			if err := os.MkdirAll(s.paths.Export, 0o711); err != nil {
				return err
			}
			errs = append(errs, writePair(dir, chain, key, exportUID(d), d.GID))
			fmt.Fprintf(out, "exported to %s\n", dir)
		}
	}
	if len(d.Containers) == 0 {
		return errors.Join(errs...)
	}
	runtimes, _ := s.runtimes.Runtimes(ctx)
	for _, name := range d.Containers {
		errs = append(errs, s.notify(ctx, runtimes, name, d.Signal, out))
	}
	return errors.Join(errs...)
}

func (s *Service) notify(ctx context.Context, runtimes []engine.Runtime, name, signal string, out io.Writer) error {
	for _, rt := range runtimes {
		cur, err := rt.Container(ctx, name)
		if err != nil {
			return err
		}
		if cur == nil {
			continue
		}
		if signal != "" {
			fmt.Fprintf(out, "sending %s to %s\n", signal, name)
			err := engine.SignalProcess(ctx, rt, cur.ID, signal)
			if !errors.Is(err, engine.ErrUnknownProcess) {
				return err
			}
			fmt.Fprintf(out, "warning: %v; Docker sends the signal and counts %s as stopped by hand: with the restart policy unless-stopped it stays off after a reboot\n", err, name)
			return rt.SignalContainer(ctx, cur.ID, signal)
		}
		fmt.Fprintf(out, "restarting %s\n", name)
		if err := rt.StopContainer(ctx, cur.ID, stopTimeout); err != nil {
			return err
		}
		return rt.StartContainer(ctx, cur.ID)
	}
	return fmt.Errorf("container %s not found", name)
}

func backoff(failures int64) time.Duration {
	d := time.Hour
	for i := int64(1); i < failures && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

func (s *Service) Task() systasks.Task {
	return systasks.Task{Key: "certs.renew", Every: checkInterval, Pausable: true, Run: func(ctx context.Context, _ bool) error { return s.CheckRenewals(ctx) }, WorkAt: s.nextRenewal}
}

func (s *Service) nextRenewal(ctx context.Context) *time.Time {
	rows, err := s.st.Q.ListCertificates(ctx, store.LocalNode)
	if err != nil {
		return nil
	}
	var next *time.Time
	for _, row := range rows {
		c, err := fromRow(row)
		if err != nil || c.Status == StatusRevoked {
			continue
		}
		var at time.Time
		switch {
		case c.Source == SourceSelfSigned && c.RenewAt != nil:
			at = *c.RenewAt
		case c.Source != SourceACME || c.Spec.ManualRenew:
			continue
		case c.Status != StatusValid:
			at = s.now()
		case c.RenewAt != nil:
			at = *c.RenewAt
		default:
			continue
		}
		if c.Source == SourceACME && row.LastAttemptAt.Valid {
			if retry := row.LastAttemptAt.Time.Add(backoff(row.Failures)); retry.After(at) {
				at = retry
			}
		}
		if next == nil || at.Before(*next) {
			next = &at
		}
	}
	return next
}

func (s *Service) CheckRenewals(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.st.Q.ListCertificates(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rows {
		errs = append(errs, s.checkOne(ctx, row))
	}
	return errors.Join(errs...)
}

func (s *Service) checkOne(ctx context.Context, row db.Certificate) error {
	c, err := fromRow(row)
	if err != nil {
		return err
	}
	now := s.now()
	if c.Status == StatusValid && c.NotAfter != nil && c.NotAfter.Before(now) {
		if err := s.st.Q.SetCertificateStatus(ctx, db.SetCertificateStatusParams{Status: StatusExpired, UpdatedAt: store.Now(), ID: c.ID}); err != nil {
			return err
		}
		c.Status = StatusExpired
	}
	switch c.Source {
	case SourceSelfSigned:
		if c.RenewAt != nil && !c.RenewAt.After(now) {
			chain, key, err := selfSigned(c.Spec.Domains, c.Spec.KeyType)
			if err != nil {
				return err
			}
			return s.install(ctx, c.ID, chain, key, io.Discard)
		}
	case SourceACME:
		if c.Status == StatusRevoked {
			return nil
		}
		if c.Status == StatusValid && c.NotAfter != nil && (!row.AriCheckedAt.Valid || now.Sub(row.AriCheckedAt.Time) > ariRefresh) {
			if chain, _, err := readPair(s.dir(c.ID)); err == nil {
				if info, err := inspect(chain); err == nil {
					at := s.renewAt(ctx, &c, info)
					c.RenewAt = &at
					if err := s.st.Q.SetCertificateRenewal(ctx, db.SetCertificateRenewalParams{RenewAt: store.NullTime(at), AriCheckedAt: store.NullTime(now), ID: c.ID}); err != nil {
						return err
					}
				}
			}
		}
		if c.Spec.ManualRenew {
			return nil
		}
		due := c.Status != StatusValid || (c.RenewAt != nil && !c.RenewAt.After(now))
		waited := !row.LastAttemptAt.Valid || now.Sub(row.LastAttemptAt.Time) >= backoff(row.Failures)
		if due && waited {
			_, err := s.Submit(ctx, c.ID, "system")
			return err
		}
	}
	return nil
}

func problems(err error) []*acme.ProblemDetails {
	var out []*acme.ProblemDetails
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if pd, ok := e.(*acme.ProblemDetails); ok { //nolint:errorlint
			out = append(out, pd)
		}
		switch u := e.(type) { //nolint:errorlint
		case interface{ Unwrap() []error }:
			for _, x := range u.Unwrap() {
				walk(x)
			}
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		}
	}
	walk(err)
	return out
}

func validationBlocked(err error) bool {
	blocked := func(t string) bool { return t == acme.ConnectionErrorType || t == acme.TLSErrorType }
	for _, pd := range problems(err) {
		if blocked(pd.Type) {
			return true
		}
		for _, sp := range pd.SubProblems {
			if blocked(sp.Type) {
				return true
			}
		}
	}
	return false
}

type caWatch struct {
	next http.RoundTripper
	host string
	down atomic.Bool
}

func (w *caWatch) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := w.next.RoundTrip(r)
	if r.URL.Host == w.host {
		w.down.Store(err != nil)
	}
	return resp, err
}

func watchCA(hc *http.Client, directory string) (*http.Client, *caWatch) {
	w := &caWatch{next: hc.Transport}
	if u, err := url.Parse(directory); err == nil {
		w.host = u.Host
	}
	out := *hc
	out.Transport = w
	return &out, w
}

func caUnreachable(err error, directory string, lastDown bool) bool {
	if len(problems(err)) > 0 {
		return false
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return lastDown
	}
	at, err1 := url.Parse(ue.URL)
	ca, err2 := url.Parse(directory)
	return err1 == nil && err2 == nil && at.Host == ca.Host
}
