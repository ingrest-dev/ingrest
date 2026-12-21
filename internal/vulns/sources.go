package vulns

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/lazyre"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	sourcesKey = "vulns.sources"

	EngineTrivy = "trivy"
	EngineOSV   = "osv"

	trivyBinaryBytes   = 176 << 20
	trivyDownloadBytes = 53 << 20
	trivyDBBytes       = 1600 << 20
	trivyDBPackedBytes = 138 << 20
	trivyMemoryBytes   = 200 << 20
	listMemoryBytes    = 160 << 20
)

var (
	checkIntervals = []int{15, 60, 360, 1440}
	repoRe         = lazyre.New(`^([a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?)/([a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*):([A-Za-z0-9_][A-Za-z0-9._-]{0,127})$`)
)

var DefaultDBRepositories = []string{"ghcr.io/aquasecurity/trivy-db:2", "mirror.gcr.io/aquasec/trivy-db:2"}

type VulnSources struct {
	Engine         string   `json:"engine,omitempty" enum:"trivy,osv" doc:"trivy keeps the vulnerability database on this server; osv sends package names and versions to api.osv.dev and stores no database. Empty until chosen; nothing is scanned or downloaded before that"`
	CheckMinutes   int      `json:"check_minutes" enum:"15,60,360,1440" doc:"How often the database, OSV and KEV are checked and changed targets rescanned"`
	FullHours      int      `json:"full_hours" minimum:"12" maximum:"168" doc:"Full rescan of every target, even unchanged ones"`
	Host           bool     `json:"host" doc:"Scan the server itself: system packages and the running Linux kernel, critical and high only. Findings only notify"`
	OSV            bool     `json:"osv" doc:"Query api.osv.dev with names and versions of runtime application packages (purl)"`
	OSVExclude     []string `json:"osv_exclude" maxItems:"50" doc:"Package name globs never sent to OSV, e.g. @company/* or vendor/internal-*"`
	KEV            bool     `json:"kev" doc:"Download the CISA KEV catalog (a plain GET, nothing is sent)"`
	EPSS           bool     `json:"epss" doc:"Send the CVE ids found here to api.first.org for EPSS scores"`
	DBRepositories []string `json:"db_repositories" minItems:"1" maxItems:"5" doc:"OCI repositories of the Trivy database in order of priority, host/path:tag; credentials come from saved registries"`
	Disabled       bool     `json:"disabled,omitempty" doc:"The scanner is off: no scans, downloads or image checks, notifications and pending actions close, quarantines and stops stay in force. Findings of the last scan stay readable"`
}

const (
	noEngineNote = "no vulnerability engine is chosen on this server, so nothing has been scanned and zero counts do not mean it is clean; " +
		"the owner picks trivy or osv as engine in the vulnerability sources settings (PUT /vulns/sources)"
	disabledNote = "the vulnerability scanner is turned off on this server: nothing new is scanned, counts are from its last scan; " +
		"it is turned on in the vulnerability sources settings (PUT /vulns/sources, disabled false)"
	noScanNote = "no scan has finished on this server yet, so zero counts do not mean it is clean"
	staleNote  = "the sources changed after the last full scan: findings of dropped sources are gone and the new ones come with the next full scan"
	failedNote = "the last scan did not finish: "
)

func (src VulnSources) coverage(st scanState) (state, note string) {
	switch {
	case src.Engine == "":
		return "unset", noEngineNote
	case src.Disabled:
		return "disabled", disabledNote
	}
	var parts []string
	switch {
	case st.LastScan == nil:
		parts = append(parts, noScanNote)
	case st.StaleSince != nil:
		parts = append(parts, staleNote)
	}
	if st.LastError != "" {
		parts = append(parts, failedNote+textx.Clip(st.LastError, 160))
	}
	return "ready", strings.Join(parts, "; ")
}

func (s *Service) Coverage(ctx context.Context) (state, note string, err error) {
	src, err := s.Sources(ctx)
	if err != nil {
		return "", "", err
	}
	st, err := s.state(ctx)
	if err != nil {
		return "", "", err
	}
	state, note = src.coverage(st)
	return state, note, nil
}

func (src VulnSources) active() bool {
	return src.Engine != "" && !src.Disabled
}

type VulnSourceCheck struct {
	At    *time.Time `json:"at,omitempty"`
	Error string     `json:"error,omitempty"`
	Info  string     `json:"info,omitempty" doc:"Repository of the last database check or the number of packages sent to OSV"`
}

type VulnSourcesView struct {
	VulnSources
	DBCheck  VulnSourceCheck `json:"db_check"`
	OSVCheck VulnSourceCheck `json:"osv_check"`
	KEVCheck VulnSourceCheck `json:"kev_check"`
	Setup    VulnSetup       `json:"setup"`
}

type VulnEngineNeeds struct {
	Engine   string `json:"engine" enum:"trivy,osv"`
	Download int64  `json:"download_bytes" doc:"Downloaded on first use"`
	Disk     int64  `json:"disk_bytes" doc:"Kept on disk, peak during the first download"`
	Memory   int64  `json:"memory_bytes" doc:"Peak memory while a scan runs, nothing stays in memory between scans"`
}

