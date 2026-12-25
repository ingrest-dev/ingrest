package apps

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/distribution/reference"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/hostname"
)

const (
	JobDeploy = "apps.deploy"
	JobDelete = "apps.delete"

	WebhookPath = "/hooks/git/"

	defaultKeep          = 5
	defaultDrain         = 10
	defaultHealthTimeout = 60
	defaultBuildTimeout  = 30
	maxEnv               = 200
	MaxHookBody          = 25 << 20
)

var (
	ErrNotFound = errors.New("app not found")
	ErrInvalid  = errors.New("invalid request")
	ErrExists   = errors.New("app already exists")
	ErrStale    = errors.New("the app changed since this edit started")

	nameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	envKeyRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	scpRe     = regexp.MustCompile(`^([A-Za-z0-9._-]+)@([A-Za-z0-9.-]+):([A-Za-z0-9._~/-]+)$`)
	imageRe   = regexp.MustCompile(`^[a-z0-9]+([._/:@-][A-Za-z0-9_.-]+)*$`)
	networkRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type AppSource struct {
	Provider   string   `json:"provider,omitempty" enum:"github,gitlab,gitea,bitbucket,git" doc:"Hosting used for commit statuses and token logins; git is any server reachable over SSH or HTTPS. A bitbucket.org URL turns git into bitbucket"`
	URL        string   `json:"url,omitempty" maxLength:"512" example:"git@github.com:acme/shop.git" doc:"SSH (git@host:owner/repo.git, ssh://) or HTTPS clone URL"`
	Auth       string   `json:"auth,omitempty" enum:"key,token,none,github_app" doc:"key: panel deploy key over SSH; token: access token over HTTPS; none: public HTTPS repository; github_app: installation token of the panel GitHub App"`
	Trigger    string   `json:"trigger,omitempty" enum:"branch,tag,manual,webhook" doc:"Deploy on push to the branch, on tags matching the pattern, or only manually. Image builder: webhook (any signed webhook call pulls the image again) or manual"`
	Branch     string   `json:"branch,omitempty" maxLength:"200" doc:"Branch to deploy; for the tag trigger a glob such as v*"`
	Root       string   `json:"root,omitempty" maxLength:"255" doc:"Project directory inside the repository, for monorepos"`
	Paths      []string `json:"paths,omitempty" maxItems:"20" doc:"More files or directories (globs allowed) whose changes deploy the app, besides root. With root or paths set, pushes and polled commits that change nothing under them are skipped"`
	Submodules bool     `json:"submodules,omitempty"`
	LFS        bool     `json:"lfs,omitempty" doc:"Download Git LFS objects after the clone"`
}

type AppBuild struct {
	Builder    string   `json:"builder,omitempty" enum:"railpack,dockerfile,static,image,compose" doc:"image deploys a prebuilt image from a registry, without a repository; compose runs the services of a compose file from the repository"`
	Compose    string   `json:"compose,omitempty" maxLength:"255" doc:"Compose builder: compose file relative to the project directory; default compose.yaml"`
	Profiles   []string `json:"profiles,omitempty" maxItems:"20" doc:"Compose builder: profiles to enable; services without a profile always run"`
	Dockerfile string   `json:"dockerfile,omitempty" maxLength:"255" doc:"Path relative to the project directory; default Dockerfile"`
	Target     string   `json:"target,omitempty" maxLength:"128" doc:"Dockerfile stage to build"`
	Install    string   `json:"install,omitempty" maxLength:"1024" doc:"Install command; railpack detects it when empty"`
	Command    string   `json:"command,omitempty" maxLength:"1024" doc:"Build command; railpack detects it when empty"`
	Output     string   `json:"output,omitempty" maxLength:"255" doc:"Static builder: directory with the build result; default dist"`
	Image      string   `json:"image,omitempty" maxLength:"255" doc:"Static builder: image to build in, default node:26.14.0-alpine. Image builder: the image to deploy, such as ghcr.io/acme/shop:1.4"`
	CPU        float64  `json:"cpu,omitempty" minimum:"0" maximum:"64" doc:"CPU limit for the build; 0 means no limit"`
	Memory     int      `json:"memory,omitempty" minimum:"0" maximum:"262144" doc:"Memory limit for the build in MiB; 0 means no limit"`
	NoCache    bool     `json:"no_cache,omitempty" doc:"Build without the BuildKit layer cache"`
	Timeout    int      `json:"timeout,omitempty" minimum:"0" maximum:"360" doc:"Minutes the build may run, not counting the wait for another build; default 30"`
}

type AppRun struct {
	Runtime       string      `json:"runtime,omitempty" pattern:"^docker(@[a-z_][a-z0-9_-]{0,31})?$" doc:"Container runtime: docker, or docker@<user> for a rootless engine; defaults to the system Docker. Builds always run in the system BuildKit, the image is loaded into this runtime"`
	Port          int         `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Port the app listens on inside the container"`
	Start         string      `json:"start,omitempty" maxLength:"1024" doc:"Start command; railpack detects it when empty"`
	Release       string      `json:"release,omitempty" maxLength:"1024" doc:"Command run once in a container of the new image before traffic switches, e.g. database migrations; a non-zero exit fails the release. Skipped for rollbacks and config restarts"`
	Health        string      `json:"health,omitempty" maxLength:"255" doc:"HTTP path checked before traffic switches; a status below 400 passes. Empty checks that the app holds a TCP connection on its port"`
	HealthTimeout int         `json:"health_timeout,omitempty" minimum:"0" maximum:"600" doc:"Seconds the release has to pass the health check; default 60"`
	Strategy      string      `json:"strategy,omitempty" enum:"zero,recreate" doc:"zero: start the new release next to the old one and switch after the health check; recreate: stop the old one first"`
	CPU           float64     `json:"cpu,omitempty" minimum:"0" maximum:"64"`
	Memory        int         `json:"memory,omitempty" minimum:"0" maximum:"262144" doc:"MiB"`
	Network       string      `json:"network,omitempty" maxLength:"128" doc:"Existing container network to join, e.g. ingrest-pg-main for a managed PostgreSQL; the runtime's default bridge when empty"`
	Domain        string      `json:"domain,omitempty" maxLength:"253" doc:"Creates a site for the app; without a domain the app is reachable on 127.0.0.1 only"`
	TLS           bool        `json:"tls,omitempty" doc:"Serve the domain over HTTPS: reuses a certificate that covers it or issues one through ACME. Off leaves the TLS of the site as it is"`
	Certificate   string      `json:"certificate,omitempty" maxLength:"64" doc:"Certificate id to serve instead of issuing one, e.g. a wildcard"`
	SPA           bool        `json:"spa,omitempty" doc:"Static apps: serve index.html for unknown paths"`
	Keep          int         `json:"keep,omitempty" minimum:"0" maximum:"20" doc:"Releases kept for rollback; default 5"`
	Drain         int         `json:"drain,omitempty" minimum:"0" maximum:"600" doc:"Seconds the old container keeps running after the switch; default 10"`
	AutoRollback  bool        `json:"auto_rollback,omitempty" doc:"Recreate strategy: start the previous release again when the new one fails the health check"`
	Volumes       []AppVolume `json:"volumes,omitempty" maxItems:"20" doc:"Named volumes kept across releases and rollbacks. Data stays when a volume leaves the spec or the app is deleted, unless deleted with volumes=true"`
	Service       string      `json:"service,omitempty" maxLength:"63" doc:"Compose builder: service the site sends traffic to, on port"`
	Routes        []AppRoute  `json:"routes,omitempty" maxItems:"20" doc:"Compose builder: paths of the site served by other services, such as /api/ to the backend"`
	HostAccess    bool        `json:"host_access,omitempty" doc:"Compose builder: let the repository's compose file use privileged mode, host namespaces, capabilities, devices, the Docker API socket, lifecycle hooks, network drivers other than bridge and host paths outside the release. Whoever can push to the repository then has root on this server. Previews never get it"`
	ExtVolumes    []string    `json:"external_volumes,omitzero" maxItems:"50" doc:"Compose builder: exact names of volumes outside the app that the repository's compose file may mount, such as a volume of another app. A deploy that names any other volume stops. Whoever can push to the repository can then read and change their data. An update without the list keeps the stored one while source.url stays the same; an empty list clears it"`
	ExtNetworks   []string    `json:"external_networks,omitzero" maxItems:"50" doc:"Compose builder: exact names of networks outside the app that the repository's compose file may join, besides network. An update without the list keeps the stored one while source.url stays the same; an empty list clears it"`
}

type AppRoute struct {
	Path    string `json:"path" minLength:"1" maxLength:"255" example:"/api/" doc:"Path prefix on the site"`
	Service string `json:"service" minLength:"1" maxLength:"63"`
	Port    int    `json:"port" minimum:"1" maximum:"65535" doc:"Port the service listens on inside its container"`
}

type AppVolume struct {
	Name     string `json:"name" minLength:"1" maxLength:"63" pattern:"^[a-z0-9][a-z0-9_.-]*$" doc:"Volume ingrest-app-<app>-<name> on the runtime; a new name starts empty"`
	Path     string `json:"path" minLength:"2" maxLength:"255" doc:"Absolute path inside the container"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

func VolumeName(app, volume string) string { return "ingrest-app-" + app + "-" + volume }

type AppSpec struct {
	Source  AppSource   `json:"source"`
	Build   AppBuild    `json:"build"`
	Run     AppRun      `json:"run"`
	Preview *AppPreview `json:"preview,omitempty" doc:"Preview deploys for pull and merge requests"`
}

type EnvVar struct {
	Key     string `json:"key"`
	Value   string `json:"value"`
	Scope   string `json:"scope"`
	Secret  bool   `json:"secret"`
	Preview *bool  `json:"preview,omitempty"`
}

func (e EnvVar) inPreview() bool {
	if e.Preview != nil {
		return *e.Preview
	}
	return !e.Secret
}

type AppEnvItem struct {
	Key     string `json:"key"`
	Value   string `json:"value,omitempty" doc:"Empty for secrets"`
	Scope   string `json:"scope" enum:"runtime,build,both"`
	Secret  bool   `json:"secret"`
	Preview bool   `json:"preview" doc:"Passed to pull request previews"`
}

type AppEnvInput struct {
	Key     string  `json:"key" minLength:"1" maxLength:"128"`
	Value   *string `json:"value,omitempty" maxLength:"65536" doc:"Omit to keep the stored value of an existing variable"`
	Scope   string  `json:"scope,omitempty" enum:"runtime,build,both" doc:"Default runtime"`
	Secret  bool    `json:"secret,omitempty" doc:"Secret values are never returned and are masked in build logs"`
	Preview *bool   `json:"preview,omitempty" doc:"Pass to pull request previews, whose code comes from the pull request. Omit to keep the current choice; new variables default to true for plain values and false for secrets"`
}

type AppRelease struct {
	ID         string     `json:"id"`
	Seq        int        `json:"seq"`
	Trigger    string     `json:"trigger,omitempty" enum:"manual,webhook,rollback,create,config"`
	Actor      string     `json:"actor"`
	Ref        string     `json:"ref"`
	Commit     string     `json:"commit,omitempty"`
	Message    string     `json:"message,omitempty"`
	Author     string     `json:"author,omitempty"`
	Status     string     `json:"status" enum:"queued,building,deploying,succeeded,failed,canceled,skipped"`
	Builder    string     `json:"builder,omitempty"`
	Image      string     `json:"image,omitempty"`
	Container  string     `json:"container,omitempty"`
	Address    string     `json:"address,omitempty" doc:"host:port the release listens on"`
	RollbackOf string     `json:"rollback_of,omitempty" doc:"Release whose artifact was reused"`
	Current    bool       `json:"current"`
	Available  bool       `json:"available" doc:"The artifact is still kept, so the release can be rolled back to"`
	JobID      string     `json:"job_id,omitempty"`
	Error      string     `json:"error,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type App struct {
	ID             string       `json:"id"`
	NodeID         string       `json:"node_id"`
	Name           string       `json:"name"`
	Kind           string       `json:"kind" enum:"container,static,compose"`
	Spec           AppSpec      `json:"spec"`
	Env            []AppEnvItem `json:"env"`
	DeployKey      string       `json:"deploy_key,omitempty" doc:"Public key to add to the repository as a read-only deploy key"`
	HostKey        string       `json:"host_key,omitempty" doc:"SSH host key accepted on first use"`
	HasToken       bool         `json:"has_token"`
	WebhookURL     string       `json:"webhook_url" doc:"Path of the push webhook on the panel address"`
	Paused         bool         `json:"paused" doc:"Webhooks are ignored; deploys run only manually"`
	ParentID       string       `json:"parent_id,omitempty" doc:"Set on previews: the app whose pull request this is"`
	Preview        *PreviewInfo `json:"preview,omitempty"`
	SiteID         string       `json:"site_id,omitempty"`
	Dir            string       `json:"dir,omitempty" doc:"Folder of a compose app on the host: releases/ and shared/ live in it"`
	Status         string       `json:"status" enum:"new,building,live,failed,stopped"`
	ContainerState string       `json:"container_state,omitempty" enum:"stopped,missing" doc:"Set when the live container was stopped or removed outside the panel"`
	Current        *AppRelease  `json:"current,omitempty"`
	Latest         *AppRelease  `json:"latest,omitempty"`
	SelfSigned     bool         `json:"self_signed,omitempty" doc:"The panel certificate is self-signed, so git providers refuse webhook deliveries unless their TLS check is turned off"`
	PollError      string       `json:"poll_error,omitempty" doc:"Set when polling the repository has failed several times in a row, so auto deploy is not working"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
}

type AppInput struct {
	Name            string        `json:"name" minLength:"1" maxLength:"40" pattern:"^[a-z0-9][a-z0-9-]*$"`
	Spec            AppSpec       `json:"spec"`
	Env             []AppEnvInput `json:"env,omitempty" maxItems:"200"`
	Token           *string       `json:"token,omitempty" maxLength:"1024" doc:"Access token; omit to keep the stored one, empty to remove it"`
	KeyID           string        `json:"key_id,omitempty" doc:"Deploy key from POST /apps/keys; required for the key auth of a new app"`
	HostKey         string        `json:"host_key,omitempty" maxLength:"2048" doc:"Host key returned by the source check; pinned for later connections"`
	PreviewPassword *string       `json:"preview_password,omitempty" maxLength:"128" doc:"Password for previews (spec.preview.password), user preview; omit to keep the stored one, empty to remove it"`
	Base            *time.Time    `json:"base_updated_at,omitempty" doc:"updated_at of the app being edited; the update fails with 409 stale when the app changed since"`
}

func (a AppSpec) Static() bool { return a.Build.Builder == "static" }

func (a AppSpec) Prebuilt() bool { return a.Build.Builder == BuilderImage }

func (a AppSpec) Compose() bool { return a.Build.Builder == BuilderCompose }

func (a *AppSpec) normalize() error {
	if a.Build.Builder == BuilderImage {
		if err := a.Source.normalizeImage(); err != nil {
			return err
		}
		a.Preview = nil
	} else if err := a.Source.normalize(); err != nil {
		return err
	}
	if err := a.Build.normalize(); err != nil {
		return err
	}
	if a.Compose() {
		a.Preview = nil
	}
	if a.Preview != nil {
		if err := a.Preview.normalize(); err != nil {
			return err
		}
	}
	if a.Compose() {
		return a.Run.normalizeCompose()
	}
	return a.Run.normalize(a.Static())
}

func (s *AppSource) Normalize() error { return s.normalize() }

func (s *AppSource) normalizeImage() error {
	switch s.Trigger {
	case "", "webhook", "branch", "tag":
		s.Trigger = "webhook"
	case "manual":
	default:
		return invalid("spec.source.trigger", "unknown trigger %q", s.Trigger)
	}
	*s = AppSource{Provider: "git", Auth: "none", Trigger: s.Trigger}
	return nil
}

func (s *AppSource) normalize() error {
	s.URL = strings.TrimSpace(s.URL)
	s.Branch = strings.TrimSpace(s.Branch)
	if s.Provider == "" {
		s.Provider = "git"
	}
	switch s.Provider {
	case "github", "gitlab", "gitea", "bitbucket", "git":
	default:
		return invalid("spec.source.provider", "unknown provider %q", s.Provider)
	}
	if s.Auth == "" {
		s.Auth = "key"
	}
	ssh, err := checkURL(s.URL)
	if err != nil {
		return invalid("spec.source.url", "%s", err.Error())
	}
	if host, _ := repoPath(s.URL); s.Provider == "git" && host == "bitbucket.org" {
		s.Provider = "bitbucket"
	}
	switch s.Auth {
	case "key":
		if !ssh {
			return invalid("spec.source.url", "deploy keys need an SSH URL such as git@host:owner/repo.git")
		}
	case "token", "none":
		if ssh {
			return invalid("spec.source.url", "token and public access need an HTTPS URL")
		}
	case AuthGitHubApp:
		if host, repo := repoPath(s.URL); ssh || host != "github.com" || strings.Count(repo, "/") != 1 {
			return invalid("spec.source.url", "the GitHub App needs a https://github.com/owner/repo URL")
		}
		s.Provider = "github"
	default:
		return invalid("spec.source.auth", "unknown auth %q", s.Auth)
	}
	if s.Trigger == "" {
		s.Trigger = "branch"
	}
	switch s.Trigger {
	case "branch", "manual":
		if s.Branch == "" {
			s.Branch = "main"
		}
		if !validRef(s.Branch, false) {
			return invalid("spec.source.branch", "invalid branch name")
		}
	case "tag":
		if s.Branch == "" {
			s.Branch = "v*"
		}
		if !validRef(s.Branch, true) {
			return invalid("spec.source.branch", "invalid tag pattern")
		}
		if _, err := path.Match(s.Branch, "v1"); err != nil {
			return invalid("spec.source.branch", "invalid tag pattern")
		}
	default:
		return invalid("spec.source.trigger", "unknown trigger %q", s.Trigger)
	}
	root, err := cleanRel(s.Root)
	if err != nil {
		return invalid("spec.source.root", "%s", err.Error())
	}
	if strings.Contains(root, ":") {
		return invalid("spec.source.root", "must not contain a colon")
	}
	s.Root = root
	paths := make([]string, 0, len(s.Paths))
	for i, p := range s.Paths {
		c, err := cleanRel(p)
		if err != nil {
			return invalid(fmt.Sprintf("spec.source.paths[%d]", i), "%s", err.Error())
		}
		if c == "" {
			return invalid(fmt.Sprintf("spec.source.paths[%d]", i), "empty path")
		}
		if _, err := path.Match(c, "x"); err != nil {
			return invalid(fmt.Sprintf("spec.source.paths[%d]", i), "invalid pattern")
		}
		if !slices.Contains(paths, c) {
			paths = append(paths, c)
		}
	}
	slices.Sort(paths)
	s.Paths = paths
	if len(paths) == 0 {
		s.Paths = nil
	}
	return nil
}

func (s AppSource) watched() []string {
	if s.Root == "" && len(s.Paths) == 0 {
		return nil
	}
	out := slices.Clone(s.Paths)
	if s.Root != "" && !slices.Contains(out, s.Root) {
		out = append([]string{s.Root}, out...)
	}
	return out
}

func touches(files, watched []string) bool {
	for _, f := range files {
		for _, w := range watched {
			if watches(w, strings.Trim(f, "/")) {
				return true
			}
		}
	}
	return false
}

func watches(w, file string) bool {
	if file == w || strings.HasPrefix(file, w+"/") {
		return true
	}
	if !strings.ContainsAny(w, "*?[") {
		return false
	}
	for p := file; p != "."; p = path.Dir(p) {
		if m, _ := path.Match(w, p); m {
			return true
		}
	}
	return false
}

func skipCI(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "[skip ci]") || strings.Contains(m, "[ci skip]")
}

func checkURL(raw string) (bool, error) {
	if raw == "" {
		return false, errors.New("required")
	}
	if scpRe.MatchString(raw) {
		return true, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false, errors.New("use git@host:owner/repo.git, ssh://host/repo.git or https://host/owner/repo")
	}
	switch u.Scheme {
	case "ssh":
		if _, set := u.User.Password(); set {
			return false, errors.New("use a deploy key, not a password in the URL")
		}
		return true, nil
	case "https":
		if u.User != nil {
			return false, errors.New("put credentials into the token field, not the URL")
		}
		return false, nil
	}
	return false, errors.New("only ssh and https URLs are supported")
}

func cleanRel(p string) (string, error) {
	p = strings.Trim(strings.TrimSpace(p), "/")
	if p == "" || p == "." {
		return "", nil
	}
	c := path.Clean(p)
	if c == ".." || strings.HasPrefix(c, "../") || strings.ContainsAny(c, "\\\x00") {
		return "", errors.New("must stay inside the repository")
	}
	return c, nil
}

func (b *AppBuild) normalize() error {
	switch b.Builder {
	case "":
		b.Builder = "railpack"
	case "railpack", "dockerfile", "static":
	case BuilderCompose:
		return b.normalizeCompose()
	case BuilderImage:
		ref, err := imageRef(b.Image)
		if err != nil {
			return invalid("spec.build.image", "%s", err.Error())
		}
		*b = AppBuild{Builder: BuilderImage, Image: ref}
		return nil
	default:
		return invalid("spec.build.builder", "unknown builder %q", b.Builder)
	}
	b.Compose, b.Profiles = "", nil
	if b.Timeout == 0 {
		b.Timeout = defaultBuildTimeout
	}
	var err error
	if b.Dockerfile, err = cleanRel(b.Dockerfile); err != nil {
		return invalid("spec.build.dockerfile", "%s", err.Error())
	}
	if b.Output, err = cleanRel(b.Output); err != nil {
		return invalid("spec.build.output", "%s", err.Error())
	}
	b.Image = strings.TrimSpace(b.Image)
	if b.Image != "" && !imageRe.MatchString(b.Image) {
		return invalid("spec.build.image", "invalid image reference")
	}
	if b.Target != "" && !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(b.Target) {
		return invalid("spec.build.target", "invalid stage name")
	}
	if strings.ContainsAny(b.Install+b.Command, "\n\r") {
		return invalid("spec.build.command", "commands must be a single line; use && to chain them")
	}
	if b.Builder == "static" {
		if b.Command == "" {
			return invalid("spec.build.command", "the static builder needs a build command, e.g. npm run build")
		}
		if b.Output == "" {
			b.Output = "dist"
		}
		if b.Image == "" {
			b.Image = nodeBuildImage
		}
	}
	return nil
}

func validRef(ref string, glob bool) bool {
	if ref == "" || len(ref) > 200 || !utf8.ValidString(ref) || ref == "@" {
		return false
	}
	if strings.HasPrefix(ref, "-") || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return false
	}
	bad := "~^:?[\\ "
	if !glob {
		bad += "*"
	}
	if strings.ContainsAny(ref, bad) || strings.ContainsFunc(ref, unicode.IsControl) {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validHealthPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, " \t\r\n") {
		return false
	}
	_, err := url.ParseRequestURI(p)
	return err == nil
}

func (r *AppRun) normalize(static bool) error {
	if err := r.normalizeSite(); err != nil {
		return err
	}
	return r.normalizeKind(static)
}

func (r *AppRun) normalizeSite() error {
	r.Domain = strings.ToLower(strings.TrimSpace(r.Domain))
	if r.Domain != "" {
		if !hostname.Valid(r.Domain) || hostname.Wildcard(r.Domain) {
			return invalid("spec.run.domain", "enter a host name such as app.example.com")
		}
	}
	r.Certificate = strings.TrimSpace(r.Certificate)
	if r.Domain == "" {
		r.TLS, r.Certificate = false, ""
	}
	if r.Certificate != "" {
		r.TLS = true
	}
	if r.Keep == 0 {
		r.Keep = defaultKeep
	}
	if r.Keep < 2 {
		return invalid("spec.run.keep", "keep at least 2 releases")
	}
	return nil
}

func (r *AppRun) normalizeKind(static bool) error {
	r.Service, r.Routes, r.ExtVolumes, r.ExtNetworks = "", nil, nil, nil
	if static {
		r.Port, r.Start, r.Release, r.Health, r.HealthTimeout, r.Strategy, r.CPU, r.Memory, r.Drain, r.AutoRollback, r.Runtime, r.Network, r.Volumes = 0, "", "", "", 0, "", 0, 0, 0, false, "", "", nil
		return nil
	}
	r.SPA = false
	if r.Port == 0 {
		return invalid("spec.run.port", "set the port the app listens on")
	}
	if r.Strategy == "" {
		r.Strategy = "zero"
	}
	if r.Drain == 0 {
		r.Drain = defaultDrain
	}
	if strings.ContainsAny(r.Start, "\n\r") {
		return invalid("spec.run.start", "the start command must be a single line")
	}
	r.Release = strings.TrimSpace(r.Release)
	r.Health = strings.TrimSpace(r.Health)
	if r.Health != "" && !validHealthPath(r.Health) {
		return invalid("spec.run.health", "must be a path such as /health")
	}
	if r.HealthTimeout == 0 {
		r.HealthTimeout = defaultHealthTimeout
	}
	if err := r.normalizeNetwork(); err != nil {
		return err
	}
	if r.Memory > 0 && r.Memory < 16 {
		return invalid("spec.run.memory", "at least 16 MiB")
	}
	if err := normalizeVolumes(r.Volumes); err != nil {
		return err
	}
	return nil
}

var volumeNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

func normalizeVolumes(list []AppVolume) error {
	names, paths := map[string]bool{}, map[string]bool{}
	for i := range list {
		v := &list[i]
		field := fmt.Sprintf("spec.run.volumes[%d]", i)
		v.Name = strings.TrimSpace(v.Name)
		if !volumeNameRe.MatchString(v.Name) {
			return invalid(field+".name", "use lowercase letters, digits, dots, dashes and underscores")
		}
		if names[v.Name] {
			return invalid(field+".name", "duplicate volume %s", v.Name)
		}
		names[v.Name] = true
		p := strings.TrimSpace(v.Path)
		if !path.IsAbs(p) || path.Clean(p) == "/" || strings.ContainsAny(p, ":,\n") {
			return invalid(field+".path", "enter an absolute path such as /data")
		}
		v.Path = path.Clean(p)
		if paths[v.Path] {
			return invalid(field+".path", "two volumes use %s", v.Path)
		}
		paths[v.Path] = true
	}
	return nil
}

const (
	BuilderImage   = "image"
	BuilderCompose = "compose"
)

var composeNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)

func (b *AppBuild) normalizeCompose() error {
	file, err := cleanRel(b.Compose)
	if err != nil {
		return invalid("spec.build.compose", "%s", err.Error())
	}
	if file == "" {
		file = "compose.yaml"
	}
	if ext := path.Ext(file); ext != ".yaml" && ext != ".yml" {
		return invalid("spec.build.compose", "must be a .yaml or .yml file")
	}
	profiles := []string{}
	for _, p := range b.Profiles {
		p = strings.TrimSpace(p)
		if p == "" || slices.Contains(profiles, p) {
			continue
		}
		if p != "*" && !composeNameRe.MatchString(p) {
			return invalid("spec.build.profiles", "invalid profile %q", p)
		}
		profiles = append(profiles, p)
	}
	if len(profiles) == 0 {
		profiles = nil
	}
	timeout := b.Timeout
	if timeout == 0 {
		timeout = defaultBuildTimeout
	}
	*b = AppBuild{Builder: BuilderCompose, Compose: file, Profiles: profiles, CPU: b.CPU, Memory: b.Memory, NoCache: b.NoCache, Timeout: timeout}
	return nil
}

func (r *AppRun) normalizeNetwork() error {
	r.Network = strings.TrimSpace(r.Network)
	if r.Network != "" && (!networkRe.MatchString(r.Network) || r.Network == "host" || r.Network == "none") {
		return invalid("spec.run.network", "enter the name of a bridge network")
	}
	return nil
}

var extVolumeRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func extNetworkName(name string) bool {
	return name != "" && !strings.ContainsFunc(name, unicode.IsControl)
}

func normalizeExternal(field string, list []string, valid func(string) bool) ([]string, error) {
	if list == nil {
		return nil, nil
	}
	out := make([]string, 0, len(list))
	for _, name := range list {
		name = strings.TrimSpace(name)
		if len(name) > 255 || !valid(name) {
			return nil, invalid(field, "%q is not a Docker name", name)
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (r *AppRun) normalizeCompose() error {
	if err := r.normalizeSite(); err != nil {
		return err
	}
	if err := r.normalizeExternals(); err != nil {
		return err
	}
	r.Start, r.Release, r.Strategy, r.CPU, r.Memory, r.Drain, r.Volumes, r.SPA = "", "", "recreate", 0, 0, 0, nil, false
	if err := r.normalizeNetwork(); err != nil {
		return err
	}
	r.Service = strings.TrimSpace(r.Service)
	if !composeNameRe.MatchString(r.Service) {
		return invalid("spec.run.service", "choose the service the site sends traffic to")
	}
	if r.Port == 0 {
		return invalid("spec.run.port", "set the port the service listens on inside its container")
	}
	r.Health = strings.TrimSpace(r.Health)
	if r.Health != "" && !validHealthPath(r.Health) {
		return invalid("spec.run.health", "must be a path such as /health")
	}
	if r.HealthTimeout == 0 {
		r.HealthTimeout = defaultHealthTimeout
	}
	seen := map[string]bool{"/": true}
	for i := range r.Routes {
		rt := &r.Routes[i]
		field := fmt.Sprintf("spec.run.routes[%d]", i)
		rt.Path, rt.Service = strings.TrimSpace(rt.Path), strings.TrimSpace(rt.Service)
		if !validHealthPath(rt.Path) || strings.ContainsAny(rt.Path, "?#{};") {
			return invalid(field+".path", "must be a path such as /api/")
		}
		if seen[rt.Path] {
			return invalid(field+".path", "%s is already routed", rt.Path)
		}
		seen[rt.Path] = true
		if !composeNameRe.MatchString(rt.Service) {
			return invalid(field+".service", "choose a service")
		}
		if rt.Port < 1 || rt.Port > 65535 {
			return invalid(field+".port", "set the port the service listens on inside its container")
		}
	}
	return nil
}

func imageRef(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("enter an image such as ghcr.io/acme/shop:1.4")
	}
	named, err := reference.ParseNormalizedNamed(raw)
	if err != nil {
		return "", err
	}
	if _, ok := named.(reference.Digested); ok {
		return "", errors.New("use a tag, not a digest: each deploy pins the digest it pulled")
	}
	return reference.FamiliarString(reference.TagNameOnly(named)), nil
}
