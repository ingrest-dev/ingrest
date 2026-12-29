package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/stacks"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrInvalid   = errors.New("invalid request")
	ErrExists    = errors.New("already exists")
	ErrBusy      = errors.New("another operation is running for this app")
	ErrSiteTaken = errors.New("site name taken")
	ErrInUse     = errors.New("in use")
	ErrChanged   = errors.New("the catalog source changed during the sync; sync again")

	slugRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	paramRe   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	serviceRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	sizeRe    = regexp.MustCompile(`^[0-9]{1,6}[kKmMgG]?$`)
	digestRe  = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)

	Categories = []string{"monitoring", "development", "analytics", "automation", "security", "storage", "communication", "productivity", "databases", "media", "other"}

	reservedParams   = []string{"DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_URL"}
	reservedPrefixes = []string{"INGREST_"}
	dockerEnv        = []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_API_VERSION", "DOCKER_DEFAULT_PLATFORM", "DOCKER_BUILDKIT", "DOCKER_CONTENT_TRUST", "DOCKER_CONTENT_TRUST_SERVER"}
)

func reservedParam(name string) bool {
	return slices.Contains(reservedParams, name) || slices.ContainsFunc(reservedPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) || composeEnv(name)
}

func composeEnv(name string) bool {
	return strings.HasPrefix(name, "COMPOSE_") || slices.Contains(dockerEnv, name)
}

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type LibraryRequirements struct {
	Memory int   `yaml:"memory,omitempty" json:"memory,omitempty" doc:"Recommended memory in MiB"`
	Ports  []int `yaml:"ports,omitempty" json:"ports,omitempty" doc:"Host ports the app publishes besides the web port"`
}

type LibraryWeb struct {
	Service     string `yaml:"service" json:"service" doc:"Compose service that serves HTTP"`
	Port        int    `yaml:"port" json:"port" doc:"Port inside the container; the compose file publishes it as 127.0.0.1:${INGREST_PORT}"`
	WebSocket   bool   `yaml:"websocket,omitempty" json:"websocket,omitempty"`
	MaxBodySize string `yaml:"max_body_size,omitempty" json:"max_body_size,omitempty"`
	ReadTimeout int    `yaml:"read_timeout,omitempty" json:"read_timeout,omitempty" doc:"Seconds"`
	Path        string `yaml:"path,omitempty" json:"path,omitempty" doc:"Path opened after install, e.g. /admin"`
	OldShield   string `yaml:"shield,omitempty" json:"-"`
}

type LibraryHook struct {
	Service string `yaml:"service" json:"service"`
	Command string `yaml:"command" json:"command"`
}

type LibraryHooks struct {
	PostInstall *LibraryHook `yaml:"post_install,omitempty" json:"post_install,omitempty"`
	PreUpgrade  *LibraryHook `yaml:"pre_upgrade,omitempty" json:"pre_upgrade,omitempty"`
}

type LibraryBackup struct {
	Volumes []string `yaml:"volumes,omitempty" json:"volumes,omitempty" doc:"Compose volume names"`
	Paths   []string `yaml:"paths,omitempty" json:"paths,omitempty" doc:"Paths relative to the stack directory"`
}

