package apps

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	KeepDeliveries = 50
	HeaderHookTest = "X-Ingrest-Test"
)

type HookDelivery struct {
	ID         string    `json:"id" format:"uuid"`
	At         time.Time `json:"at"`
	Source     string    `json:"source" enum:"github,gitlab,gitea,bitbucket,token,test" doc:"Who sent it: a git provider by its headers, token for X-Ingrest-Token callers, test for the panel test"`
	Event      string    `json:"event"`
	Delivery   string    `json:"delivery,omitempty" doc:"Delivery id from the provider, to find it in its delivery list"`
	Status     string    `json:"status" enum:"queued,ignored,ok,refused,failed" doc:"queued started a deploy or sync, ignored was accepted with nothing to do, ok answered a ping, refused failed the signature or the payload check, failed hit an internal error"`
	Code       int       `json:"code" doc:"HTTP status sent back"`
	Reason     string    `json:"reason,omitempty"`
	Release    string    `json:"release,omitempty"`
	Job        string    `json:"job,omitempty"`
	IP         string    `json:"ip,omitempty"`
	DurationMS int       `json:"duration_ms"`
}

type DeliveryTarget struct {
	App string
}

func HookSource(r *http.Request) string {
	switch {
	case r.Header.Get(HeaderHookTest) != "":
		return "test"
	case r.Header.Get("X-GitHub-Event") != "":
		return "github"
	case r.Header.Get("X-Gitlab-Event") != "":
		return "gitlab"
	case r.Header.Get("X-Gitea-Event") != "", r.Header.Get("X-Forgejo-Event") != "", r.Header.Get("X-Gogs-Event") != "":
		return "gitea"
	case r.Header.Get("X-Event-Key") != "":
		return "bitbucket"
	}
	return "token"
}

var deliveryHeaders = []string{"X-GitHub-Delivery", "X-Gitea-Delivery", "X-Forgejo-Delivery", "X-Gogs-Delivery", "X-Gitlab-Event-UUID", "X-Request-UUID", "X-Hook-UUID"}

func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return textx.Cut(s, n)
}

func NewDelivery(r *http.Request, start time.Time) HookDelivery {
	d := HookDelivery{At: store.Now(), Source: HookSource(r), Event: clip(HookEvent(r), 64), DurationMS: int(time.Since(start).Milliseconds())}
	for _, h := range deliveryHeaders {
		if v := r.Header.Get(h); v != "" {
			d.Delivery = clip(v, 100)
			break
		}
	}
	ip := httpx.ClientIP(r.Context())
	if p := auth.PrincipalFrom(r.Context()); p != nil && p.IP.IsValid() {
		ip = p.IP
	}
	if ip.IsValid() {
		d.IP = ip.String()
	}
	return d
}

func (d *HookDelivery) Result(code int, status, reason, release, job string) {
	d.Code, d.Status, d.Reason, d.Release, d.Job = code, status, clip(reason, 300), release, job
	if d.Status == "error" {
		d.Status = "failed"
	}
}

func RecordDelivery(ctx context.Context, q *db.Queries, t DeliveryTarget, d HookDelivery) {
	ctx = context.WithoutCancel(ctx)
	p := db.InsertHookDeliveryParams{
		ID: uuid.Must(uuid.NewV7()).String(), At: d.At, Source: d.Source, Event: d.Event, Delivery: d.Delivery,
		Status: d.Status, Code: int64(d.Code), Reason: d.Reason, ReleaseID: d.Release, JobID: d.Job, IP: d.IP, DurationMs: int64(d.DurationMS),
	}
	if t.App == "" {
		return
	}
	p.AppID = sql.NullString{String: t.App, Valid: true}
	err := q.InsertHookDelivery(ctx, p)
	if err == nil {
		err = q.PruneAppHookDeliveries(ctx, db.PruneAppHookDeliveriesParams{AppID: p.AppID, Keep: KeepDeliveries})
	}
	if err != nil {
		slog.Warn("webhook delivery log", "app", t.App, "err", err)
	}
}

func ListDeliveries(ctx context.Context, q *db.Queries, t DeliveryTarget, limit int) ([]HookDelivery, error) {
	if limit <= 0 || limit > KeepDeliveries {
		limit = KeepDeliveries
	}
	rows, err := q.ListAppHookDeliveries(ctx, db.ListAppHookDeliveriesParams{AppID: sql.NullString{String: t.App, Valid: true}, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]HookDelivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, HookDelivery{
			ID: r.ID, At: r.At.UTC(), Source: r.Source, Event: r.Event, Delivery: r.Delivery, Status: r.Status, Code: int(r.Code),
			Reason: r.Reason, Release: r.ReleaseID, Job: r.JobID, IP: r.IP, DurationMS: int(r.DurationMs),
		})
	}
	return out, nil
}

