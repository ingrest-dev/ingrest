package vulns

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/upstream"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const TrivyImage = upstream.Trivy

const (
	scanTimeout   = 10 * time.Minute
	dbTimeout     = 15 * time.Minute
	maxReport     = 128 << 20
	minMemory     = 768 << 20
	maxMemory     = 2 << 30
	maxText       = 2000
	trivyParallel = 2
	trivyDBName   = "ingrest-trivy-db"
	hostRoot      = "/host"
)

func CurrentTrivy() string { return components.Image("trivy", TrivyImage) }

func trivyVersion() string { return engine.ImageVersion(CurrentTrivy()) }

type trivyCall struct {
	Name    string
	Image   string
	Dir     string
	Args    []string
	Env     []string
	Mounts  []engine.Mount
	Network bool
}

func scanMemory(total int64) int64 {
	if total <= 0 {
		return maxMemory
	}
	return min(max(total/2, minMemory), maxMemory)
}

type trivyRunner func(ctx context.Context, c trivyCall) (int, []byte, error)

type trivy struct {
	exec         trivyRunner
	cache        string
	work         string
	dockerConfig string
	listOnly     bool
}

var dbSize int64 = 1700 << 20

func (t *trivy) call(args []string, mounts ...engine.Mount) trivyCall {
	env := []string{
		"HOME=" + t.work,
		"TMPDIR=" + t.work,
		"TRIVY_CACHE_DIR=" + t.cache,
		"TRIVY_DISABLE_TELEMETRY=true",
		"TRIVY_SKIP_VERSION_CHECK=true",
		"TRIVY_NO_PROGRESS=true",
		"TRIVY_QUIET=true",
	}
	if t.dockerConfig != "" {
		env = append(env, "DOCKER_CONFIG="+t.dockerConfig)
	}
	base := []engine.Mount{{Source: t.work, Target: t.work}, {Source: t.cache, Target: t.cache}}
	return trivyCall{Dir: t.work, Args: args, Env: env, Mounts: append(base, mounts...)}
}

func (t *trivy) run(ctx context.Context, c trivyCall) error {
	code, out, err := t.exec(ctx, c)
	if err != nil {
		return err
	}
	if code == 0 {
		return nil
	}
	msg := textx.Cut(lastLine(strings.TrimSpace(string(out))), 500)
	if msg == "" {
		return fmt.Errorf("trivy exited with code %d", code)
	}
	return fmt.Errorf("trivy exited with code %d: %s", code, msg)
}

func dockerRunner(rt func(ctx context.Context) (engine.Runtime, error)) trivyRunner {
	return func(ctx context.Context, c trivyCall) (int, []byte, error) {
		r, err := rt(ctx)
		if err != nil {
			return 0, nil, fmt.Errorf("the Trivy scanner runs in a container and needs Docker: %w", err)
		}
		image := c.Image
		if image == "" {
			image = CurrentTrivy()
		}
		var memory int64
		if !c.Network {
			memory = scanMemory(hostres.ReadMemory().Total)
		}
		code, out, err := engine.RunPulled(ctx, r, engine.ContainerSpec{
			Name: c.Name, Image: image, Cmd: c.Args, Env: c.Env, Mounts: c.Mounts, WorkDir: c.Dir,
			NoNetwork: !c.Network, NoNewPrivileges: true, CPUShares: 256, BlkioWeight: 100, Memory: memory,
			Labels: map[string]string{"dev.ingrest.system": "true", "dev.ingrest.component": "trivy"},
		})
		if errors.Is(err, engine.ErrOutOfMemory) {
			return code, out, fmt.Errorf("%w: stopped at %d MiB (half of the server's memory, from %d to %d MiB)", errScanMemory, memory>>20, minMemory>>20, maxMemory>>20)
		}
		return code, out, err
	}
}

type registryLogin struct {
	host, user, pass string
}

func (t *trivy) updateDB(ctx context.Context, force bool, repos []string, logins []registryLogin) error {
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	if force {
		if err := t.expireDB(); err != nil {
			return err
		}
	}
	if len(logins) > 0 {
		dir := filepath.Join(t.work, "docker")
		if err := writeDockerConfig(dir, logins); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		t.dockerConfig = dir
		defer func() { t.dockerConfig = "" }()
	}
	c := t.call([]string{"image", "--download-db-only", "--no-progress", "--db-repository", strings.Join(repos, ",")})
	c.Name, c.Network = trivyDBName, true
	return t.run(ctx, c)
}

