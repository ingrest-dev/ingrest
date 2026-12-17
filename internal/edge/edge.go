package edge

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

const (
	ConfFile      = "edge.conf"
	ContainerName = "ingrest-edge"
	NginxBinary   = "/usr/local/nginx/sbin/nginx"
	prevName      = "ingrest-edge-prev"
	RoleEdge      = "edge"
	roleTest      = "edge-test"

	LabelSystem = "dev.ingrest.system"
	LabelRole   = "dev.ingrest.role"
	LabelSpec   = "dev.ingrest.spec"
	LabelImage  = "dev.ingrest.image"
	LabelArmor  = "dev.ingrest.apparmor"

	settingsKey   = "edge.settings"
	stateKey      = "edge.state"
	healthTimeout = 30 * time.Second

	stopTimeout = 10 * time.Second
)

var (
	ErrNotDeployed = errors.New("web server is not deployed")
	ErrInvalid     = errors.New("invalid web server settings")
)

var Modules = map[string][]string{
	"brotli":      {"ngx_http_brotli_filter_module.so", "ngx_http_brotli_static_module.so"},
	"zstd":        {"ngx_http_zstd_filter_module.so", "ngx_http_zstd_static_module.so"},
	"geoip2":      {"ngx_http_geoip2_module.so"},
	"modsecurity": {"ngx_http_modsecurity_module.so"},
}

var DefaultModules = []string{"brotli", "zstd", "geoip2"}

//go:embed edge.conf.tmpl
var confTemplate string

var confTmpl = template.Must(template.New(ConfFile).Funcs(template.FuncMap{"stubServe": StubServe}).Parse(confTemplate))

//go:embed mime.types
var mimeTypes string

//go:embed lua
var luaFS embed.FS

type Settings struct {
	Runtime    engine.Kind                    `json:"runtime"`
	Modules    []string                       `json:"modules"`
	Resolver   []string                       `json:"resolver,omitempty"`
	Tuning     EdgeTuning                     `json:"tuning"`
	StubPages  map[string]map[string]EdgeStub `json:"stub_pages,omitempty"`
	CacheZones []EdgeCacheZone                `json:"cache_zones,omitempty"`
	Hidden     EdgeHidden                     `json:"hidden,omitzero"`
	Symlinks   string                         `json:"symlinks,omitempty"`
	Kernel     EdgeKernelSettings             `json:"kernel,omitzero"`
}

type State struct {
	Runtime    engine.Kind `json:"runtime"`
	Image      string      `json:"image"`
	PrevImage  string      `json:"prev_image,omitempty"`
	DeployedAt time.Time   `json:"deployed_at"`
}

type Paths struct {
	Edge      string
	Conf      string
	Certs     string
	ACME      string
	Sites     string
	GeoIP     string
	Logs      string
	Cache     string
	Run       string
	Upstreams string
	Listen    string
	Panel     string
	APISocket string
}

func (st *State) Built() bool { return strings.HasPrefix(st.Image, builtRepo+":") }

func (p Paths) APIDir() string { return filepath.Dir(p.APISocket) }

func (p Paths) StreamSocket() string { return filepath.Join(p.APIDir(), "stream.sock") }

func (p Paths) BansDir() string {
	if p.Run == "" {
		return ""
	}
	return filepath.Join(p.Run, "bans")
}

func (p Paths) BansFile() string { return filepath.Join(p.BansDir(), "bans.json") }

func (p Paths) DetachedBin() string { return filepath.Join(p.Edge, "bin") }

func (p Paths) DetachedReadme() string { return filepath.Join(p.Edge, "README.txt") }

func PathsFor(cfg *config.Config) Paths {
	run := filepath.Join(filepath.Dir(cfg.Paths.Run), "ingrest-edge")
	return Paths{
		Edge:      cfg.Paths.Edge,
		Conf:      filepath.Join(cfg.Paths.Edge, "conf"),
		Certs:     filepath.Join(cfg.Paths.Edge, "certs"),
		ACME:      filepath.Join(cfg.Paths.Edge, "acme"),
		Sites:     cfg.Paths.Sites,
		GeoIP:     filepath.Join(cfg.Paths.Edge, "geoip"),
		Logs:      filepath.Join(cfg.Paths.Edge, "logs"),
		Cache:     filepath.Join(cfg.Paths.Edge, "cache"),
		Run:       run,
		Upstreams: filepath.Join(cfg.Paths.Run, "upstreams"),
		Listen:    filepath.Join(run, "listen"),
		Panel:     filepath.Join(run, "panel"),
		APISocket: filepath.Join(run, "api", "api.sock"),
	}
}

type Dir struct {
	Path  string
	Mode  os.FileMode
	Group string
	Owned bool
}