type LibraryManifest struct {
	Slug         string              `yaml:"slug" json:"slug"`
	Name         string              `yaml:"name" json:"name"`
	Version      string              `yaml:"version" json:"version"`
	Category     string              `yaml:"category" json:"category"`
	Description  string              `yaml:"description" json:"description"`
	Website      string              `yaml:"website,omitempty" json:"website,omitempty"`
	Icon         string              `yaml:"icon,omitempty" json:"icon,omitempty" doc:"Lucide icon name"`
	License      string              `yaml:"license,omitempty" json:"license,omitempty"`
	Requirements LibraryRequirements `yaml:"requirements,omitempty" json:"requirements"`
	Params       map[string]any      `yaml:"params,omitempty" json:"params,omitempty" doc:"JSON Schema of an object; property names are environment variable names"`
	Needs        []string            `yaml:"needs,omitempty" json:"needs,omitempty" enum:"postgres"`
	Web          *LibraryWeb         `yaml:"web,omitempty" json:"web,omitempty"`
	Backup       LibraryBackup       `yaml:"backup,omitempty" json:"backup"`
	Hooks        LibraryHooks        `yaml:"hooks,omitempty" json:"hooks"`
	WebLogs      bool                `yaml:"web_logs,omitempty" json:"web_logs,omitempty" doc:"The app reads access logs: ${INGREST_WEB_LOGS} is the log directory, mounted read-only"`
	Pooler       string              `yaml:"pooler,omitempty" json:"pooler,omitempty" enum:"transaction,session,direct" doc:"How the app was checked behind PgBouncer: transaction, session (needs session mode) or direct (breaks behind the pooler); only a hint"`
	Notes        string              `yaml:"notes,omitempty" json:"notes,omitempty" doc:"Shown after install, e.g. how to create the first user"`
	Compose      string              `yaml:"compose" json:"compose"`
}

var poolerModes = []string{"transaction", "session", "direct"}

func (m *LibraryManifest) NeedsPostgres() bool { return slices.Contains(m.Needs, "postgres") }

func ParseManifest(raw []byte) (*LibraryManifest, error) {
	var m LibraryManifest
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, invalid("manifest", "%s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if m.Params != nil {
		norm, err := normalizeYAML(m.Params)
		if err != nil {
			return nil, invalid("manifest", "params: %s", err.Error())
		}
		m.Params = norm.(map[string]any)
	}
	return &m, nil
}

func normalizeYAML(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			n, err := normalizeYAML(x)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("non-string key %v", k)
			}
			n, err := normalizeYAML(x)
			if err != nil {
				return nil, err
			}
			out[ks] = n
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			n, err := normalizeYAML(x)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case int:
		return float64(t), nil
	case int64:
		return float64(t), nil
	case uint64:
		return float64(t), nil
	}
	return v, nil
}

type LibraryParam struct {
	Name        string   `json:"name"`
	Type        string   `json:"type" enum:"string,integer,number,boolean"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Default     any      `json:"default,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Format      string   `json:"format,omitempty"`
	Secret      bool     `json:"secret" doc:"Masked in the UI and never returned"`
	Generate    int      `json:"generate,omitempty" doc:"Length of a random value generated when empty"`
	Charset     string   `json:"charset,omitempty" enum:"alnum,hex" doc:"Characters of the generated value (x-generate-charset)"`
	Prefix      string   `json:"prefix,omitempty" doc:"Prepended to the generated value (x-generate-prefix)"`
	Required    bool     `json:"required"`
}

func (m *LibraryManifest) ParamList() []LibraryParam {
	props, _ := m.Params["properties"].(map[string]any)
	req := map[string]bool{}
	if r, ok := m.Params["required"].([]any); ok {
		for _, x := range r {
			if s, ok := x.(string); ok {
				req[s] = true
			}
		}
	}
	order := map[string]float64{}
	names := make([]string, 0, len(props))
	for k, v := range props {
		names = append(names, k)
		if p, ok := v.(map[string]any); ok {
			if o, ok := p["x-order"].(float64); ok {
				order[k] = o
			} else {
				order[k] = 1e9
			}
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		if order[names[i]] != order[names[j]] {
			return order[names[i]] < order[names[j]]
		}
		return names[i] < names[j]
	})
	out := make([]LibraryParam, 0, len(names))
	for _, n := range names {
		p, _ := props[n].(map[string]any)
		pr := LibraryParam{Name: n, Required: req[n]}
		pr.Type, _ = p["type"].(string)
		pr.Title, _ = p["title"].(string)
		pr.Description, _ = p["description"].(string)
		pr.Format, _ = p["format"].(string)
		pr.Default = p["default"]
		if e, ok := p["enum"].([]any); ok {
			for _, x := range e {
				pr.Enum = append(pr.Enum, fmt.Sprint(x))
			}
		}
		if g, ok := p["x-generate"].(float64); ok {
			pr.Generate = int(g)
		}
		pr.Charset, _ = p["x-generate-charset"].(string)
		pr.Prefix, _ = p["x-generate-prefix"].(string)
		pr.Secret = pr.Format == "password" || pr.Generate > 0 || p["x-secret"] == true
		out = append(out, pr)
	}
	return out
}