type HookTest struct {
	Outcome    string      `json:"outcome" enum:"delivered,refused,closed,unreachable" doc:"delivered got a 2xx answer, refused another status, closed a connection closed with no answer (an unknown or disabled hook at that address, or the public port is off), unreachable no connection at all"`
	Code       int         `json:"code,omitempty"`
	Result     *HookResult `json:"result,omitempty"`
	Error      string      `json:"error,omitempty"`
	TLSError   string      `json:"tls_error,omitempty" doc:"The certificate did not verify; the test was repeated without verification. A provider needs SSL verification off for this address"`
	DurationMS int         `json:"duration_ms"`
}

var nodeHookPath = regexp.MustCompile(`^/hooks/node/[^/]+$`)

func CheckHookURL(raw, path string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid("url", "must be an http or https URL without credentials or query")
	}
	prefix, ok := strings.CutSuffix(u.Path, path)
	if !ok || (prefix != "" && !nodeHookPath.MatchString(prefix)) {
		return nil, invalid("url", "must end with the webhook path %s", path)
	}
	return u, nil
}

const testBody = `{"zen":"Ingrest webhook test","hook":{"type":"ingrest-test"}}`

func SendHookTest(ctx context.Context, u *url.URL, secret string) *HookTest {
	start := time.Now()
	out := &HookTest{}
	resp, err := postTest(ctx, u, secret, false)
	if err != nil && tlsVerifyError(err) {
		out.TLSError = errText(err)
		resp, err = postTest(ctx, u, secret, true)
	}
	out.DurationMS = int(time.Since(start).Milliseconds())
	if err != nil {
		out.Outcome = "unreachable"
		if closedEarly(err) {
			out.Outcome = "closed"
		}
		out.Error = errText(err)
		return out
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	out.Code = resp.StatusCode
	out.Outcome = "refused"
	if resp.StatusCode/100 == 2 {
		out.Outcome = "delivered"
	}
	var res HookResult
	if json.Unmarshal(b, &res) == nil && res.Status != "" {
		out.Result = &res
	} else if out.Outcome == "refused" {
		out.Error = clip(strings.TrimSpace(string(b)), 300)
	}
	return out
}

func postTest(ctx context.Context, u *url.URL, secret string, insecure bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(testBody))
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(testBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Ingrest-Hook-Test")
	req.Header.Set("X-GitHub-Event", "ping")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set(HeaderHookTest, "1")
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: insecure, MinVersion: tls.VersionTLS12}, //nolint:gosec
			ForceAttemptHTTP2: true,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client.Do(req)
}

func errText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return clip(err.Error(), 300)
}

func tlsVerifyError(err error) bool {
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	var verify *tls.CertificateVerificationError
	return errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &host) || errors.As(err, &verify)
}

func closedEarly(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return false
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	s := err.Error()
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || strings.Contains(s, "connection reset") || strings.Contains(s, "stream error") || strings.Contains(s, "server closed")
}

func (s *Service) Deliveries(ctx context.Context, id string, limit int) ([]HookDelivery, error) {
	if _, err := s.row(ctx, id); err != nil {
		return nil, err
	}
	return ListDeliveries(ctx, s.deps.Store.Q, DeliveryTarget{App: id}, limit)
}

var ErrHookTestUnavailable = errors.New("this app has no webhook to test")

func (s *Service) TestWebhook(ctx context.Context, id, raw string) (*HookTest, error) {
	row, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if row.ParentID != "" {
		return nil, fmt.Errorf("%w: previews have no webhook", ErrHookTestUnavailable)
	}
	if sp, err := s.spec(row); err == nil && sp.Source.Auth == AuthGitHubApp {
		return nil, fmt.Errorf("%w: GitHub App deliveries come to the shared app webhook", ErrHookTestUnavailable)
	}
	u, err := CheckHookURL(raw, WebhookPath+id)
	if err != nil {
		return nil, err
	}
	secret, err := s.WebhookSecret(ctx, id)
	if err != nil {
		return nil, err
	}
	return SendHookTest(ctx, u, secret), nil
}
