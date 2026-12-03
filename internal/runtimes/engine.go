package runtimes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	dockerDaemonFile = "/etc/docker/daemon.json"
	pendingKey       = "runtimes.docker_restart"
	socketKey        = "runtimes.socket"
	backupSuffix     = ".ingrest-bak"
	restartWait      = 60 * time.Second
	maxDaemonFile    = 1 << 20
)

var (
	ErrInvalid = errors.New("invalid input")
	logSizes   = []string{"10m", "20m", "50m", "100m", "500m"}
	reloadable = []string{"live-restore", "registry-mirrors"}
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type AddressPool struct {
	Base string `json:"base" maxLength:"64" example:"10.200.0.0/16"`
	Size int    `json:"size" minimum:"8" maximum:"128" example:"24"`
}

type EngineSettings struct {
	DNS             []string      `json:"dns" maxItems:"3" doc:"DNS servers for containers instead of the host resolvers"`
	RegistryMirrors []string      `json:"registry_mirrors" maxItems:"5" doc:"Pull-through mirrors for Docker Hub, as https URLs"`
	AddressPools    []AddressPool `json:"address_pools" maxItems:"8" doc:"Subnets new networks are carved from"`
	LogMaxSize      string        `json:"log_max_size,omitempty" enum:"10m,20m,50m,100m,500m," doc:"Default log size limit for containers created outside the panel"`
	LogMaxFile      int           `json:"log_max_file,omitempty" minimum:"0" maximum:"20" doc:"Docker: rotated log files kept per container"`
	LiveRestore     bool          `json:"live_restore,omitempty" doc:"Docker: keep containers running while the daemon restarts or upgrades"`
}

type EngineConfig struct {
	Kind            Kind           `json:"kind" enum:"docker"`
	Installed       bool           `json:"installed"`
	Settings        EngineSettings `json:"settings"`
	Files           []string       `json:"files" doc:"Files the panel writes"`
	Content         string         `json:"content,omitempty" doc:"Current daemon.json"`
	Extra           []string       `json:"extra" doc:"daemon.json keys the panel keeps as they are"`
	Error           string         `json:"error,omitempty" doc:"Why the current file cannot be read"`
	RestartRequired bool           `json:"restart_required,omitempty" doc:"Saved settings wait for a daemon restart"`
	Layout          EngineLayout   `json:"layout"`
}

type EngineLayout struct {
	Socket           string `json:"socket" doc:"Socket the panel talks to"`
	Source           string `json:"source" enum:"config,manual,detected,default" doc:"Where the socket comes from: pinned on the server, the panel setting, the running daemon, or the default paths"`
	Manual           string `json:"manual,omitempty" doc:"Socket set in the panel"`
	ConfigFile       string `json:"config_file" doc:"daemon.json the daemon reads"`
	DataRoot         string `json:"data_root,omitempty" doc:"Docker data directory"`
	ContainerdImages bool   `json:"containerd_images,omitempty" doc:"Images are kept by containerd, outside the data directory"`
}

type SocketUpdate struct {
	Socket string `json:"socket" maxLength:"256" doc:"Absolute path to the Docker socket; empty returns to automatic detection"`
}

type EngineUpdate struct {
	Settings EngineSettings `json:"settings"`
	Restart  bool           `json:"restart,omitempty" doc:"Docker: restart the daemon when a changed setting needs it; without live_restore running containers restart too"`
}

type EngineResult struct {
	Config    EngineConfig `json:"config"`
	Changed   []string     `json:"changed" doc:"Changed settings"`
	Reloaded  bool         `json:"reloaded,omitempty"`
	Restarted bool         `json:"restarted,omitempty"`
}

func (e *EngineSettings) normalize() error {
	e.DNS = trimAll(e.DNS)
	for i, v := range e.DNS {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return invalid(fmt.Sprintf("settings.dns[%d]", i), "%q is not an IP address", v)
		}
		e.DNS[i] = a.String()
	}
	e.DNS = slices.Compact(e.DNS)
	e.RegistryMirrors = trimAll(e.RegistryMirrors)
	for i, v := range e.RegistryMirrors {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.User != nil {
			return invalid(fmt.Sprintf("settings.registry_mirrors[%d]", i), "use an http(s) URL such as https://mirror.gcr.io")
		}
		e.RegistryMirrors[i] = strings.TrimSuffix(u.String(), "/")
	}
	var nets []netip.Prefix
	for i := range e.AddressPools {
		p := &e.AddressPools[i]
		field := fmt.Sprintf("settings.address_pools[%d]", i)
		pfx, err := netip.ParsePrefix(strings.TrimSpace(p.Base))
		if err != nil {
			return invalid(field+".base", "use a subnet such as 10.200.0.0/16")
		}
		pfx = pfx.Masked()
		maxSize := 30
		if pfx.Addr().Is6() {
			maxSize = 120
		}
		if p.Size < pfx.Bits() || p.Size > maxSize {
			return invalid(field+".size", "between /%d and /%d", pfx.Bits(), maxSize)
		}
		for _, n := range nets {
			if n.Overlaps(pfx) {
				return invalid(field+".base", "overlaps %s", n)
			}
		}
		nets = append(nets, pfx)
		p.Base = pfx.String()
	}
	if e.LogMaxSize != "" && !slices.Contains(logSizes, e.LogMaxSize) {
		return invalid("settings.log_max_size", "one of 10m, 20m, 50m, 100m, 500m")
	}
	if e.LogMaxFile < 0 || e.LogMaxFile > 20 {
		return invalid("settings.log_max_file", "0-20 files")
	}
	return nil
}