func (m *LibraryManifest) schema() (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	doc := m.Params
	if doc == nil {
		doc = map[string]any{"type": "object"}
	}
	if err := c.AddResource("params.json", doc); err != nil {
		return nil, err
	}
	return c.Compile("params.json")
}

func (m *LibraryManifest) Validate(ctx context.Context, strict bool) error {
	if !slugRe.MatchString(m.Slug) {
		return invalid("slug", "lowercase letters, digits and dashes, up to 40 characters")
	}
	if strings.TrimSpace(m.Name) == "" || utf8.RuneCountInString(m.Name) > 60 {
		return invalid("name", "required, up to 60 characters")
	}
	if strings.TrimSpace(m.Version) == "" || len(m.Version) > 40 {
		return invalid("version", "required, up to 40 characters")
	}
	if m.Category == "" {
		m.Category = "other"
	}
	if !slices.Contains(Categories, m.Category) {
		return invalid("category", "one of %s", strings.Join(Categories, ", "))
	}
	if utf8.RuneCountInString(m.Description) > 300 {
		return invalid("description", "up to 300 characters")
	}
	for _, n := range m.Needs {
		if n != "postgres" {
			return invalid("needs", "unknown requirement %q", n)
		}
	}
	if m.Pooler != "" && (!m.NeedsPostgres() || !slices.Contains(poolerModes, m.Pooler)) {
		return invalid("pooler", "transaction, session or direct, and only for apps that need postgres")
	}
	if m.Params != nil {
		if t, _ := m.Params["type"].(string); t != "object" {
			return invalid("params", "the schema must describe an object")
		}
	}
	if _, err := m.schema(); err != nil {
		return invalid("params", "%s", err.Error())
	}
	for _, p := range m.ParamList() {
		if !paramRe.MatchString(p.Name) || reservedParam(p.Name) {
			return invalid("params", "property %s must be an upper-case variable name and not a panel variable", p.Name)
		}
		switch p.Type {
		case "string", "integer", "number", "boolean":
		default:
			return invalid("params", "property %s: type must be string, integer, number or boolean", p.Name)
		}
		if p.Charset != "" && p.Charset != "alnum" && p.Charset != "hex" || len(p.Prefix) > 16 || !paramRe.MatchString("A"+p.Prefix) && p.Prefix != "" {
			return invalid("params", "%s: x-generate-charset is alnum or hex, x-generate-prefix up to 16 letters and digits", p.Name)
		}
		if p.Generate < 0 || p.Generate > 128 || p.Generate > 0 && p.Type != "string" {
			return invalid("params", "property %s: x-generate is a string length up to 128", p.Name)
		}
	}
	if w := m.Web; w != nil {
		if !serviceRe.MatchString(w.Service) {
			return invalid("web.service", "required")
		}
		if w.Port < 1 || w.Port > 65535 {
			return invalid("web.port", "1-65535")
		}
		if w.MaxBodySize != "" && !sizeRe.MatchString(w.MaxBodySize) {
			return invalid("web.max_body_size", "a size such as 50m")
		}
		if w.ReadTimeout < 0 || w.ReadTimeout > 86400 {
			return invalid("web.read_timeout", "0-86400 seconds")
		}
		if w.Path != "" && !strings.HasPrefix(w.Path, "/") {
			return invalid("web.path", "must start with /")
		}
		if !strings.Contains(m.Compose, "${INGREST_PORT}") {
			return invalid("compose", "publish the web port as 127.0.0.1:${INGREST_PORT}:%d", w.Port)
		}
	}
	for _, h := range []*LibraryHook{m.Hooks.PostInstall, m.Hooks.PreUpgrade} {
		if h != nil && (!serviceRe.MatchString(h.Service) || strings.TrimSpace(h.Command) == "") {
			return invalid("hooks", "a hook needs a service and a command")
		}
	}
	for _, p := range m.Backup.Paths {
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			return invalid("backup.paths", "paths are relative to the stack directory")
		}
	}
	if err := composeShape(m.Compose); err != nil {
		return err
	}
	proj, err := stacks.LoadProject(ctx, m.Slug, m.sampleDir(), stacks.Files{Compose: m.Compose, Env: m.sampleEnv()})
	if err != nil {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return invalid("compose", "%s", fe.Msg)
		}
		return invalid("compose", "%s", err.Error())
	}
	if err := m.servicePolicy(proj, nil, m.sampleDir(), sampleLogs, strict); err != nil {
		return err
	}
	services := map[string]bool{}
	for name := range proj.Services {
		services[name] = true
	}
	if err := m.objectPolicy(proj, samplePgNetwork, m.Slug); err != nil {
		return err
	}
	if err := subnetPolicy(proj, nil); err != nil {
		return err
	}
	if m.Web != nil && !services[m.Web.Service] {
		return invalid("web.service", "service %s is not in the compose file", m.Web.Service)
	}
	for _, h := range []*LibraryHook{m.Hooks.PostInstall, m.Hooks.PreUpgrade} {
		if h != nil && !services[h.Service] {
			return invalid("hooks", "service %s is not in the compose file", h.Service)
		}
	}
	for _, v := range m.Backup.Volumes {
		if _, ok := proj.Volumes[v]; !ok {
			return invalid("backup.volumes", "volume %s is not declared in the compose file", v)
		}
	}
	return nil
}

