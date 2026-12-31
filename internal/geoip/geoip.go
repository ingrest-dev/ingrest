package geoip

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	JobUpdate       = "geoip.update"
	JobInstall      = "geoip.install"
	settingsKey     = "geoip.settings"
	stateKey        = "geoip.state"
	sealContext     = "geoip:license"
	checkInterval   = 24 * time.Hour
	retryAfter      = 24 * time.Hour
	maxDownload     = 512 << 20
	checkRecords    = 10000
	fileMode        = 0o644
	ProviderFree    = "iplocation"
	ProviderMaxMind = "maxmind"
	ProviderCustom  = "custom"
	ProviderOff     = "off"
)

var (
	ErrInvalid  = errors.New("invalid GeoIP settings")
	ErrDisabled = errors.New("GeoIP updates are disabled")
	ErrNotOwn   = errors.New("choose your own files as the GeoIP source first")

	accountRe = regexp.MustCompile(`^[0-9]{1,12}$`)
	isoRe     = regexp.MustCompile(`^[A-Z]{2}$`)
	keyRe     = regexp.MustCompile(`^[A-Za-z0-9_]{6,128}$`)
)

type Edition struct {
	Name    string
	File    string
	Free    string
	MaxMind string
}

var Editions = []Edition{
	{Name: "country", File: "country.mmdb", Free: "user-country", MaxMind: "GeoLite2-Country"},
	{Name: "asn", File: "asn.mmdb", Free: "origin-asn", MaxMind: "GeoLite2-ASN"},
}

var maxAge = map[string]time.Duration{ProviderFree: 20 * time.Hour, ProviderMaxMind: 3 * 24 * time.Hour}

type Settings struct {
	Provider   string `json:"provider"`
	AccountID  string `json:"account_id,omitempty"`
	LicenseKey []byte `json:"license_key,omitempty"`
	AutoUpdate bool   `json:"auto_update"`
}

type SettingsInput struct {
	Provider   string
	AccountID  string
	LicenseKey *string
	AutoUpdate bool
}

type state struct {
	LastAttempt time.Time `json:"last_attempt"`
	LastError   string    `json:"last_error,omitempty"`
	Installed   string    `json:"installed,omitempty"`
}

type GeoIPDatabase struct {
	Name      string     `json:"name" enum:"country,asn"`
	Present   bool       `json:"present"`
	Type      string     `json:"type,omitempty" doc:"database_type from the file metadata"`
	BuiltAt   *time.Time `json:"built_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty" doc:"When the file was installed"`
	Size      int64      `json:"size"`
}

type GeoIPStatus struct {
	Provider      string          `json:"provider" enum:"iplocation,maxmind,custom,off"`
	AccountID     string          `json:"account_id"`
	HasLicenseKey bool            `json:"has_license_key"`
	AutoUpdate    bool            `json:"auto_update"`
	Databases     []GeoIPDatabase `json:"databases"`
	LastAttempt   *time.Time      `json:"last_attempt,omitempty"`
	LastError     string          `json:"last_error,omitempty"`
	UploadDir     string          `json:"upload_dir,omitempty" doc:"Folder for uploaded files, present when the source is your own files"`
}

type Info struct {
	Country string `json:"country,omitempty"`
	ASN     uint32 `json:"asn,omitempty"`
	Org     string `json:"org,omitempty"`
}

type readers struct {
	country     *maxminddb.Reader
	asn         *maxminddb.Reader
	countryNets netCache[string]
	asnNets     netCache[uint32]
}

type netCache[K comparable] struct {
	mu    sync.Mutex
	lists map[K][]netip.Prefix
}

func (c *netCache[K]) get(db *maxminddb.Reader, keys []K, key func(maxminddb.Result) (K, error)) (map[K][]netip.Prefix, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := map[K][]netip.Prefix{}
	for _, k := range keys {
		if _, ok := c.lists[k]; !ok {
			found[k] = nil
		}
	}
	if len(found) > 0 {
		for res := range db.Networks(maxminddb.SkipEmptyValues()) {
			k, err := key(res)
			if err != nil {
				return nil, err
			}
			if list, ok := found[k]; ok {
				p := res.Prefix()
				if p.Addr().Is4In6() {
					p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
				}
				found[k] = append(list, p)
			}
		}
		if c.lists == nil {
			c.lists = map[K][]netip.Prefix{}
		}
		maps.Copy(c.lists, found)
	}
	out := map[K][]netip.Prefix{}
	for _, k := range keys {
		if list := c.lists[k]; len(list) > 0 {
			out[k] = slices.Clone(list)
		}
	}
	return out, nil
}