func writeDockerConfig(dir string, logins []registryLogin) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	auths := map[string]map[string]string{}
	for _, l := range logins {
		host := l.host
		if host == "docker.io" || host == "index.docker.io" {
			host = "https://index.docker.io/v1/"
		}
		auths[host] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(l.user + ":" + l.pass))}
	}
	raw, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o600)
}

func (t *trivy) expireDB() error {
	path := filepath.Join(t.cache, "db", "metadata.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	past := time.Now().Add(-48 * time.Hour).UTC()
	m["NextUpdate"], m["DownloadedAt"] = past, past
	raw, err = json.Marshal(m)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, raw, 0o600)
}

func (t *trivy) dbMeta() (dbMeta, error) {
	var m dbMeta
	raw, err := os.ReadFile(filepath.Join(t.cache, "db", "metadata.json"))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(raw, &m)
}

func (t *trivy) temp(ext string) string {
	return filepath.Join(t.work, "report-"+strconv.FormatInt(time.Now().UnixNano(), 36)+ext)
}

func (t *trivy) scan(ctx context.Context, mode, dir, keep string) (*report, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	out := t.temp(".json")
	defer os.Remove(out)
	args := append([]string{mode, skipChecks}, offline...)
	args = append(args, "--scanners", t.scanners(), "--list-all-pkgs",
		"--format", "json", "--output", out, "--ignorefile", "",
		"--timeout", scanTimeout.String(), "--parallel", strconv.Itoa(trivyParallel),
	)
	switch mode {
	case "rootfs":
		args = append(args, "--skip-dirs", strings.Join([]string{dir + "/proc", dir + "/sys", dir + "/dev"}, ","), dir)
	case "fs":
		args = append(args, "--include-dev-deps", dir)
	case "image":
		args = append(args, "--cache-backend", "memory", "--input", dir)
	}
	var extra []engine.Mount
	if !t.inWork(dir) {
		extra = append(extra, engine.Mount{Source: dir, Target: dir, ReadOnly: true})
	}
	if err := t.run(ctx, t.call(args, extra...)); err != nil {
		if !t.listOnly && strings.Contains(err.Error(), "Java DB") {
			return t.scanWithoutJavaDB(ctx, mode, dir, keep)
		}
		return nil, err
	}
	r, err := readReport(out)
	if err != nil {
		return nil, err
	}
	if keep != "" {
		if err := storeReport(out, keep); err != nil {
			return nil, err
		}
	}
	return r, nil
}

var offline = []string{"--skip-db-update", "--skip-java-db-update", "--skip-vex-repo-update", "--offline-scan"}

var (
	errScanMemory = errors.New("the scan needs more memory than it may use")
	errReportSize = errors.New("the scan report is too large")
)

const skipChecks = "--skip-check-update"