const (
	sampleLogs      = "/opt/ingrest/edge/logs"
	sampleStacks    = "/srv/stacks"
	samplePgNetwork = "ingrest-pg-main"
	samplePort      = "30000"
)

func (m *LibraryManifest) sampleDir() string { return sampleStacks + "/" + m.Slug }

func composeShape(compose string) error {
	dec := yaml.NewDecoder(strings.NewReader(compose))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return invalid("compose", "%s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	var more any
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return invalid("compose", "the compose file must be a single YAML document")
	}
	if _, ok := doc["include"]; ok {
		return invalid("compose", "include is not allowed")
	}
	services, _ := doc["services"].(map[string]any)
	for name, v := range services {
		svc, _ := v.(map[string]any)
		if ext, ok := svc["extends"].(map[string]any); ok && ext["file"] != nil {
			return invalid("compose", "service %s extends another file", name)
		}
	}
	return nil
}

func allServices(proj *types.Project) types.Services {
	all := maps.Clone(proj.Services)
	maps.Copy(all, proj.DisabledServices)
	return all
}

func writableBinds(proj *types.Project) []string {
	var writable []string
	for _, svc := range allServices(proj) {
		for _, v := range svc.Volumes {
			if v.Type == "bind" && !v.ReadOnly {
				writable = append(writable, v.Source)
			}
		}
	}
	return writable
}

func insideWritable(name string, svc types.ServiceConfig, writable []string) error {
	for _, f := range svc.EnvFiles {
		if slices.ContainsFunc(writable, func(w string) bool { return f.Path == w || strings.HasPrefix(f.Path, w+"/") }) {
			return invalid("compose", "service %s reads env_file %s inside a writable bind mount", name, f.Path)
		}
	}
	for _, v := range svc.Volumes {
		if v.Type == "bind" && slices.ContainsFunc(writable, func(w string) bool { return v.Source != w && strings.HasPrefix(v.Source, w+"/") }) {
			return invalid("compose", "service %s mounts %s inside a writable bind mount", name, v.Source)
		}
	}
	return nil
}

func annotationsKnown(deployed *types.Project, service string, list types.Mapping) bool {
	var known types.Mapping
	if deployed != nil {
		known = allServices(deployed)[service].Annotations
	}
	for k, v := range list {
		if old, ok := known[k]; !ok || old != v {
			return false
		}
	}
	return true
}