type Service struct {
	st       *store.Store
	box      *secrets.Box
	runner   *jobs.Runner
	dir      string
	staging  string
	client   *http.Client
	freeURL  string
	mmURL    string
	now      func() time.Time
	mu       sync.Mutex
	current  atomic.Pointer[readers]
	onUpdate []func(ctx context.Context) error
}

func NewService(st *store.Store, box *secrets.Box, runner *jobs.Runner, dir string) *Service {
	s := &Service{
		st: st, box: box, runner: runner, dir: dir, staging: "/var/tmp/ingrest-geoip",
		client:  &http.Client{Timeout: 10 * time.Minute},
		freeURL: upstream.IPLocationDB,
		mmURL:   upstream.MaxMind,
		now:     func() time.Time { return time.Now().UTC() },
	}
	s.current.Store(&readers{})
	s.sweep()
	s.reload()
	runner.Register(jobs.Kind{Name: JobUpdate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, s.update(ctx, run)
	}})
	runner.Register(jobs.Kind{Name: JobInstall, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p installParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, s.install(ctx, run, p)
	}, Canceled: func(_ context.Context, j *jobs.Job) {
		var p installParams
		if json.Unmarshal(j.Params, &p) == nil {
			s.dropStaged(p.Path)
		}
	}})
	return s
}

func (s *Service) sweep() {
	for _, pattern := range []string{filepath.Join(s.dir, ".download-*"), filepath.Join(s.dir, ".install-*"), filepath.Join(s.staging, "*")} {
		names, _ := filepath.Glob(pattern)
		for _, name := range names {
			_ = os.Remove(name)
		}
	}
}

func (s *Service) OnUpdate(fn func(ctx context.Context) error) { s.onUpdate = append(s.onUpdate, fn) }

func (s *Service) Dir() string { return s.dir }

func (s *Service) Path(name string) string {
	for _, e := range Editions {
		if e.Name == name {
			return filepath.Join(s.dir, e.File)
		}
	}
	return ""
}

func (s *Service) Present(name string) bool {
	r := s.current.Load()
	if name == "asn" {
		return r.asn != nil
	}
	return r.country != nil
}

func (s *Service) reload() {
	next := &readers{}
	for _, e := range Editions {
		r, err := maxminddb.Open(filepath.Join(s.dir, e.File))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("open geoip database", "file", e.File, "err", err)
			}
			continue
		}
		if e.Name == "asn" {
			next.asn = r
		} else {
			next.country = r
		}
	}
	old := s.current.Swap(next)
	if old != nil {
		go func() {
			time.Sleep(time.Minute)
			for _, r := range []*maxminddb.Reader{old.country, old.asn} {
				if r != nil {
					_ = r.Close()
				}
			}
		}()
	}
}