func trimAll(in []string) []string {
	out := []string{}
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func emptySettings() EngineSettings {
	return EngineSettings{DNS: []string{}, RegistryMirrors: []string{}, AddressPools: []AddressPool{}}
}

func (s *Service) EngineConfigs(ctx context.Context) ([]EngineConfig, error) {
	return []EngineConfig{s.dockerConfig(ctx)}, nil
}

func (s *Service) DaemonFile(ctx context.Context) string {
	if f := s.d.Layout(ctx).ConfigFile; f != "" {
		return f
	}
	return dockerDaemonFile
}

func ManualSocket(ctx context.Context, st *store.Store) string {
	if st == nil {
		return ""
	}
	v, err := st.Q.GetSetting(ctx, socketKey)
	if err != nil {
		return ""
	}
	return v
}

func (s *Service) SetSocket(ctx context.Context, path string) error {
	if path == "" {
		if err := s.d.Store.Q.DeleteSetting(ctx, socketKey); err != nil {
			return err
		}
		s.d.Refresh()
		return nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return invalid("socket", "use an absolute path")
	}
	if engine.SocketOwner(path) != 0 {
		return invalid("socket", "this is a rootless user socket; enable the user on the Users tab")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return invalid("socket", "%s does not exist", path)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return invalid("socket", "%s is not a socket", path)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rt, err := engine.Connect(cctx, path)
	if err != nil {
		return invalid("socket", "Docker does not answer on %s: %v", path, err)
	}
	_ = rt.Close()
	if err := s.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: socketKey, Value: path, UpdatedAt: store.Now()}); err != nil {
		return err
	}
	s.d.Refresh()
	return nil
}

func (s *Service) readDaemon(ctx context.Context) (map[string]json.RawMessage, []byte, error) {
	raw, err := os.ReadFile(s.path(s.DaemonFile(ctx)))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]json.RawMessage{}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > maxDaemonFile {
		return nil, raw, errors.New("daemon.json is larger than 1 MiB")
	}
	doc := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return doc, raw, nil
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, raw, fmt.Errorf("daemon.json is not valid JSON: %w", err)
	}
	return doc, raw, nil
}

func daemonSettings(doc map[string]json.RawMessage) EngineSettings {
	e := emptySettings()
	_ = json.Unmarshal(doc["dns"], &e.DNS)
	_ = json.Unmarshal(doc["registry-mirrors"], &e.RegistryMirrors)
	_ = json.Unmarshal(doc["default-address-pools"], &e.AddressPools)
	_ = json.Unmarshal(doc["live-restore"], &e.LiveRestore)
	var opts map[string]string
	if json.Unmarshal(doc["log-opts"], &opts) == nil {
		e.LogMaxSize = opts["max-size"]
		e.LogMaxFile, _ = strconv.Atoi(opts["max-file"])
	}
	if e.DNS == nil {
		e.DNS = []string{}
	}
	if e.RegistryMirrors == nil {
		e.RegistryMirrors = []string{}
	}
	if e.AddressPools == nil {
		e.AddressPools = []AddressPool{}
	}
	return e
}

var managedKeys = []string{"dns", "registry-mirrors", "default-address-pools", "live-restore", "log-opts"}