func (m *LibraryManifest) servicePolicy(proj, deployed *types.Project, dir, logs string, strict bool) error {
	all := allServices(proj)
	writable := writableBinds(proj)
	for name, svc := range all {
		if svc.Build != nil {
			return invalid("compose", "service %s builds an image; library apps use published images", name)
		}
		if strict && !digestRe.MatchString(svc.Image) {
			return invalid("compose", "service %s: pin the image by digest (image:tag@sha256:...)", name)
		}
		if svc.UseAPISocket || svc.Provider != nil || len(svc.LabelFiles) > 0 || len(svc.PreStart) > 0 {
			return invalid("compose", "service %s uses use_api_socket, provider, label_file or pre_start hooks", name)
		}
		if slices.ContainsFunc(append(slices.Clone(svc.PostStart), svc.PreStop...), func(h types.ServiceHook) bool { return h.Privileged }) {
			return invalid("compose", "service %s runs a privileged lifecycle hook", name)
		}
		if svc.Privileged || svc.NetworkMode == "host" || svc.Pid == "host" || svc.Ipc == "host" || svc.UserNSMode == "host" {
			return invalid("compose", "service %s uses privileged mode or host namespaces", name)
		}
		if len(svc.CapAdd) > 0 || len(svc.Devices) > 0 || len(svc.Gpus) > 0 || len(svc.VolumesFrom) > 0 || slices.ContainsFunc(svc.SecurityOpt, compose.WeakSecurityOpt) {
			return invalid("compose", "service %s adds capabilities, devices, GPUs, volumes_from or unconfined security options", name)
		}
		if !annotationsKnown(deployed, name, svc.Annotations) {
			return invalid("compose", "service %s sets annotations, which reach the container runtime on the host; use labels", name)
		}
		if svc.Runtime != "" && svc.Runtime != "runc" {
			return invalid("compose", "service %s picks the container runtime %s", name, svc.Runtime)
		}
		if svc.Deploy != nil && svc.Deploy.Resources.Reservations != nil && len(svc.Deploy.Resources.Reservations.Devices) > 0 {
			return invalid("compose", "service %s reserves devices", name)
		}
		if err := m.serviceSandbox(name, svc, dir); err != nil {
			return err
		}
		if err := insideWritable(name, svc, writable); err != nil {
			return err
		}
		for _, v := range svc.Volumes {
			if v.Type == "bind" && !v.ReadOnly && (v.Source == dir+"/compose.yml" || v.Source == dir+"/.env") {
				return invalid("compose", "service %s mounts the stack file %s writable", name, v.Source)
			}
			if m.WebLogs && v.Type == "bind" && v.Source == logs {
				if !v.ReadOnly {
					return invalid("compose", "service %s must mount ${INGREST_WEB_LOGS} read-only", name)
				}
				continue
			}
			if v.Type == "bind" && !strings.HasPrefix(v.Source, dir+"/") {
				return invalid("compose", "service %s mounts host path %s; use named volumes or paths inside the stack directory", name, v.Source)
			}
		}
	}
	return nil
}

func (m *LibraryManifest) objectPolicy(proj *types.Project, pgNetwork, owner string) error {
	own := func(name string) bool {
		return name == "" || name == owner || strings.HasPrefix(name, owner+"_") || strings.HasPrefix(name, owner+"-")
	}
	for name, v := range proj.Volumes {
		if bool(v.External) || v.Driver != "" && v.Driver != "local" || len(v.DriverOpts) > 0 || !own(v.Name) {
			return invalid("compose", "volume %s: external volumes, drivers, driver options and foreign names are not allowed", name)
		}
	}
	for name, n := range proj.Networks {
		if bool(n.External) {
			if !m.NeedsPostgres() || pgNetwork == "" || n.Name != pgNetwork {
				return invalid("compose", "network %s: only ${INGREST_PG_NETWORK} may be external", name)
			}
			continue
		}
		if n.Driver != "" && n.Driver != "bridge" || len(n.DriverOpts) > 0 || !own(n.Name) {
			return invalid("compose", "network %s: drivers, driver options and foreign names are not allowed", name)
		}
	}
	objs := map[string]types.FileObjectConfig{}
	for name, o := range proj.Configs {
		objs["configs "+name] = types.FileObjectConfig(o)
	}
	for name, o := range proj.Secrets {
		objs["secrets "+name] = types.FileObjectConfig(o)
	}
	for name, o := range objs {
		if o.File != "" || o.Environment != "" || bool(o.External) {
			return invalid("compose", "%s: only inline content is allowed", name)
		}
	}
	return nil
}

