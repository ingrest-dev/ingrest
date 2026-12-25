package containers

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/distribution/reference"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
}

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

type registryClient struct {
	http    *http.Client
	creds   func(ctx context.Context, host string) (*RegistryCred, error)
	scheme  string
	hubHost string
}

const maxManifest = 4 << 20

type publicOnlyKey struct{}

func publicOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicOnlyKey{}, true)
}

func guardDial(ctx context.Context, _, address string, _ syscall.RawConn) error {
	if ctx.Value(publicOnlyKey{}) == nil {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !hostres.PublicAddr(ap.Addr()) {
		return fmt.Errorf("%s is not a public address; add this registry under Settings → Registries to allow it", ap.Addr())
	}
	return nil
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many registry redirects")
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("registry redirect to %s refused", req.URL.Scheme)
	}
	return nil
}

func newRegistryClient(creds func(ctx context.Context, host string) (*RegistryCred, error)) *registryClient {
	dialer := &net.Dialer{Timeout: 10 * time.Second, ControlContext: guardDial}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: dialer.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConns: 16}
	return &registryClient{http: &http.Client{Timeout: 30 * time.Second, Transport: transport, CheckRedirect: checkRedirect}, creds: creds, scheme: "https", hubHost: upstream.DockerHubRegistry}
}

func (c *registryClient) host(ref reference.Named) string {
	if d := reference.Domain(ref); d != "docker.io" {
		return d
	}
	return c.hubHost
}

func (c *registryClient) manifestURL(ref reference.NamedTagged) string {
	return fmt.Sprintf("%s://%s/v2/%s/manifests/%s", c.scheme, c.host(ref), reference.Path(ref), ref.Tag())
}

type registrySession struct {
	c    *registryClient
	ctx  context.Context
	cred *RegistryCred
	repo string
	auth string
}

func (c *registryClient) session(ctx context.Context, ref reference.Named) (*registrySession, error) {
	s := &registrySession{c: c, ctx: ctx, repo: reference.Path(ref)}
	if c.creds != nil {
		cred, err := c.creds(ctx, reference.Domain(ref))
		if err != nil {
			return nil, fmt.Errorf("registry credentials: %w", err)
		}
		if cred != nil {
			s.cred = cred
			s.ctx = context.WithValue(ctx, publicOnlyKey{}, nil)
		}
	}
	return s, nil
}

func (s *registrySession) do(method, u string) (*http.Response, error) {
	resp, err := s.c.request(s.ctx, method, u, s.auth)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	_ = resp.Body.Close()
	if s.auth, err = s.c.authorize(s.ctx, challenge, s.cred, s.repo); err != nil {
		return nil, err
	}
	return s.c.request(s.ctx, method, u, s.auth)
}

func registryStatus(resp *http.Response, ref reference.Named, what string) error {
	domain := reference.Domain(ref)
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return fmt.Errorf("%s not found in %s", what, domain)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("access to %s denied by %s", reference.Path(ref), domain)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%s rate limit reached", domain)
	}
	return fmt.Errorf("%s: %s", domain, resp.Status)
}

func (c *registryClient) Digest(ctx context.Context, ref reference.NamedTagged) (string, error) {
	sess, err := c.session(ctx, ref)
	if err != nil {
		return "", err
	}
	u := c.manifestURL(ref)
	resp, err := sess.do(http.MethodHead, u)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusOK && resp.Header.Get("Docker-Content-Digest") == "" {
		_ = resp.Body.Close()
		if resp, err = sess.do(http.MethodGet, u); err != nil {
			return "", err
		}
	}
	defer func() { _ = resp.Body.Close() }()
	if err := registryStatus(resp, ref, "tag "+ref.Tag()); err != nil {
		return "", err
	}
	if d := resp.Header.Get("Docker-Content-Digest"); d != "" {
		return d, nil
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(resp.Body, maxManifest+1))
	if err != nil {
		return "", err
	}
	if n > maxManifest {
		return "", fmt.Errorf("the manifest of %s is too large and %s sent no digest", reference.Path(ref), reference.Domain(ref))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func (c *registryClient) request(ctx context.Context, method, u, auth string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", strings.Join(manifestTypes, ", "))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("registry request: %w", err)
	}
	return resp, nil
}

func (c *registryClient) authorize(ctx context.Context, challenge string, cred *RegistryCred, repo string) (string, error) {
	scheme, rest, _ := strings.Cut(challenge, " ")
	params := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(rest, -1) {
		params[strings.ToLower(m[1])] = m[2]
	}
	switch strings.ToLower(scheme) {
	case "basic":
		if cred == nil {
			return "", errors.New("the registry requires credentials; add them under Settings → Registries")
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(cred.Username+":"+cred.Password)), nil
	case "bearer":
	default:
		return "", fmt.Errorf("unsupported registry auth %q", scheme)
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme == "" || c.scheme == "https" && realm.Scheme != "https" {
		return "", errors.New("registry returned an invalid auth realm")
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + repo + ":pull"
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if cred != nil {
		req.SetBasicAuth(cred.Username, cred.Password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("registry token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		if cred != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return "", fmt.Errorf("registry token: %s; check the credentials for %s", resp.Status, cred.Host)
		}
		return "", fmt.Errorf("registry token: %s", resp.Status)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return "", fmt.Errorf("registry token: %w", err)
	}
	t := tok.Token
	if t == "" {
		t = tok.AccessToken
	}
	if t == "" {
		return "", errors.New("registry token: empty token")
	}
	return "Bearer " + t, nil
}

type ImageIndex struct {
	Digest    string
	Platforms []string
}

func IndexOf(ctx context.Context, image string) (*ImageIndex, error) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return nil, err
	}
	tagged, ok := reference.TagNameOnly(named).(reference.NamedTagged)
	if !ok {
		return nil, fmt.Errorf("%s has no tag", image)
	}
	return newRegistryClient(nil).index(ctx, tagged)
}

func (c *registryClient) index(ctx context.Context, ref reference.NamedTagged) (*ImageIndex, error) {
	sess, err := c.session(ctx, ref)
	if err != nil {
		return nil, err
	}
	resp, err := sess.do(http.MethodGet, c.manifestURL(ref))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", ref.String(), resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxManifest {
		return nil, fmt.Errorf("the manifest of %s is too large", ref.String())
	}
	sum := sha256.Sum256(body)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if d := resp.Header.Get("Docker-Content-Digest"); d != "" && d != digest {
		return nil, fmt.Errorf("%s: the registry digest %s does not match the manifest %s", ref.String(), d, digest)
	}
	var idx struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			Platform *struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
				Variant      string `json:"variant"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(body, &idx); err != nil {
		return nil, err
	}
	out := &ImageIndex{Digest: digest}
	for _, m := range idx.Manifests {
		if p := m.Platform; p != nil && p.OS != "unknown" {
			out.Platforms = append(out.Platforms, p.OS+"/"+p.Architecture)
		}
	}
	return out, nil
}
