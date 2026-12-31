package runtimes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	dockerDaemonFile = "/etc/docker/daemon.json"
	outcomeKey       = "runtimes.docker_outcome"
	socketKey        = "runtimes.socket"
	backupSuffix     = ".ingrest-bak"
	restartWait      = 60 * time.Second
	maxDaemonFile    = 1 << 20
	failureTTL       = time.Hour
)

var (
	ErrInvalid = errors.New("invalid input")
	logSizes   = []string{"10m", "20m", "50m", "100m", "500m"}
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
	RegistryMirrors []string      `json:"registry_mirrors" maxItems:"5" doc:"Pull-through mirrors for Docker Hub, as https URLs; app builds use them too"`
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
	Content         string         `json:"content,omitempty" doc:"Current daemon.json, with passwords and tokens masked"`
	Extra           []string       `json:"extra" doc:"daemon.json keys the panel keeps as they are"`
	Error           string         `json:"error,omitempty" doc:"Why the current file cannot be read"`
	RestartRequired bool           `json:"restart_required,omitempty" doc:"Saved settings wait for a daemon restart"`
	Restarting      bool           `json:"restarting,omitempty" doc:"Docker restarts to apply settings; it waits for running jobs and for containers to stop"`
	JobID           string         `json:"job_id,omitempty" doc:"Job that applies settings and restarts Docker now"`
	RestartError    string         `json:"restart_error,omitempty" doc:"Why the last restart to apply settings failed; kept for an hour or until the next change"`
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
	JobID     string       `json:"job_id,omitempty" doc:"Job that writes the settings and restarts Docker"`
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
	last, active := s.lastSettings(ctx)
	c := s.dockerConfig(ctx)
	if active {
		c.JobID = last.ID
	}
	c.Restarting = c.JobID != "" || s.restarts.Load() > 0 || s.stopping(ctx)
	if !c.Restarting {
		c.RestartError = s.restartFailure(ctx, last)
		if c.RestartError == "" && c.RestartRequired && s.dockerFailed(ctx) {
			c.RestartError = "docker did not start; " + retryHint
		}
	}
	return []EngineConfig{c}, nil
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
	if doc == nil {
		doc = map[string]json.RawMessage{}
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

var managedFlags = map[string]string{
	"--dns": "dns", "--registry-mirror": "registry-mirrors", "--default-address-pool": "default-address-pools", "--live-restore": "live-restore", "--log-opt": "log-opts",
}

func pickFlags(lists ...[]string) []string {
	var out []string
	known := map[string]bool{}
	for _, args := range lists {
		seen := maps.Clone(known)
		for i := 0; i < len(args); i++ {
			name, _, inline := strings.Cut(args[i], "=")
			key, ok := managedFlags[name]
			if !ok {
				continue
			}
			flag := args[i : i+1]
			if !inline && name != "--live-restore" && i+1 < len(args) {
				flag = args[i : i+2]
				i++
			}
			known[key] = true
			if !seen[key] && !slices.ContainsFunc(flag, unexpanded) {
				out = append(out, flag...)
			}
		}
	}
	return out
}

func unexpanded(arg string) bool { return strings.ContainsAny(arg, "$\"'") }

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

var (
	proxyLoginRe = regexp.MustCompile(`("(?:http|https|ftp)-proxy"\s*:\s*")[^"]*@`)
	secretURLRe  = regexp.MustCompile(`("sumologic-url"\s*:\s*")[^"]*`)
)

func maskDaemon(content string) string {
	content = proxyLoginRe.ReplaceAllString(content, "$1***@")
	return audit.MaskText(secretURLRe.ReplaceAllString(content, "$1***"))
}

func (s *Service) dockerConfig(ctx context.Context) EngineConfig {
	file := s.DaemonFile(ctx)
	c := EngineConfig{Kind: Docker, Installed: s.d.Host.LookPath("dockerd"), Settings: emptySettings(), Files: []string{file}, Extra: []string{}, Layout: s.engineLayout(ctx)}
	doc, raw, err := s.readDaemon(ctx)
	c.Content = maskDaemon(string(raw))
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
	c.RestartRequired = !s.pendingSince(ctx).IsZero()
	return c
}

func (s *Service) dockerUnit(ctx context.Context) (map[string]string, error) {
	out, err := s.d.Host.Output(ctx, "systemctl", "show", "docker.service", "--property=ActiveState,ExecMainStartTimestamp,ActiveEnterTimestamp", "--timestamp=unix")
	if err != nil {
		return nil, err
	}
	return parseProps(string(out)), nil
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

func applyDaemon(doc map[string]json.RawMessage, e EngineSettings, liveOff bool) {
	setKey(doc, "dns", e.DNS, len(e.DNS) == 0)
	setKey(doc, "registry-mirrors", e.RegistryMirrors, len(e.RegistryMirrors) == 0)
	setKey(doc, "default-address-pools", e.AddressPools, len(e.AddressPools) == 0)
	setKey(doc, "live-restore", e.LiveRestore, !e.LiveRestore && !liveOff)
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

func (s *Service) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changing > 0
}

var errNotApplied = errors.New("canceled: the settings were not applied")

type settingsParams struct {
	Settings EngineSettings `json:"settings"`
	Changed  []string       `json:"changed"`
}

func overlay(cur EngineSettings, p settingsParams) EngineSettings {
	for _, k := range p.Changed {
		switch k {
		case "dns":
			cur.DNS = p.Settings.DNS
		case "registry-mirrors":
			cur.RegistryMirrors = p.Settings.RegistryMirrors
		case "default-address-pools":
			cur.AddressPools = p.Settings.AddressPools
		case "live-restore":
			cur.LiveRestore = p.Settings.LiveRestore
		case "log-opts":
			cur.LogMaxSize, cur.LogMaxFile = p.Settings.LogMaxSize, p.Settings.LogMaxFile
		}
	}
	return cur
}

func (s *Service) lastSettings(ctx context.Context) (last *jobs.Job, active bool) {
	if s.runner == nil {
		return nil, false
	}
	list, err := s.runner.List(ctx, jobs.ListFilter{Kind: JobSettings, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, false
	}
	last = list[0]
	if last.Status != jobs.StatusRunning || s.runner.Active(last.ID) {
		return last, !last.Done()
	}
	if j, err := s.runner.Get(ctx, last.ID); err == nil {
		last = j
	}
	return last, false
}

type settingsOutcome struct {
	JobID string    `json:"job_id"`
	Error string    `json:"error,omitempty"`
	At    time.Time `json:"at"`
}

func (s *Service) restartFailure(ctx context.Context, last *jobs.Job) string {
	if last == nil || last.Status == jobs.StatusSucceeded {
		return ""
	}
	var o settingsOutcome
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, outcomeKey, &o); err != nil || o.JobID != last.ID {
		o = unrecorded(last)
	}
	if s.now().Sub(o.At) > failureTTL {
		return ""
	}
	return o.Error
}

func unrecorded(j *jobs.Job) settingsOutcome {
	o := settingsOutcome{JobID: j.ID, Error: j.Error, At: j.CreatedAt}
	switch {
	case !j.Done():
		o.Error = errNoResult.Error()
	case j.Status == jobs.StatusCanceled:
		o.Error = errNotApplied.Error()
	}
	if j.StartedAt != nil {
		o.At = *j.StartedAt
	}
	if j.FinishedAt != nil {
		o.At = *j.FinishedAt
	}
	return o
}

func (s *Service) setOutcome(ctx context.Context, id string, err error) {
	o := settingsOutcome{JobID: id, At: s.now().UTC()}
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		o.Error = errNotApplied.Error()
	default:
		o.Error = err.Error()
	}
	store.LogErr("store the Docker restart outcome", store.SaveJSON(context.WithoutCancel(ctx), s.d.Store.Q, outcomeKey, o))
}

func (s *Service) settle(ctx context.Context) {
	if last, active := s.lastSettings(ctx); last != nil && !active && last.Status != jobs.StatusSucceeded {
		s.setOutcome(ctx, last.ID, nil)
	}
}

func (s *Service) stopping(ctx context.Context) bool {
	props, err := s.dockerUnit(ctx)
	return err == nil && props["ActiveState"] == "deactivating"
}

func (s *Service) UpdateDocker(ctx context.Context, in EngineUpdate, actor string, w io.Writer) (*EngineResult, error) {
	s.accept.Lock()
	defer s.accept.Unlock()
	if _, active := s.lastSettings(ctx); active || s.restarts.Load() > 0 || s.stopping(ctx) || in.Restart && s.busy() {
		return nil, ErrBusy
	}
	if !in.Restart {
		return s.SaveDocker(ctx, in, w)
	}
	c, err := s.checkDocker(ctx, &in)
	if err != nil {
		return nil, err
	}
	if !c.restart {
		in.Restart = false
		return s.SaveDocker(ctx, in, w)
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobSettings, Target: string(Docker), LockKey: "runtimes", Actor: actor, Params: settingsParams{Settings: in.Settings, Changed: c.changed}})
	if err != nil {
		return nil, err
	}
	res := &EngineResult{Changed: c.changed, JobID: j.ID, Config: s.dockerConfig(ctx)}
	res.Config.Restarting, res.Config.JobID = true, j.ID
	return res, nil
}

func (s *Service) checkDocker(ctx context.Context, in *EngineUpdate) (*daemonChange, error) {
	s.apply.Lock()
	defer s.apply.Unlock()
	c, err := s.planDocker(ctx, in, io.Discard)
	if err != nil {
		return nil, err
	}
	if c.write {
		if err := s.validateDaemon(ctx, c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (s *Service) runSettings(ctx context.Context, run *jobs.Run) (err error) {
	defer func() { s.setOutcome(ctx, run.ID(), err) }()
	var p settingsParams
	if err := run.Params(&p); err != nil {
		return err
	}
	release, err := s.exclusive(ctx, run)
	if err != nil {
		return err
	}
	defer release()
	s.apply.Lock()
	defer s.apply.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.Settings.LiveRestore && slices.Contains(p.Changed, "live-restore") {
		s.waitStarted(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	doc, _, err := s.readDaemon(ctx)
	if err != nil {
		return err
	}
	run.Log("restarting Docker; it waits for containers to stop, a cancel no longer stops it")
	_, err = s.applyDocker(context.WithoutCancel(ctx), EngineUpdate{Settings: overlay(daemonSettings(doc), p), Restart: true}, run)
	return err
}

func (s *Service) SaveDocker(ctx context.Context, in EngineUpdate, w io.Writer) (*EngineResult, error) {
	s.apply.Lock()
	defer s.apply.Unlock()
	if in.Restart && s.busy() {
		return nil, ErrBusy
	}
	return s.applyDocker(ctx, in, w)
}

type daemonChange struct {
	file      string
	access    fileAccess
	flags     []string
	old, next []byte
	changed   []string
	untaken   bool
	restart   bool
	liveOff   bool
	write     bool
}

func (c *daemonChange) render(doc map[string]json.RawMessage) error {
	next, err := json.MarshalIndent(doc, "", "  ")
	c.next = append(next, '\n')
	return err
}

func (s *Service) planDocker(ctx context.Context, in *EngineUpdate, w io.Writer) (*daemonChange, error) {
	if err := in.Settings.normalize(); err != nil {
		return nil, err
	}
	if !s.d.Host.LookPath("dockerd") {
		return nil, invalid("kind", "Docker is not installed")
	}
	doc, old, err := s.readDaemon(ctx)
	if err != nil {
		return nil, invalid("settings", "%v; fix %s by hand first", err, dockerDaemonFile)
	}
	cur := daemonSettings(doc)
	c := &daemonChange{file: s.DaemonFile(ctx), access: accessOf(s.path(s.DaemonFile(ctx))), old: old, changed: changedSettings(cur, in.Settings)}
	if c.changed == nil {
		c.changed = []string{}
	}
	running, unit := s.d.DaemonArgs(ctx)
	switched, stays := cur.LiveRestore != in.Settings.LiveRestore, flagStays(running, unit)
	live, up := false, true
	if switched || !in.Settings.LiveRestore && !stays {
		if live, up, err = s.liveRestore(ctx); err != nil {
			logLiveUnknown(w, err)
		}
	}
	if cur.LiveRestore && switched && !stays && (err != nil || !up && s.survivors(old)) {
		return nil, invalid("settings.live_restore", "Docker is down or does not answer while containers may still run; start or restart it first, else they would stay down. If live restore itself keeps it from starting, remove live-restore from daemon.json by hand; containers that still run then have to be started by hand too")
	}
	if in.Settings.LiveRestore && switched && stays {
		return nil, invalid("settings.live_restore", "live restore is already set by the --live-restore flag of dockerd; Docker does not start with both, remove the flag first")
	}
	if in.Settings.LiveRestore && switched && !up {
		return nil, invalid("settings.live_restore", "Docker is down; start it first, then turn live restore on")
	}
	if in.Settings.LiveRestore && switched && s.d.Swarm != nil {
		swarm, err := answered(ctx, s.d.Swarm)
		if err != nil {
			return nil, invalid("settings.live_restore", "Docker does not answer, so swarm mode cannot be checked; try again when it answers")
		}
		if swarm {
			return nil, invalid("settings.live_restore", "Docker does not start with live restore while the server is in swarm mode; leave the swarm first")
		}
	}
	c.untaken = needsRestart(c.changed, in.Settings)
	c.restart = in.Restart && (c.untaken || !up || s.awaitsRestart(ctx) || live && switched && in.Settings.LiveRestore)
	if c.restart && stays {
		logHiddenFlag(w, running, unit)
	}
	stale := live && !stays && !in.Settings.LiveRestore
	c.liveOff = stale && (c.restart || switched)
	if c.liveOff && liveFlag(running) {
		return nil, errLiveStuck
	}
	if c.restart && !c.liveOff {
		c.flags = pickFlags(unit)
	} else {
		c.flags = pickFlags(running, unit)
	}
	_, set := doc["live-restore"]
	applyDaemon(doc, in.Settings, (set && up || stale) && !liveFlag(c.flags))
	c.write = len(c.changed) > 0 || c.liveOff && !set
	return c, c.render(doc)
}

func needsRestart(changed []string, next EngineSettings) bool {
	return len(changed) == 0 || slices.ContainsFunc(changed, func(k string) bool {
		switch k {
		case "live-restore":
			return false
		case "registry-mirrors":
			return len(next.RegistryMirrors) == 0
		}
		return true
	})
}

func (s *Service) awaitsRestart(ctx context.Context) bool {
	return !s.pendingSince(ctx).IsZero() || s.dockerFailed(ctx)
}

func (s *Service) applyDocker(ctx context.Context, in EngineUpdate, w io.Writer) (*EngineResult, error) {
	c, err := s.planDocker(ctx, &in, w)
	if err != nil {
		return nil, err
	}
	res := &EngineResult{Changed: c.changed}
	if len(c.changed) == 0 && !in.Restart {
		res.Config = s.dockerConfig(ctx)
		return res, nil
	}
	if c.write {
		if err := s.validateDaemon(ctx, c); err != nil {
			return nil, err
		}
	}
	prior := s.pendingSince(ctx)
	if c.restart || c.untaken {
		if err := s.markPending(ctx, s.now()); err != nil {
			return nil, err
		}
	}
	if c.write {
		if err := s.writeDaemon(c); err != nil {
			s.resetPending(ctx, prior)
			return nil, err
		}
	}
	if c.liveOff {
		if restored, err := s.turnLiveOff(ctx, w, c); err != nil {
			if restored {
				s.resetPending(ctx, prior)
			} else {
				store.LogErr("mark the Docker restart", s.markPending(ctx, s.now()))
			}
			return nil, err
		}
	}
	if c.restart {
		if err := s.restartDocker(ctx, w, c); err != nil {
			return nil, err
		}
		res.Restarted = true
	} else if c.liveOff {
		res.Reloaded = true
	} else {
		if err := s.d.Host.Run(ctx, w, "systemctl", "reload", "docker"); err != nil {
			store.LogErr("mark the Docker restart", s.markPending(ctx, s.now()))
			return nil, err
		}
		res.Reloaded = true
	}
	s.settle(ctx)
	res.Config = s.dockerConfig(ctx)
	return res, nil
}

func (s *Service) validateDaemon(ctx context.Context, c *daemonChange) error {
	tmp := s.path(filepath.Join(filepath.Dir(c.file), ".daemon.json.ingrest-check"))
	if err := writeConfig(tmp, c.next, rootFile); err != nil {
		return err
	}
	out, verr := s.d.Host.Output(ctx, "dockerd", slices.Concat([]string{"--validate"}, c.flags, []string{"--config-file", tmp})...)
	_ = os.Remove(tmp)
	if err := ctx.Err(); err != nil {
		return err
	}
	if verr != nil {
		msg := strings.TrimSpace(string(out) + " " + verr.Error())
		if strings.Contains(msg, "as a flag and in the configuration file") {
			msg += "; if the flag is already removed, restart Docker first"
		}
		return invalid("settings", "dockerd rejected the configuration: %s", msg)
	}
	return nil
}

func (s *Service) writeDaemon(c *daemonChange) error {
	backup := s.path(c.file + backupSuffix)
	if c.old == nil {
		_ = os.Remove(backup)
	} else if err := writeConfig(backup, c.old, rootFile); err != nil {
		return err
	}
	return writeConfig(s.path(c.file), c.next, c.access)
}

func (s *Service) DockerDNS(ctx context.Context) ([]string, bool, error) {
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
	if restart {
		s.restarts.Add(1)
		defer s.restarts.Add(-1)
	}
	s.apply.Lock()
	defer s.apply.Unlock()
	if restart && s.busy() {
		return ErrBusy
	}
	cfg := s.dockerConfig(ctx)
	if cfg.Error != "" {
		return invalid("settings", "%s", cfg.Error)
	}
	cfg.Settings.DNS = dns
	_, err := s.applyDocker(ctx, EngineUpdate{Settings: cfg.Settings, Restart: restart}, w)
	return err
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