func (s *Service) Lookup(ip netip.Addr) Info {
	var out Info
	if !ip.IsValid() {
		return out
	}
	ip = ip.Unmap()
	r := s.current.Load()
	if r.country != nil {
		var rec struct {
			Country struct {
				ISOCode string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		if err := r.country.Lookup(ip).Decode(&rec); err == nil {
			out.Country = rec.Country.ISOCode
		}
	}
	if r.asn != nil {
		var rec struct {
			Number uint32 `maxminddb:"autonomous_system_number"`
			Org    string `maxminddb:"autonomous_system_organization"`
		}
		if err := r.asn.Lookup(ip).Decode(&rec); err == nil {
			out.ASN, out.Org = rec.Number, rec.Org
		}
	}
	return out
}

func (s *Service) CountryNetworks(codes []string) (map[string][]netip.Prefix, error) {
	r := s.current.Load()
	if r.country == nil {
		return nil, errors.New("country database is not installed")
	}
	keys := make([]string, len(codes))
	for i, c := range codes {
		keys[i] = strings.ToUpper(c)
	}
	return r.countryNets.get(r.country, keys, func(res maxminddb.Result) (string, error) {
		var rec struct {
			Country struct {
				ISOCode string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		err := res.Decode(&rec)
		return rec.Country.ISOCode, err
	})
}

func (s *Service) ASNNetworks(numbers []uint32) (map[uint32][]netip.Prefix, error) {
	r := s.current.Load()
	if r.asn == nil {
		return nil, errors.New("ASN database is not installed")
	}
	return r.asnNets.get(r.asn, numbers, func(res maxminddb.Result) (uint32, error) {
		var rec struct {
			Number uint32 `maxminddb:"autonomous_system_number"`
		}
		err := res.Decode(&rec)
		return rec.Number, err
	})
}

func (s *Service) settings(ctx context.Context) (Settings, error) {
	out := Settings{Provider: ProviderFree, AutoUpdate: true}
	_, err := store.LoadJSON(ctx, s.st.Q, settingsKey, &out)
	return out, err
}

func (s *Service) loadState(ctx context.Context) state {
	var out state
	_, _ = store.LoadJSON(ctx, s.st.Q, stateKey, &out)
	return out
}

func (s *Service) saveState(ctx context.Context, st state) {
	if err := store.SaveJSON(ctx, s.st.Q, stateKey, st); err != nil {
		slog.Error("save geoip state", "err", err)
	}
}

func (s *Service) Status(ctx context.Context) (*GeoIPStatus, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	st := s.loadState(ctx)
	out := &GeoIPStatus{Provider: set.Provider, AccountID: set.AccountID, HasLicenseKey: len(set.LicenseKey) > 0, AutoUpdate: set.AutoUpdate, LastError: st.LastError}
	if !st.LastAttempt.IsZero() {
		out.LastAttempt = &st.LastAttempt
	}
	if set.Provider == ProviderCustom {
		if err := ownDir(s.staging); err != nil {
			return nil, err
		}
		out.UploadDir = s.staging
	}
	for _, e := range Editions {
		out.Databases = append(out.Databases, s.describe(e))
	}
	return out, nil
}

func (s *Service) describe(e Edition) GeoIPDatabase {
	d := GeoIPDatabase{Name: e.Name}
	path := filepath.Join(s.dir, e.File)
	fi, err := os.Stat(path)
	if err != nil {
		return d
	}
	mod := fi.ModTime().UTC()
	d.Present, d.Size, d.UpdatedAt = true, fi.Size(), &mod
	r, err := maxminddb.Open(path)
	if err != nil {
		return d
	}
	defer func() { _ = r.Close() }()
	built := r.Metadata.BuildTime().UTC()
	d.Type, d.BuiltAt = r.Metadata.DatabaseType, &built
	return d
}

func (s *Service) SaveSettings(ctx context.Context, in SettingsInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.settings(ctx)
	if err != nil {
		return err
	}
	next := Settings{Provider: in.Provider, AccountID: strings.TrimSpace(in.AccountID), LicenseKey: cur.LicenseKey, AutoUpdate: in.AutoUpdate}
	switch in.Provider {
	case ProviderFree, ProviderCustom, ProviderOff:
		next.AccountID, next.LicenseKey = "", nil
	case ProviderMaxMind:
		if !accountRe.MatchString(next.AccountID) {
			return &fielderr.Error{Field: "account_id", Msg: "numeric MaxMind account id is required", Err: ErrInvalid}
		}
		if cur.Provider != ProviderMaxMind {
			next.LicenseKey = nil
		}
		if in.LicenseKey != nil {
			key := strings.TrimSpace(*in.LicenseKey)
			if !keyRe.MatchString(key) {
				return &fielderr.Error{Field: "license_key", Msg: "invalid license key", Err: ErrInvalid}
			}
			if next.LicenseKey, err = s.box.Seal([]byte(key), sealContext); err != nil {
				return err
			}
		}
		if len(next.LicenseKey) == 0 {
			return &fielderr.Error{Field: "license_key", Msg: "license key is required", Err: ErrInvalid}
		}
	default:
		return &fielderr.Error{Field: "provider", Msg: "unknown provider", Err: ErrInvalid}
	}
	return store.SaveJSON(ctx, s.st.Q, settingsKey, next)
}

func (s *Service) Submit(ctx context.Context, actor string) (string, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	if !downloads(set.Provider) {
		return "", ErrDisabled
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobUpdate, Target: set.Provider, LockKey: "geoip", Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) update(ctx context.Context, run *jobs.Run) (err error) {
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	if !downloads(set.Provider) {
		return ErrDisabled
	}
	st := state{LastAttempt: s.now(), Installed: s.loadState(ctx).Installed}
	defer func() {
		if err != nil {
			st.LastError = err.Error()
		}
		s.saveState(context.WithoutCancel(ctx), st)
	}()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	for i, e := range Editions {
		run.Logf("downloading %s database from %s", e.Name, set.Provider)
		tmp, err := s.download(ctx, set, e)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		info, err := verify(tmp, e.Name)
		if err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		if err := os.Rename(tmp, filepath.Join(s.dir, e.File)); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		run.Logf("installed %s (%s, built %s)", e.File, info.DatabaseType, info.BuildTime().UTC().Format(time.DateOnly))
		run.Progress((i + 1) * 100 / len(Editions))
	}
	st.Installed = set.Provider
	s.reload()
	s.notify(ctx, run)
	return nil
}

func (s *Service) notify(ctx context.Context, run *jobs.Run) {
	for _, fn := range s.onUpdate {
		if err := fn(ctx); err != nil {
			run.Logf("warning: %v", err)
		}
	}
}

func downloads(provider string) bool {
	return provider == ProviderFree || provider == ProviderMaxMind
}

type installParams struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func (s *Service) Install(ctx context.Context, name, path, actor string) (string, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	if set.Provider != ProviderCustom {
		return "", ErrNotOwn
	}
	if s.Path(name) == "" {
		return "", &fielderr.Error{Field: "name", Msg: "unknown database", Err: ErrInvalid}
	}
	if !filepath.IsAbs(path) {
		return "", &fielderr.Error{Field: "path", Msg: "an absolute path is required", Err: ErrInvalid}
	}
	fi, err := os.Lstat(path)
	switch {
	case err != nil:
		return "", &fielderr.Error{Field: "path", Msg: "file not found", Err: ErrInvalid}
	case !fi.Mode().IsRegular():
		return "", &fielderr.Error{Field: "path", Msg: "not a regular file", Err: ErrInvalid}
	case fi.Size() > maxDownload:
		return "", &fielderr.Error{Field: "path", Msg: fmt.Sprintf("the file is larger than %d MB", maxDownload>>20), Err: ErrInvalid}
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobInstall, Target: name, LockKey: "geoip", Actor: actor, Params: installParams{Name: name, Path: path}})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) dropStaged(path string) {
	if filepath.Dir(path) == s.staging {
		_ = os.Remove(path)
	}
}

func (s *Service) install(ctx context.Context, run *jobs.Run, p installParams) error {
	defer s.dropStaged(p.Path)
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	if set.Provider != ProviderCustom {
		return ErrNotOwn
	}
	dst := s.Path(p.Name)
	if dst == "" {
		return fmt.Errorf("unknown database %q", p.Name)
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	tmp, err := copyIn(ctx, p.Path, s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	run.Logf("checking %s", filepath.Base(p.Path))
	info, err := verify(tmp, p.Name)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	run.Logf("installed %s (%s, built %s)", filepath.Base(dst), info.DatabaseType, info.BuildTime().UTC().Format(time.DateOnly))
	s.saveState(context.WithoutCancel(ctx), state{LastAttempt: s.now(), Installed: ProviderCustom})
	s.reload()
	s.notify(context.WithoutCancel(ctx), run)
	return nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

func copyIn(ctx context.Context, path, dir string) (string, error) {
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	f, err := os.CreateTemp(dir, ".install-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, io.LimitReader(readerFunc(func(b []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return src.Read(b)
	}), maxDownload+1))
	if err == nil {
		err = f.Chmod(fileMode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func (s *Service) download(ctx context.Context, set Settings, e Edition) (string, error) {
	if set.Provider == ProviderFree {
		return s.fetch(ctx, fmt.Sprintf("%s/%s.mmdb", s.freeURL, e.Free), "", "")
	}
	key, err := s.box.Open(set.LicenseKey, sealContext)
	if err != nil {
		return "", err
	}
	return s.fetch(ctx, fmt.Sprintf("%s/%s/download?suffix=tar.gz", s.mmURL, e.MaxMind), set.AccountID, string(key))
}

type statusError struct {
	code int
	url  string
}

func (e *statusError) Error() string {
	if e.code == http.StatusUnauthorized {
		return "download refused: check the account id and license key"
	}
	return fmt.Sprintf("download %s: HTTP %d", e.url, e.code)
}

func (s *Service) fetch(ctx context.Context, url, user, pass string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &statusError{code: resp.StatusCode, url: strings.SplitN(url, "?", 2)[0]}
	}
	var src io.Reader = resp.Body
	if strings.Contains(url, "suffix=tar.gz") {
		gz, err := gzip.NewReader(io.LimitReader(resp.Body, maxDownload))
		if err != nil {
			return "", err
		}
		defer func() { _ = gz.Close() }()
		if src, err = mmdbFromTar(gz); err != nil {
			return "", err
		}
	}
	f, err := os.CreateTemp(s.dir, ".download-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, io.LimitReader(src, maxDownload))
	if err == nil {
		err = f.Chmod(fileMode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func mmdbFromTar(r io.Reader) (io.Reader, error) {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("no .mmdb file in the archive")
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && strings.HasSuffix(h.Name, ".mmdb") {
			return tr, nil
		}
	}
}

func verify(path, edition string) (maxminddb.Metadata, error) {
	r, err := maxminddb.Open(path)
	if err != nil {
		return maxminddb.Metadata{}, fmt.Errorf("not a MaxMind DB file: %w", err)
	}
	defer func() { _ = r.Close() }()
	if err := r.Verify(); err != nil {
		return r.Metadata, fmt.Errorf("the file is damaged: %w", err)
	}
	return r.Metadata, checkRecordsOf(r, edition)
}

func checkRecordsOf(r *maxminddb.Reader, edition string) error {
	field := "country.iso_code"
	if edition == "asn" {
		field = "autonomous_system_number"
	}
	seen, usable := 0, 0
	for res := range r.Networks(maxminddb.SkipEmptyValues()) {
		if seen++; seen > checkRecords {
			break
		}
		var ok bool
		var err error
		if edition == "asn" {
			var rec struct {
				Number uint32 `maxminddb:"autonomous_system_number"`
			}
			err = res.Decode(&rec)
			ok = rec.Number != 0
		} else {
			var rec struct {
				Country struct {
					ISOCode string `maxminddb:"iso_code"`
				} `maxminddb:"country"`
			}
			err = res.Decode(&rec)
			if code := rec.Country.ISOCode; err == nil && code != "" && !isoRe.MatchString(code) {
				return fmt.Errorf("%s holds %q, two capital letters are required", field, code)
			}
			ok = rec.Country.ISOCode != ""
		}
		if err != nil {
			return fmt.Errorf("unsupported layout: %s is required", field)
		}
		if ok {
			usable++
		}
	}
	if usable == 0 {
		return fmt.Errorf("unsupported layout: no record has %s", field)
	}
	return nil
}

func (s *Service) due(ctx context.Context) bool {
	set, err := s.settings(ctx)
	if err != nil || !downloads(set.Provider) || !set.AutoUpdate {
		return false
	}
	st := s.loadState(ctx)
	if st.LastError != "" && s.now().Sub(st.LastAttempt) < retryAfter {
		return false
	}
	if st.Installed != "" && st.Installed != set.Provider {
		return s.now().Sub(st.LastAttempt) > time.Hour
	}
	limit := maxAge[set.Provider]
	for _, e := range Editions {
		fi, err := os.Stat(filepath.Join(s.dir, e.File))
		if err != nil || s.now().Sub(fi.ModTime()) > limit {
			return s.now().Sub(st.LastAttempt) > time.Hour
		}
	}
	return false
}

func (s *Service) Task() systasks.Task {
	return systasks.Task{Key: "geoip.update", Every: checkInterval, Pausable: true, Run: func(ctx context.Context, manual bool) error {
		if !manual && !s.due(ctx) {
			return nil
		}
		_, err := s.Submit(ctx, "system")
		return err
	}, WorkAt: s.nextDownload}
}

func (s *Service) oldestEdition() (time.Time, bool) {
	var oldest time.Time
	for _, e := range Editions {
		fi, err := os.Stat(filepath.Join(s.dir, e.File))
		if err != nil {
			return time.Time{}, false
		}
		if oldest.IsZero() || fi.ModTime().Before(oldest) {
			oldest = fi.ModTime()
		}
	}
	return oldest, true
}

func (s *Service) nextDownload(ctx context.Context) *time.Time {
	set, err := s.settings(ctx)
	if err != nil || !downloads(set.Provider) || !set.AutoUpdate {
		return nil
	}
	st := s.loadState(ctx)
	at := s.now()
	if st.Installed == "" || st.Installed == set.Provider {
		if oldest, ok := s.oldestEdition(); ok {
			at = oldest.Add(maxAge[set.Provider])
		}
	}
	gate := st.LastAttempt.Add(time.Hour)
	if st.LastError != "" {
		gate = st.LastAttempt.Add(retryAfter)
	}
	if gate.After(at) {
		at = gate
	}
	return &at
}

func ownDir(dir string) error {
	ok := func() bool {
		fi, err := os.Lstat(dir)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			return false
		}
		st, isSys := fi.Sys().(*syscall.Stat_t)
		return isSys && int(st.Uid) == os.Getuid()
	}
	if ok() {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if !ok() {
		return fmt.Errorf("%s is not a private folder of the panel", dir)
	}
	return nil
}