func (s *Service) engineLayout(ctx context.Context) EngineLayout {
	l := s.d.Layout(ctx)
	out := EngineLayout{Source: l.Source, Manual: ManualSocket(ctx, s.d.Store), ConfigFile: s.DaemonFile(ctx)}
	if out.Source == "" {
		out.Source = engine.SourceDefault
	}
	if len(l.Sockets) > 0 {
		out.Socket = l.Sockets[0]
	}
	if i, err := s.d.Info(ctx); err == nil {
		out.DataRoot, out.ContainerdImages = i.RootDir, i.ContainerdImages
		if i.Socket != "" {
			out.Socket = i.Socket
		}
	}
	return out
}

func (s *Service) dockerConfig(ctx context.Context) EngineConfig {
	file := s.DaemonFile(ctx)
	c := EngineConfig{Kind: Docker, Installed: s.d.Host.LookPath("dockerd"), Settings: emptySettings(), Files: []string{file}, Extra: []string{}, Layout: s.engineLayout(ctx)}
	doc, raw, err := s.readDaemon(ctx)
	c.Content = string(raw)
	if err != nil {
		c.Error = err.Error()
		return c
	}
	c.Settings = daemonSettings(doc)
	for k := range doc {
		if !slices.Contains(managedKeys, k) {
			c.Extra = append(c.Extra, k)
		}
	}
	slices.Sort(c.Extra)
	c.RestartRequired = s.restartPending()
	return c
}

func (s *Service) restartPending() bool {
	raw, err := s.d.Store.Q.GetSetting(context.Background(), pendingKey)
	if err != nil {
		return false
	}
	since, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return false
	}
	out, err := s.d.Host.Output(context.Background(), "systemctl", "show", "docker.service", "--property=ActiveState,ActiveEnterTimestamp", "--timestamp=unix")
	if err != nil {
		return true
	}
	props := parseProps(string(out))
	sec, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(props["ActiveEnterTimestamp"]), "@"), 10, 64)
	if props["ActiveState"] != "active" || err != nil {
		return true
	}
	return time.Unix(sec, 0).Before(since)
}

func (s *Service) setPending(ctx context.Context, on bool) error {
	ctx = context.WithoutCancel(ctx)
	if !on {
		return s.d.Store.Q.DeleteSetting(ctx, pendingKey)
	}
	return s.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: pendingKey, Value: s.now().UTC().Format(time.RFC3339Nano), UpdatedAt: store.Now()})
}

func parseProps(out string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = v
		}
	}
	return m
}

func setKey(doc map[string]json.RawMessage, key string, v any, empty bool) {
	if empty {
		delete(doc, key)
		return
	}
	raw, _ := json.Marshal(v)
	doc[key] = raw
}

func applyDaemon(doc map[string]json.RawMessage, e EngineSettings) {
	setKey(doc, "dns", e.DNS, len(e.DNS) == 0)
	setKey(doc, "registry-mirrors", e.RegistryMirrors, len(e.RegistryMirrors) == 0)
	setKey(doc, "default-address-pools", e.AddressPools, len(e.AddressPools) == 0)
	setKey(doc, "live-restore", true, !e.LiveRestore)
	opts := map[string]string{}
	_ = json.Unmarshal(doc["log-opts"], &opts)
	if opts == nil {
		opts = map[string]string{}
	}
	delete(opts, "max-size")
	delete(opts, "max-file")
	if e.LogMaxSize != "" {
		opts["max-size"] = e.LogMaxSize
	}
	if e.LogMaxFile > 0 {
		opts["max-file"] = strconv.Itoa(e.LogMaxFile)
	}
	setKey(doc, "log-opts", opts, len(opts) == 0)
}

func changedSettings(a, b EngineSettings) []string {
	var out []string
	if !slices.Equal(a.DNS, b.DNS) {
		out = append(out, "dns")
	}
	if !slices.Equal(a.RegistryMirrors, b.RegistryMirrors) {
		out = append(out, "registry-mirrors")
	}
	if !slices.Equal(a.AddressPools, b.AddressPools) {
		out = append(out, "default-address-pools")
	}
	if a.LiveRestore != b.LiveRestore {
		out = append(out, "live-restore")
	}
	if a.LogMaxSize != b.LogMaxSize || a.LogMaxFile != b.LogMaxFile {
		out = append(out, "log-opts")
	}
	return out
}

var ErrBusy = errors.New("a job is installing, updating or restarting Docker; try again when it finishes")

