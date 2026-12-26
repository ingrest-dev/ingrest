package waf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	DefaultCRS    = "v4.30.0"
	defaultCRSSHA = "3d678a41fd5aade34760127fef5dd64fd7a77848913fc0f70dde0cf467c94427"
	crsRepo       = "coreruleset/coreruleset"
	stateKey      = "waf.crs"
	maxArchive    = 32 << 20
	maxFile       = 8 << 20
	maxExtracted  = 128 << 20
	initRules     = "rules/REQUEST-901-INITIALIZATION.conf"
)

var ErrVersion = errors.New("unknown CRS version")

var versionRe = regexp.MustCompile(`^v4\.[0-9]{1,3}\.[0-9]{1,3}$`)

type CRSStatus struct {
	Version   string     `json:"version" doc:"OWASP CRS release used for new configurations"`
	Installed bool       `json:"installed"`
	Rules     int        `json:"rules" doc:"Rule files in the release"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	Previous  string     `json:"previous,omitempty" doc:"Release used before the last update, kept for config rollbacks"`
}

type state struct {
	Version   string     `json:"version"`
	Rules     int        `json:"rules"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	Previous  string     `json:"previous,omitempty"`
}

type Deps struct {
	Store     *store.Store
	Dir       string
	HTTP      *http.Client
	GitHub    string
	GitHubAPI string
	Now       func() time.Time
}

type Service struct {
	d  Deps
	mu sync.Mutex
}

func NewService(d Deps) *Service {
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 2 * time.Minute}
	}
	if d.GitHub == "" {
		d.GitHub = upstream.GitHub
	}
	if d.GitHubAPI == "" {
		d.GitHubAPI = upstream.GitHubAPI
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

func (s *Service) dir(version string) string { return filepath.Join(s.d.Dir, version) }

func (s *Service) state(ctx context.Context) (state, error) {
	st := state{Version: DefaultCRS}
	_, err := store.LoadJSON(ctx, s.d.Store.Q, stateKey, &st)
	return st, err
}

func (s *Service) save(ctx context.Context, st state) error {
	return store.SaveJSON(ctx, s.d.Store.Q, stateKey, st)
}

func (s *Service) installed(version string) bool {
	_, err := os.Stat(filepath.Join(s.dir(version), initRules))
	return err == nil
}

func (s *Service) Status(ctx context.Context) (CRSStatus, error) {
	st, err := s.state(ctx)
	if err != nil {
		return CRSStatus{}, err
	}
	return CRSStatus{Version: st.Version, Installed: s.installed(st.Version), Rules: st.Rules, UpdatedAt: st.UpdatedAt, Previous: st.Previous}, nil
}

func (s *Service) Current(ctx context.Context) (string, string, error) {
	st, err := s.state(ctx)
	if err != nil {
		return "", "", err
	}
	if !s.installed(st.Version) {
		return "", st.Version, nil
	}
	return filepath.Join(s.dir(st.Version), "rules"), st.Version, nil
}

func (s *Service) Ensure(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if s.installed(st.Version) {
		return nil
	}
	n, err := s.install(ctx, st.Version)
	if err != nil {
		return err
	}
	now := s.d.Now().UTC()
	st.Rules, st.UpdatedAt = n, &now
	return s.save(ctx, st)
}

func (s *Service) Latest(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.d.GitHubAPI+"/repos/"+crsRepo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := s.d.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("latest CRS release: %s", res.Status)
	}
	var rel struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&rel); err != nil {
		return "", err
	}
	if !versionRe.MatchString(rel.Tag) {
		return "", fmt.Errorf("unexpected CRS release %q", rel.Tag)
	}
	return rel.Tag, nil
}

func (s *Service) Switch(ctx context.Context, version string) (prev string, err error) {
	if !versionRe.MatchString(version) {
		return "", fmt.Errorf("%w: %q", ErrVersion, version)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.state(ctx)
	if err != nil {
		return "", err
	}
	n := st.Rules
	if version != st.Version || !s.installed(version) {
		if n, err = s.install(ctx, version); err != nil {
			return "", err
		}
	}
	now := s.d.Now().UTC()
	next := state{Version: version, Rules: n, UpdatedAt: &now, Previous: st.Previous}
	if version != st.Version {
		next.Previous = st.Version
	}
	if err := s.save(ctx, next); err != nil {
		return "", err
	}
	s.prune(next.Version, next.Previous)
	return st.Version, nil
}

func (s *Service) prune(keep ...string) {
	entries, err := os.ReadDir(s.d.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() && strings.HasPrefix(name, "v") && !contains(keep, name) {
			_ = os.RemoveAll(filepath.Join(s.d.Dir, name))
		}
	}
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) install(ctx context.Context, version string) (int, error) {
	if !versionRe.MatchString(version) {
		return 0, fmt.Errorf("invalid CRS version %q", version)
	}
	if err := os.MkdirAll(s.d.Dir, 0o755); err != nil {
		return 0, err
	}
	name := "coreruleset-" + strings.TrimPrefix(version, "v") + "-minimal.tar.gz"
	url := s.d.GitHub + "/" + crsRepo + "/releases/download/" + version + "/" + name
	archive, sum, err := httpx.Download(ctx, s.d.HTTP, url, s.d.Dir, "crs-*.tar.gz", maxArchive)
	if errors.Is(err, httpx.ErrNotFound) {
		return 0, fmt.Errorf("%w: %s", ErrVersion, version)
	}
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = archive.Close()
		_ = os.Remove(archive.Name())
	}()
	if version == DefaultCRS && sum != defaultCRSSHA {
		return 0, fmt.Errorf("CRS %s: sha256 %s does not match the pinned %s", version, sum, defaultCRSSHA)
	}
	tmp := s.dir(version) + ".tmp"
	_ = os.RemoveAll(tmp)
	files, err := fsutil.ExtractTarGz(archive, tmp, fsutil.TarOptions{MaxFile: maxFile, MaxTotal: maxExtracted, DirMode: 0o755, FileMode: 0o644})
	if err != nil {
		_ = os.RemoveAll(tmp)
		return 0, err
	}
	rules := 0
	for _, f := range files {
		if strings.HasPrefix(f, "rules/") && strings.HasSuffix(f, ".conf") {
			rules++
		}
	}
	if !contains(files, initRules) {
		_ = os.RemoveAll(tmp)
		return 0, fmt.Errorf("CRS %s: %s is missing from the archive", version, initRules)
	}
	dir := s.dir(version)
	_ = os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.RemoveAll(tmp)
		return 0, err
	}
	return rules, nil
}

func SetupVersion(version string) int {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != 3 {
		return 0
	}
	major, _ := strconv.Atoi(parts[0])
	minor, _ := strconv.Atoi(parts[1])
	patch, _ := strconv.Atoi(parts[2])
	return major*1000 + minor*10 + patch
}