func subnetPolicy(proj, deployed *types.Project) error {
	var known []compose.NetworkSubnet
	if deployed != nil {
		known = compose.PublicSubnets(deployed)
	}
	for _, n := range compose.PublicSubnets(proj) {
		if !slices.Contains(known, n) {
			return invalid("compose", "network %s takes the subnet %s: only private ranges are allowed (%s)", n.Network, n.Subnet, hostres.PrivateRanges)
		}
	}
	return nil
}

func (m *LibraryManifest) CheckRendered(ctx context.Context, name, dir, logs string, files stacks.Files, deployed *stacks.StackFiles) error {
	proj, err := stacks.LoadProject(ctx, name, dir, files)
	if err != nil {
		return invalid("compose", "%s", err.Error())
	}
	var old *types.Project
	if deployed != nil {
		if old, err = stacks.LoadStack(ctx, name, dir, deployed); err != nil {
			return &fielderr.Error{Field: "compose", Msg: "the running stack does not load (" + err.Error() + "); fix its files in the stack editor, then retry", Err: err}
		}
	}
	if err := m.servicePolicy(proj, old, dir, logs, false); err != nil {
		return err
	}
	if old != nil {
		all, writable := allServices(proj), writableBinds(old)
		for _, n := range slices.Sorted(maps.Keys(all)) {
			if err := insideWritable(n, all[n], writable); err != nil {
				return err
			}
		}
	}
	if err := noLinksOnDisk(proj, dir); err != nil {
		return err
	}
	env, err := stacks.ParseEnv(files.Env)
	if err != nil {
		return invalid("env", "%s", err.Error())
	}
	for k := range env {
		if composeEnv(k) {
			return invalid("env", "%s would change how Compose runs the stack", k)
		}
	}
	return m.objectPolicy(proj, env["INGREST_PG_NETWORK"], name)
}

func noLinksOnDisk(proj *types.Project, dir string) error {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	all := allServices(proj)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		for _, p := range servicePaths(all[name], dir) {
			link, err := compose.LinkIn(root, strings.TrimPrefix(p, dir+"/"))
			if err != nil {
				return err
			}
			if link != "" {
				return invalid("compose", "service %s uses %s, but %s is a symlink in the stack directory", name, p, link)
			}
		}
	}
	return nil
}

func servicePaths(svc types.ServiceConfig, dir string) []string {
	var paths []string
	for _, v := range svc.Volumes {
		if v.Type == "bind" {
			paths = append(paths, v.Source)
		}
	}
	for _, f := range svc.EnvFiles {
		paths = append(paths, f.Path)
	}
	return slices.DeleteFunc(paths, func(p string) bool { return !strings.HasPrefix(p, dir+"/") })
}