func (s *Service) SaveDocker(ctx context.Context, in EngineUpdate, w io.Writer) (*EngineResult, error) {
	if err := in.Settings.normalize(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.Restart && s.changing > 0 {
		return nil, ErrBusy
	}
	if !s.d.Host.LookPath("dockerd") {
		return nil, invalid("kind", "Docker is not installed")
	}
	file := s.DaemonFile(ctx)
	doc, old, err := s.readDaemon(ctx)
	if err != nil {
		return nil, invalid("settings", "%v; fix %s by hand first", err, dockerDaemonFile)
	}
	res := &EngineResult{Changed: changedSettings(daemonSettings(doc), in.Settings)}
	if res.Changed == nil {
		res.Changed = []string{}
	}
	if len(res.Changed) == 0 && !in.Restart {
		res.Config = s.dockerConfig(ctx)
		return res, nil
	}
	applyDaemon(doc, in.Settings)
	next, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	next = append(next, '\n')
	if len(res.Changed) > 0 {
		if err := s.writeDaemon(ctx, file, old, next); err != nil {
			return nil, err
		}
	}
	if err := s.activateDaemon(ctx, w, in.Restart, old, res); err != nil {
		return nil, err
	}
	res.Config = s.dockerConfig(ctx)
	return res, nil
}

func (s *Service) writeDaemon(ctx context.Context, file string, old, next []byte) error {
	tmp := s.path(filepath.Join(filepath.Dir(file), ".daemon.json.ingrest-check"))
	if err := writeConfig(tmp, next); err != nil {
		return err
	}
	out, verr := s.d.Host.Output(ctx, "dockerd", "--validate", "--config-file", tmp)
	_ = os.Remove(tmp)
	if verr != nil {
		return invalid("settings", "dockerd rejected the configuration: %s", strings.TrimSpace(string(out)+" "+verr.Error()))
	}
	if old != nil {
		if err := writeConfig(s.path(file+backupSuffix), old); err != nil {
			return err
		}
	} else {
		_ = os.Remove(s.path(file + backupSuffix))
	}
	return writeConfig(s.path(file), next)
}

func (s *Service) activateDaemon(ctx context.Context, w io.Writer, restart bool, old []byte, res *EngineResult) error {
	needRestart := slices.ContainsFunc(res.Changed, func(k string) bool { return !slices.Contains(reloadable, k) })
	switch {
	case restart && (needRestart || len(res.Changed) == 0):
		if err := s.restartDocker(ctx, w, old); err != nil {
			return err
		}
		res.Restarted = true
		return s.setPending(ctx, false)
	case len(res.Changed) > 0:
		if err := s.d.Host.Run(ctx, w, "systemctl", "reload", "docker"); err != nil {
			return err
		}
		res.Reloaded = true
		if needRestart {
			return s.setPending(ctx, true)
		}
	}
	return nil
}

func (s *Service) DockerDNS(ctx context.Context) ([]string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.d.Host.LookPath("dockerd") {
		return nil, false, invalid("kind", "Docker is not installed")
	}
	doc, _, err := s.readDaemon(ctx)
	if err != nil {
		return nil, false, err
	}
	e := daemonSettings(doc)
	return e.DNS, e.LiveRestore, nil
}

func (s *Service) SetDockerDNS(ctx context.Context, dns []string, restart bool, w io.Writer) error {
	cfg := s.dockerConfig(ctx)
	if cfg.Error != "" {
		return invalid("settings", "%s", cfg.Error)
	}
	cfg.Settings.DNS = dns
	_, err := s.SaveDocker(ctx, EngineUpdate{Settings: cfg.Settings, Restart: restart}, w)
	return err
}

func (s *Service) restartDocker(ctx context.Context, w io.Writer, old []byte) error {
	err := s.d.Host.Run(ctx, w, "systemctl", "restart", "docker")
	if err == nil {
		err = s.waitActive(ctx)
	}
	if err == nil {
		return nil
	}
	file := s.path(s.DaemonFile(ctx))
	var rerr error
	if old != nil {
		rerr = writeConfig(file, old)
	} else if rerr = os.Remove(file); errors.Is(rerr, fs.ErrNotExist) {
		rerr = nil
	}
	if rerr != nil {
		return fmt.Errorf("docker did not start with the new configuration and the previous daemon.json was not restored (%w): %w", rerr, err)
	}
	_ = s.d.Host.Run(context.WithoutCancel(ctx), w, "systemctl", "restart", "docker")
	return fmt.Errorf("docker did not start with the new configuration, the previous daemon.json is restored: %w", err)
}

func (s *Service) waitActive(ctx context.Context) error {
	deadline := s.now().Add(restartWait)
	for {
		out, _ := s.d.Host.Output(ctx, "systemctl", "is-active", "docker")
		state := strings.TrimSpace(string(out))
		if state == "active" {
			return nil
		}
		if state == "failed" || s.now().After(deadline) {
			return fmt.Errorf("docker.service is %s", cmpOr(state, "unknown"))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func cmpOr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}