func (p Paths) RuntimeDirs() []Dir {
	return []Dir{
		{Path: p.Run, Mode: 0o755},
		{Path: filepath.Dir(p.APISocket), Mode: 0o700, Owned: true},
		{Path: p.Upstreams, Mode: 0o755, Owned: true},
		{Path: p.Listen, Mode: 0o750, Group: WorkerUser, Owned: true},
		{Path: p.Panel, Mode: 0o750, Group: WorkerUser, Owned: true},
		{Path: p.BansDir(), Mode: 0o750, Group: WorkerUser, Owned: true},
	}
}

func ensureDirs(dirs []Dir, gid int) error {
	for _, d := range dirs {
		if d.Path == "" {
			continue
		}
		if d.Owned {
			if err := ensureOwnedDir(d, gid); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(d.Path, d.Mode); err != nil {
			return err
		}
		if err := os.Chmod(d.Path, d.Mode); err != nil {
			return err
		}
		if d.Group == "" || os.Geteuid() != 0 {
			continue
		}
		if err := os.Lchown(d.Path, 0, gid); err != nil {
			return err
		}
	}
	return nil
}

func ensureOwnedDir(d Dir, gid int) error {
	parent := filepath.Dir(d.Path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if d.Group == "" || os.Geteuid() != 0 {
		gid = -1
	}
	return fsutil.EnsureDirIn(root, filepath.Base(d.Path), d.Mode, gid)
}

type Runtimes interface {
	Runtime(ctx context.Context, kind engine.Kind) (engine.Runtime, error)
}

type Manager struct {
	paths    Paths
	st       *store.Store
	runtimes Runtimes
	host     Host
	mu       sync.Mutex
	imageMu  sync.Mutex
	checkMu  chan struct{}
	api      *http.Client
	timeout  time.Duration
	source   Source

	workerOnce sync.Once
	workerIDs  *worker
	binary     string
	drift      *drift.Board
	channel    ImageChannel
	needProxy  func(context.Context) (bool, error)
	history    updlog.Recorder
	armor      Armor
	aa         armorState
	den        *denials
	unhealthy  int
	healthRun  string
}

func NewManager(paths Paths, st *store.Store, runtimes Runtimes, host Host) *Manager {
	m := &Manager{
		paths:    paths,
		st:       st,
		runtimes: runtimes,
		host:     host,
		checkMu:  make(chan struct{}, 1),
		timeout:  healthTimeout,
		den:      newDenials(paths.Sites),
		binary:   executable(),
		api: &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", paths.APISocket)
			}},
		},
	}
	m.den.profile = func() []byte {
		if m.armor == nil {
			return nil
		}
		return m.armor.Saved()
	}
	return m
}

func executable() string {
	bin, err := os.Executable()
	if err != nil {
		return ""
	}
	if bin, err = filepath.EvalSymlinks(bin); err != nil {
		return ""
	}
	return bin
}

func (m *Manager) Paths() Paths { return m.paths }

func (m *Manager) HostIPv6() bool { return m.host.IPv6() }

func (m *Manager) IPv6(s Settings) bool {
	switch s.tuning().IPv6 {
	case IPv6On:
		return true
	case IPv6Off:
		return false
	}
	return m.host.IPv6()
}

func (s *Settings) Validate() error {
	if s.Runtime != "" && s.Runtime != engine.Docker {
		return fmt.Errorf("%w: runtime must be docker", ErrInvalid)
	}
	for _, mod := range s.Modules {
		if _, ok := Modules[mod]; !ok {
			return fmt.Errorf("%w: unknown module %q", ErrInvalid, mod)
		}
	}
	for code, pages := range s.StubPages {
		for _, st := range pages {
			if err := st.Validate(code); err != nil {
				return err
			}
		}
	}
	if err := validCacheZones(s.CacheZones); err != nil {
		return err
	}
	if err := s.Hidden.Validate(); err != nil {
		return err
	}
	if err := ValidSymlinks(s.Symlinks); err != nil {
		return err
	}
	return s.tuning().Validate()
}

type pendingSettings struct{}

func (m *Manager) Settings(ctx context.Context) (Settings, error) {
	if p, ok := ctx.Value(pendingSettings{}).(Settings); ok {
		p.Modules = slices.Clone(p.Modules)
		return p, nil
	}
	s := Settings{Modules: slices.Clone(DefaultModules), Tuning: DefaultTuning()}
	err := m.load(ctx, settingsKey, &s)
	if a, ok := ctx.Value(adoptedSettings{}).(Settings); ok {
		s = overlayAdopted(s, a)
	}
	s.Modules = slices.DeleteFunc(s.Modules, func(mod string) bool { _, ok := Modules[mod]; return !ok })
	return s, err
}

func (m *Manager) SaveSettings(ctx context.Context, s Settings) error {
	return saveSettings(ctx, m.st.Q, s)
}