type VulnSetup struct {
	FreeDisk int64             `json:"free_disk_bytes" doc:"Free space on the data disk, 0 if unknown"`
	Memory   int64             `json:"memory_bytes" doc:"Memory of the server, 0 if unknown"`
	Engines  []VulnEngineNeeds `json:"engines"`
}

func DefaultSources() VulnSources {
	return VulnSources{CheckMinutes: 60, FullHours: 24, OSV: true, KEV: true, EPSS: true, OSVExclude: []string{}, DBRepositories: slices.Clone(DefaultDBRepositories)}
}

func (s *Service) Sources(ctx context.Context) (VulnSources, error) {
	set, err := s.storedSources(ctx)
	if err == nil && set.Engine == "" {
		if _, err := (&trivy{cache: s.dir("cache")}).dbMeta(); err == nil {
			set.Engine = EngineTrivy
		}
	}
	return set, err
}

func (s *Service) storedSources(ctx context.Context) (VulnSources, error) {
	set := DefaultSources()
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, sourcesKey, &set); errors.Is(err, store.ErrDamaged) {
		set = DefaultSources()
	} else if err != nil {
		return set, err
	}
	if !slices.Contains(checkIntervals, set.CheckMinutes) {
		set.CheckMinutes = 60
	}
	if set.FullHours < 12 || set.FullHours > 168 {
		set.FullHours = 24
	}
	if len(set.DBRepositories) == 0 {
		set.DBRepositories = slices.Clone(DefaultDBRepositories)
	}
	if set.OSVExclude == nil {
		set.OSVExclude = []string{}
	}
	return set, nil
}

func (s *Service) SourcesView(ctx context.Context) (VulnSourcesView, error) {
	set, err := s.Sources(ctx)
	if err != nil {
		return VulnSourcesView{}, err
	}
	st, err := s.state(ctx)
	if err != nil {
		return VulnSourcesView{}, err
	}
	v := VulnSourcesView{VulnSources: set, DBCheck: st.DBCheck, OSVCheck: st.OSVCheck, Setup: s.setup()}
	if m, err := s.kevMeta(); err == nil && !m.CheckedAt.IsZero() {
		at := m.CheckedAt.UTC()
		v.KEVCheck = VulnSourceCheck{At: &at, Error: m.Error}
	}
	return v, nil
}

func (s *Service) setup() VulnSetup {
	return VulnSetup{FreeDisk: hostres.FreeBytes(s.d.Data), Memory: hostres.ReadMemory().Total, Engines: []VulnEngineNeeds{
		{Engine: EngineTrivy, Download: trivyDownloadBytes + trivyDBPackedBytes, Disk: trivyBinaryBytes + trivyDBBytes + trivyDBPackedBytes, Memory: trivyMemoryBytes},
		{Engine: EngineOSV, Download: trivyDownloadBytes, Disk: trivyBinaryBytes, Memory: listMemoryBytes},
	}}
}

func (s *Service) SaveSources(ctx context.Context, in VulnSources) (VulnSources, error) {
	if in.Engine == "" {
		cur, err := s.Sources(ctx)
		if err != nil {
			return in, err
		}
		in.Engine = cur.Engine
	}
	if in.Engine != "" && in.Engine != EngineTrivy && in.Engine != EngineOSV {
		return in, invalid("engine", "must be trivy or osv")
	}
	if in.Engine == EngineOSV {
		in.OSV, in.Host = true, false
	}
	if !slices.Contains(checkIntervals, in.CheckMinutes) {
		return in, invalid("check_minutes", "must be 15, 60, 360 or 1440")
	}
	if in.FullHours < 12 || in.FullHours > 168 {
		return in, invalid("full_hours", "must be between 12 and 168")
	}
	ex := []string{}
	for _, g := range in.OSVExclude {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if len(g) > 200 {
			return in, invalid("osv_exclude", "a glob is longer than 200 characters")
		}
		if _, err := path.Match(g, ""); err != nil {
			return in, invalid("osv_exclude", fmt.Sprintf("%q is not a valid glob", g))
		}
		if !slices.Contains(ex, g) {
			ex = append(ex, g)
		}
	}
	if len(ex) > 50 {
		return in, invalid("osv_exclude", "at most 50 globs")
	}
	in.OSVExclude = ex
	repos := []string{}
	for _, r := range in.DBRepositories {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !repoRe().MatchString(r) {
			return in, invalid("db_repositories", fmt.Sprintf("%q is not host/path:tag, e.g. ghcr.io/aquasecurity/trivy-db:2", r))
		}
		if !slices.Contains(repos, r) {
			repos = append(repos, r)
		}
	}
	if len(repos) == 0 || len(repos) > 5 {
		return in, invalid("db_repositories", "list 1 to 5 repositories")
	}
	in.DBRepositories = repos
	s.srcMu.Lock()
	old, err := s.Sources(ctx)
	if err == nil {
		err = store.SaveJSON(ctx, s.d.Store.Q, sourcesKey, in)
	}
	if err == nil && findingsChange(old, in) {
		at := s.d.Now()
		err = s.editState(ctx, func(st *scanState) { st.StaleSince = &at })
	}
	s.srcMu.Unlock()
	if err != nil {
		return in, err
	}
	s.mu.Lock()
	s.every = time.Duration(in.CheckMinutes) * time.Minute
	s.mu.Unlock()
	if s.d.Reschedule != nil {
		s.d.Reschedule(taskKey)
	}
	s.dirty.Store(true)
	err = s.settle(context.WithoutCancel(ctx))
	s.changed("updateVulnSources", "")
	return in, err
}