func (t *trivy) inWork(dir string) bool {
	rel, err := filepath.Rel(t.work, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

func (t *trivy) scanners() string {
	if t.listOnly {
		return ""
	}
	return "vuln"
}

func (t *trivy) scanWithoutJavaDB(ctx context.Context, mode, dir, keep string) (*report, error) {
	if keep == "" {
		keep = t.temp(".keep.json.gz")
		defer os.Remove(keep)
	}
	list := *t
	list.listOnly = true
	if _, err := list.scan(ctx, mode, dir, keep); err != nil {
		return nil, err
	}
	return t.rescan(ctx, keep)
}

func (t *trivy) rescan(ctx context.Context, stored string) (*report, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	orig := t.temp(".json")
	defer os.Remove(orig)
	if err := loadReport(stored, orig); err != nil {
		return nil, err
	}
	prev, err := readReport(orig)
	if err != nil {
		return nil, err
	}
	bom, out := t.temp(".cdx.json"), t.temp(".json")
	defer os.Remove(bom)
	defer os.Remove(out)
	if err := t.run(ctx, t.call([]string{"convert", "--format", "cyclonedx", "--output", bom, orig})); err != nil {
		return nil, err
	}
	args := append([]string{"sbom"}, offline...)
	args = append(args, "--scanners", "vuln", "--list-all-pkgs", "--format", "json", "--output", out, "--ignorefile", "", "--timeout", scanTimeout.String(), bom)
	if err := t.run(ctx, t.call(args)); err != nil {
		return nil, err
	}
	r, err := readReport(out)
	if err != nil {
		return nil, err
	}
	overlay(r, prev)
	return r, nil
}

func readReport(path string) (*report, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxReport {
		return nil, fmt.Errorf("%w: %d MiB, at most %d MiB", errReportSize, fi.Size()>>20, maxReport>>20)
	}
	var r report
	if err := json.NewDecoder(f).Decode(&r); err != nil {
		return nil, fmt.Errorf("parse trivy report: %w", err)
	}
	return &r, nil
}

func pkgKey(r result, p pkgInfo) string {
	target := r.Target
	if r.Class == "os-pkgs" {
		target = ""
	}
	return strings.Join([]string{r.Class, r.Type, target, p.Name, p.Version, p.FilePath}, "\x00")
}

func overlay(r, prev *report) {
	pkgs := map[string]pkgInfo{}
	osTarget := ""
	for _, res := range prev.Results {
		if res.Class == "os-pkgs" {
			osTarget = res.Target
		}
		for _, p := range res.Packages {
			pkgs[pkgKey(res, p)] = p
		}
	}
	for i := range r.Results {
		res := &r.Results[i]
		if res.Class == "os-pkgs" && osTarget != "" {
			res.Target = osTarget
		}
		for j := range res.Packages {
			if p, ok := pkgs[pkgKey(*res, res.Packages[j])]; ok {
				res.Packages[j].Dev, res.Packages[j].Relationship = p.Dev, p.Relationship
			}
		}
	}
}

type dbMeta struct {
	Version      int       `json:"Version"`
	NextUpdate   time.Time `json:"NextUpdate"`
	UpdatedAt    time.Time `json:"UpdatedAt"`
	DownloadedAt time.Time `json:"DownloadedAt"`
}

type report struct {
	Metadata struct {
		OS *struct {
			Family string `json:"Family"`
			Name   string `json:"Name"`
			EOSL   bool   `json:"EOSL"`
		} `json:"OS"`
	} `json:"Metadata"`
	Results []result `json:"Results"`
}

type result struct {
	Target          string    `json:"Target"`
	Class           string    `json:"Class"`
	Type            string    `json:"Type"`
	Packages        []pkgInfo `json:"Packages"`
	Vulnerabilities []vulnRec `json:"Vulnerabilities"`
}

type identifier struct {
	UID  string `json:"UID"`
	PURL string `json:"PURL"`
}

type pkgInfo struct {
	Name         string     `json:"Name"`
	Version      string     `json:"Version"`
	Dev          bool       `json:"Dev"`
	Relationship string     `json:"Relationship"`
	Identifier   identifier `json:"Identifier"`
	FilePath     string     `json:"FilePath"`
}

type cvssEntry struct {
	V2Score   float64 `json:"V2Score"`
	V3Score   float64 `json:"V3Score"`
	V40Score  float64 `json:"V40Score"`
	V3Vector  string  `json:"V3Vector"`
	V40Vector string  `json:"V40Vector"`
}

type vulnRec struct {
	VulnerabilityID  string               `json:"VulnerabilityID"`
	PkgName          string               `json:"PkgName"`
	PkgPath          string               `json:"PkgPath"`
	PkgIdentifier    identifier           `json:"PkgIdentifier"`
	InstalledVersion string               `json:"InstalledVersion"`
	FixedVersion     string               `json:"FixedVersion"`
	Status           string               `json:"Status"`
	Severity         string               `json:"Severity"`
	SeveritySource   string               `json:"SeveritySource"`
	PrimaryURL       string               `json:"PrimaryURL"`
	Title            string               `json:"Title"`
	Description      string               `json:"Description"`
	CVSS             map[string]cvssEntry `json:"CVSS"`
	PublishedDate    *time.Time           `json:"PublishedDate"`
}

func (v vulnRec) severity() string {
	if s := strings.ToLower(v.Severity); slices.Contains(severities, s) {
		return s
	}
	return "unknown"
}

func (v vulnRec) score() (float64, string) {
	order := []string{v.SeveritySource, "nvd", "ghsa"}
	for k := range v.CVSS {
		order = append(order, k)
	}
	for _, k := range order {
		c, ok := v.CVSS[k]
		if !ok {
			continue
		}
		switch {
		case c.V40Score > 0:
			return c.V40Score, c.V40Vector
		case c.V3Score > 0:
			return c.V3Score, c.V3Vector
		case c.V2Score > 0:
			return c.V2Score, ""
		}
	}
	return 0, ""
}