func saveSettings(ctx context.Context, q *db.Queries, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	s.normalize()
	return saveTo(ctx, q, settingsKey, s)
}

func (s *Settings) normalize() {
	slices.Sort(s.Modules)
	s.Modules = slices.Compact(s.Modules)
}

func (m *Manager) UpdateSettings(ctx context.Context, mutate func(*Settings), meta Meta) (before, after Settings, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if before, err = m.Settings(ctx); err != nil {
		return before, before, err
	}
	s := before
	s.Modules = slices.Clone(before.Modules)
	mutate(&s)
	if err := s.Validate(); err != nil {
		return before, before, err
	}
	s.normalize()
	save := func(ctx context.Context, q *db.Queries) error { return saveTo(ctx, q, settingsKey, s) }
	if slices.Equal(before.Modules, s.Modules) {
		return before, s, m.save(ctx, settingsKey, s)
	}
	if _, _, _, err := m.current(ctx); errors.Is(err, ErrNotDeployed) {
		return before, s, m.save(ctx, settingsKey, s)
	} else if err != nil {
		return before, before, err
	}
	ctx = strictEdit(context.WithValue(ctx, pendingSettings{}, s))
	b, snapshot, err := m.bundle(ctx)
	if err != nil {
		return before, before, err
	}
	meta.Snapshot = snapshot
	if _, err := m.applySettings(ctx, s, b, meta, save); err != nil {
		return before, before, err
	}
	return before, s, nil
}

func (m *Manager) State(ctx context.Context) (*State, error) {
	var st State
	if err := m.load(ctx, stateKey, &st); err != nil {
		return nil, err
	}
	if st.Image == "" {
		return nil, nil
	}
	return &st, nil
}

func (m *Manager) load(ctx context.Context, key string, v any) error {
	_, err := store.LoadJSON(ctx, m.st.Q, key, v)
	return err
}

func (m *Manager) save(ctx context.Context, key string, v any) error {
	return saveTo(ctx, m.st.Q, key, v)
}

func saveTo(ctx context.Context, q *db.Queries, key string, v any) error {
	return store.SaveJSON(ctx, q, key, v)
}

func (m *Manager) prepare() error {
	gid := m.WorkerGID()
	dirs := []Dir{
		{Path: m.paths.Conf, Mode: 0o755},
		{Path: filepath.Join(m.paths.Conf, versionsDir), Mode: 0o755},
		{Path: m.paths.Certs, Mode: 0o700},
		{Path: m.paths.ACME, Mode: 0o755},
		{Path: m.paths.Sites, Mode: 0o755},
		{Path: m.paths.GeoIP, Mode: 0o755},
		{Path: m.paths.Logs, Mode: 0o750},
		{Path: filepath.Join(m.paths.Logs, "sites"), Mode: 0o750},
		{Path: m.paths.Cache, Mode: 0o755},
		{Path: filepath.Join(m.paths.Cache, "tmp"), Mode: 0o755},
		{Path: filepath.Join(m.paths.Cache, "sites"), Mode: 0o755},
		{Path: filepath.Join(m.paths.Cache, "zones"), Mode: 0o755},
	}
	if err := ensureDirs(append(dirs, m.paths.RuntimeDirs()...), gid); err != nil {
		return err
	}
	if err := m.shareLogs(); err != nil {
		return err
	}
	if err := m.writeLua(); err != nil {
		return err
	}
	if err := writeIfChanged(m.paths.MimeTypes(), mimeTypes); err != nil {
		return err
	}
	return m.writeAccounts()
}

func (m *Manager) shareLogs() error {
	gid := m.worker().gid
	for _, d := range []string{m.paths.Logs, filepath.Join(m.paths.Logs, "sites")} {
		if err := os.Chown(d, -1, gid); err != nil && os.Geteuid() == 0 {
			return err
		}
	}
	return nil
}

var luaHash = func() string {
	h := sha256.New()
	_ = fs.WalkDir(luaFS, "lua", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := luaFS.ReadFile(name)
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(data))
		h.Write(data)
		return err
	})
	return hex.EncodeToString(h.Sum(nil))[:16]
}()

func (p Paths) LuaDir() string { return filepath.Join(p.Conf, "lua") }

func (p Paths) MimeTypes() string { return filepath.Join(p.Conf, "mime.types") }

func (m *Manager) writeLua() error {
	return fs.WalkDir(luaFS, "lua", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dst := filepath.Join(m.paths.LuaDir(), strings.TrimPrefix(name, "lua"))
		if d.IsDir() {
			return ensureDirs([]Dir{{Path: dst, Mode: 0o755}}, 0)
		}
		data, err := luaFS.ReadFile(name)
		if err != nil {
			return err
		}
		return writeIfChanged(dst, string(data))
	})
}