func (s *Service) mountPaths(ctx context.Context, name string, files stacks.Files) ([]string, error) {
	dir := filepath.Join(s.deps.Stacks.Root(), name)
	proj, err := stacks.LoadProject(ctx, name, dir, files)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, svc := range allServices(proj) {
		paths = append(paths, servicePaths(svc, dir)...)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func (m *LibraryManifest) serviceSandbox(name string, svc types.ServiceConfig, dir string) error {
	shared := func(mode string) bool { return mode == "host" || strings.HasPrefix(mode, "container:") }
	if shared(svc.NetworkMode) || shared(svc.Pid) || shared(svc.Ipc) || svc.Cgroup == "host" || svc.Uts == "host" || len(svc.DeviceCgroupRules) > 0 {
		return invalid("compose", "service %s shares host or container namespaces or adds device rules", name)
	}
	if slices.ContainsFunc(svc.SecurityOpt, func(o string) bool { return strings.HasPrefix(strings.ReplaceAll(o, ":", "="), "label=disable") }) {
		return invalid("compose", "service %s disables SELinux labels", name)
	}
	for _, f := range svc.EnvFiles {
		if f.Path != dir && !strings.HasPrefix(f.Path, dir+"/") {
			return invalid("compose", "service %s reads env_file %s outside the stack directory", name, f.Path)
		}
	}
	for k := range svc.Labels {
		if strings.HasPrefix(k, "ingrest") {
			return invalid("compose", "service %s sets the reserved label %s", name, k)
		}
	}
	for _, p := range svc.Ports {
		if p.Published == "" || p.HostIP == "127.0.0.1" || p.HostIP == "::1" {
			continue
		}
		if p.Published == samplePort {
			return invalid("compose", "service %s publishes ${INGREST_PORT} beyond 127.0.0.1", name)
		}
		n, err := strconv.Atoi(p.Published)
		if err != nil || !slices.Contains(m.Requirements.Ports, n) {
			return invalid("compose", "service %s publishes port %s on all interfaces but requirements.ports does not list it", name, p.Published)
		}
	}
	return nil
}

func (m *LibraryManifest) sampleEnv() string {
	vals := map[string]string{"INGREST_APP": m.Slug, "INGREST_DOMAIN": m.Slug + ".example.com", "INGREST_URL": "https://" + m.Slug + ".example.com", "INGREST_PORT": samplePort, "INGREST_CPUS": "1", "INGREST_MEMORY": "512m"}
	if m.WebLogs {
		vals["INGREST_WEB_LOGS"] = sampleLogs
	}
	if m.NeedsPostgres() {
		maps := pgEnv(PgConn{Host: samplePgNetwork, Database: "app", User: "app", Password: "secret", Network: samplePgNetwork})
		for k, v := range maps {
			vals[k] = v
		}
	}
	for _, p := range m.ParamList() {
		switch {
		case p.Default != nil:
			vals[p.Name] = scalar(p.Default)
		case len(p.Enum) > 0:
			vals[p.Name] = p.Enum[0]
		case p.Type == "boolean":
			vals[p.Name] = "false"
		case p.Type == "integer", p.Type == "number":
			vals[p.Name] = "1"
		default:
			vals[p.Name] = "x"
		}
	}
	return renderEnv(vals)
}

func scalar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case nil:
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func renderEnv(vals map[string]string) string {
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(quoteEnv(vals[k]))
		b.WriteByte('\n')
	}
	return b.String()
}

func quoteEnv(v string) string {
	if !strings.ContainsAny(v, "'\\\n\r") {
		return "'" + v + "'"
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`, "\r", `\r`)
	return `"` + r.Replace(v) + `"`
}

type PgConn struct {
	Host     string
	Database string
	User     string
	Password string
	Network  string
	Pooler   string
}

func pgEnv(c PgConn) map[string]string {
	env := postgres.Conn{Host: c.Host, Port: 5432, Pooler: c.Pooler, Database: c.Database, Role: c.User, Password: c.Password, SSLMode: "disable"}.Env()
	env["INGREST_PG_NETWORK"] = c.Network
	return env
}

func versionLess(a, b string) bool {
	pa, pb := splitVersion(strings.TrimPrefix(a, "v")), splitVersion(strings.TrimPrefix(b, "v"))
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] == pb[i] {
			continue
		}
		na, ea := strconv.Atoi(pa[i])
		nb, eb := strconv.Atoi(pb[i])
		if ea == nil && eb == nil {
			return na < nb
		}
		return pa[i] < pb[i]
	}
	return len(pa) < len(pb)
}

func splitVersion(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' || r == '+' })
}