func findingsChange(old, cur VulnSources) bool {
	return old.Engine != cur.Engine || old.OSV != cur.OSV || old.Host != cur.Host || old.KEV != cur.KEV || old.EPSS != cur.EPSS ||
		!slices.Equal(old.OSVExclude, cur.OSVExclude)
}

func (s *Service) interval() time.Duration {
	s.mu.Lock()
	d := s.every
	s.mu.Unlock()
	if d > 0 {
		return d
	}
	set, err := s.Sources(context.Background())
	if err != nil {
		return scanEvery
	}
	d = time.Duration(set.CheckMinutes) * time.Minute
	s.mu.Lock()
	s.every = d
	s.mu.Unlock()
	return d
}

func osvExcluded(name string, globs []string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

type dbRepo struct {
	host, name, tag string
}

func parseRepo(r string) (dbRepo, bool) {
	m := repoRe().FindStringSubmatch(r)
	if m == nil {
		return dbRepo{}, false
	}
	return dbRepo{host: m[1], name: m[4], tag: m[len(m)-1]}, true
}

func (s *Service) login(ctx context.Context, host string) (string, string, bool) {
	if s.d.RegistryAuth == nil {
		return "", "", false
	}
	return s.d.RegistryAuth(ctx, host)
}

func (s *Service) repoDigest(ctx context.Context, repo string) (string, bool, error) {
	r, ok := parseRepo(repo)
	if !ok {
		return "", false, fmt.Errorf("%s: invalid repository", repo)
	}
	base := s.d.RegistryURL
	if base == nil {
		base = func(host string) string { return "https://" + host }
	}
	manifest := base(r.host) + "/v2/" + r.name + "/manifests/" + r.tag
	head := func(token string) (int, http.Header, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, manifest, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := s.d.HTTP.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, resp.Header, nil
	}
	code, hdr, err := head("")
	if err != nil {
		return "", false, err
	}
	authed := false
	if code == http.StatusUnauthorized {
		challenge := hdr.Get("WWW-Authenticate")
		token, terr := s.registryToken(ctx, r, challenge, false)
		if terr == nil {
			if code, hdr, err = head(token); err != nil {
				return "", false, err
			}
		}
		if terr != nil || code == http.StatusUnauthorized || code == http.StatusForbidden {
			if _, _, ok := s.login(ctx, r.host); !ok {
				if terr != nil {
					return "", false, terr
				}
				return "", false, fmt.Errorf("%s: HTTP %d", repo, code)
			}
			token, err := s.registryToken(ctx, r, challenge, true)
			if err != nil {
				return "", false, err
			}
			if code, hdr, err = head(token); err != nil {
				return "", false, err
			}
			authed = true
		}
	}
	if code != http.StatusOK {
		return "", authed, fmt.Errorf("%s: HTTP %d", repo, code)
	}
	d := hdr.Get("Docker-Content-Digest")
	if !strings.HasPrefix(d, "sha256:") {
		return "", authed, fmt.Errorf("%s: no digest", repo)
	}
	return d, authed, nil
}

func (s *Service) registryToken(ctx context.Context, r dbRepo, challenge string, login bool) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("%s: unsupported auth %q", r.host, scheme)
	}
	p := map[string]string{}
	for part := range strings.SplitSeq(params, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok {
			p[strings.ToLower(k)] = strings.Trim(v, `"`)
		}
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" && s.d.RegistryURL == nil {
		return "", fmt.Errorf("%s: invalid auth realm", r.host)
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	q.Set("scope", "repository:"+r.name+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if login {
		user, pass, ok := s.login(ctx, r.host)
		if !ok || realm.Hostname() != hostOnly(r.host) {
			return "", fmt.Errorf("%s: no saved login for this registry", r.host)
		}
		req.SetBasicAuth(user, pass)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := s.getJSON(req, 1<<20, &tok); err != nil {
		return "", err
	}
	if tok.Token == "" {
		tok.Token = tok.AccessToken
	}
	if tok.Token == "" {
		return "", fmt.Errorf("%s: empty token", r.host)
	}
	return tok.Token, nil
}

func hostOnly(host string) string {
	h, _, ok := strings.Cut(host, ":")
	if ok {
		return h
	}
	return host
}

func (s *Service) dbDigest(ctx context.Context, repos []string) (string, string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var errs []error
	for _, r := range repos {
		d, authed, err := s.repoDigest(ctx, r)
		if err == nil {
			return r, d, authed, nil
		}
		errs = append(errs, err)
	}
	return "", "", false, errors.Join(errs...)
}