func (m *Manager) containerSpec(image string, t EdgeTuning, armored bool) engine.ContainerSpec {
	p := m.paths
	spec := engine.ContainerSpec{
		Name:  ContainerName,
		Image: image,
		Cmd:   []string{"nginx", "-e", "stderr", "-c", filepath.Join(p.Conf, currentLink, ConfFile), "-g", "daemon off;"},
		Labels: map[string]string{
			LabelSystem: "true",
			LabelRole:   RoleEdge,
		},
		HostNetwork: true,
		Mounts: []engine.Mount{
			{Source: p.Conf, Target: p.Conf, ReadOnly: true},
			{Source: p.Certs, Target: p.Certs, ReadOnly: true},
			{Source: p.ACME, Target: p.ACME, ReadOnly: true},
			{Source: p.Sites, Target: p.Sites, ReadOnly: true},
			{Source: p.GeoIP, Target: p.GeoIP, ReadOnly: true},
			{Source: p.Logs, Target: p.Logs},
			{Source: p.Cache, Target: p.Cache},
			{Source: p.Run, Target: p.Run},
			{Source: p.Upstreams, Target: p.Upstreams, ReadOnly: true},
			{Source: p.passwdFile(), Target: "/etc/passwd", ReadOnly: true},
			{Source: p.groupFile(), Target: "/etc/group", ReadOnly: true},
		},
		Tmpfs:           []string{"/tmp"},
		ReadOnlyRootfs:  true,
		RestartAlways:   true,
		NoNewPrivileges: true,
	}
	spec.CapDrop = []string{"ALL"}
	spec.CapAdd = edgeCaps(t.QUICBPF)
	if armored {
		spec.SecurityOpt = []string{"apparmor=" + ProfileName}
		spec.Labels[LabelArmor] = ProfileName
	}
	raw, _ := json.Marshal(spec)
	sum := sha256.Sum256(raw)
	spec.Labels[LabelSpec] = hex.EncodeToString(sum[:])[:16]
	return spec
}

func (m *Manager) liveSpec(ctx context.Context, image string) (engine.ContainerSpec, error) {
	s, err := m.Settings(ctx)
	return m.containerSpec(image, s.tuning(), m.armored(ctx, s)), err
}

func (m *Manager) testSpec(image string) engine.ContainerSpec {
	spec := m.containerSpec(image, EdgeTuning{}, false)
	spec.Name = ""
	spec.HostNetwork = false
	spec.RestartAlways = false
	spec.HealthCmd = nil
	spec.Labels = map[string]string{LabelSystem: "true", LabelRole: roleTest}
	spec.Cmd = nil
	return spec
}

func (m *Manager) runtime(ctx context.Context) (engine.Runtime, error) {
	return m.runtimes.Runtime(ctx, engine.Docker)
}

var errAPIMissing = errors.New("status 404")

func (m *Manager) apiRead(ctx context.Context, path string, limit int64) ([]byte, error) {
	return m.apiCall(ctx, http.MethodGet, path, limit)
}

func (m *Manager) apiCall(ctx context.Context, method, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://edge/"+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := m.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", path, errAPIMissing)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status %d", path, res.StatusCode)
	}
	return body, nil
}

func (m *Manager) Healthy(ctx context.Context) error {
	_, err := m.apiRead(ctx, "health", 4096)
	return err
}

func (m *Manager) waitHealthy(ctx context.Context) error {
	want := m.currentVersion()
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	var last error
	for {
		if last = m.Healthy(ctx); last == nil {
			if got, err := m.LoadedVersion(ctx); err == nil && got == want {
				return nil
			} else if err == nil {
				last = fmt.Errorf("configuration %s is loaded instead of %s", got, want)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("web server did not become healthy: %w", last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (m *Manager) SetDrift(b *drift.Board) { m.drift = b }

func (m *Manager) SetHistory(r updlog.Recorder) { m.history = r }

func (m *Manager) LoadedVersion(ctx context.Context) (string, error) {
	body, err := m.apiRead(ctx, "version", 256)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

func (m *Manager) discoveryRuntime(ctx context.Context) (engine.Runtime, error) {
	st, err := m.State(ctx)
	if err != nil {
		return nil, err
	}
	kind := engine.Kind("")
	if st != nil {
		kind = st.Runtime
	}
	return m.runtimes.Runtime(ctx, kind)
}

func (m *Manager) DiscoveryRuntime(ctx context.Context) (engine.Kind, error) {
	rt, err := m.discoveryRuntime(ctx)
	if err != nil {
		return "", err
	}
	return rt.Kind(), nil
}

func (m *Manager) discoverySocket(ctx context.Context) (string, error) {
	rt, err := m.discoveryRuntime(ctx)
	if err != nil {
		return "", err
	}
	return rt.Socket(), nil
}
