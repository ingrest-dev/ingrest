package apps

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/distribution/reference"
	"github.com/moby/moby/client"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	composeMetaFile   = "release.json"
	composeRendered   = "compose.yml"
	LabelAppName      = "dev.ingrest.app.name"
	composeLogsOnFail = "30"
	appNetwork        = "ingrest-network"
)

type composeBuild struct {
	source  string
	loaded  string
	code    string
	dir     string
	file    string
	project *types.Project
	images  map[string]string
	built   []string
}

type composeMeta struct {
	Project string            `json:"project"`
	Code    string            `json:"code"`
	Source  string            `json:"source"`
	Dir     string            `json:"dir"`
	File    string            `json:"file"`
	Images  map[string]string `json:"images"`
	Built   []string          `json:"built,omitempty"`
	Ports   map[string]int    `json:"ports"`
	Web     string            `json:"web"`
	Routes  map[string]string `json:"routes,omitempty"`
}

func ComposeProject(app string) string { return "ingrest-app-" + app }

func portKey(service string, port int) string { return service + ":" + strconv.Itoa(port) }

func (s *Service) composeDir(appID string, seq int64) string {
	return filepath.Join(s.deps.Data, "apps", appID, "compose", strconv.FormatInt(seq, 10))
}

func (s *Service) appFiles(name string) string { return filepath.Join(s.deps.AppsRoot, name) }

func (d *deployRun) composeEnv() map[string]string {
	env := map[string]string{}
	for _, e := range d.env {
		env[e.Key] = e.Value
	}
	return env
}

const maxRepoFile = 16 << 20

var errTooLarge = fmt.Errorf("larger than %d MiB", maxRepoFile>>20)

func readRepoFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxRepoFile+1))
	if err == nil && len(raw) > maxRepoFile {
		err = fmt.Errorf("%s: %w", filepath.Base(p), errTooLarge)
	}
	return raw, err
}

func loadComposeAt(ctx context.Context, name, code, dir, file string, env map[string]string, profiles []string, loaded func(string)) (*types.Project, error) {
	raw, err := readRepoFile(filepath.Join(dir, file))
	if err != nil {
		return nil, err
	}
	dotenv, err := readRepoFile(filepath.Join(dir, ".env"))
	if errors.Is(err, errTooLarge) {
		return nil, err
	}
	if err == nil {
		repo, err := compose.ParseEnv(string(dotenv))
		if err != nil {
			return nil, fmt.Errorf(".env: %w", err)
		}
		maps.Copy(repo, env)
		env = repo
	}
	p, err := compose.Load(ctx, compose.Source{Name: ComposeProject(name), Dir: dir, Root: code, File: file, Content: string(raw), Env: env, Profiles: profiles, Loaded: loaded})
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (d *deployRun) buildCompose(ctx context.Context) error {
	s := d.s
	srcRoot := filepath.Join(d.workdir, "src", filepath.FromSlash(d.spec.Source.Root))
	rel := filepath.FromSlash(d.spec.Build.Compose)
	if fi, err := os.Stat(filepath.Join(srcRoot, rel)); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s was not found in the repository", path.Join(d.spec.Source.Root, d.spec.Build.Compose))
	}
	if err := mkdirReadable(filepath.Dir(s.deps.AppsRoot), s.deps.AppsRoot); err != nil {
		return err
	}
	base := filepath.Join(s.appFiles(d.app.Name), "releases")
	if err := mkdirReadable(s.deps.AppsRoot, base); err != nil {
		return err
	}
	name := fmt.Sprintf("%d-%s", d.rel.Seq, short(d.rel.CommitSha))
	tmp := filepath.Join(base, "."+name)
	_ = os.RemoveAll(tmp)
	if err := moveTree(srcRoot, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.RemoveAll(filepath.Join(tmp, ".git")); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	final := filepath.Join(base, name)
	if err := publishTree(tmp, final); err != nil {
		return err
	}
	d.logf("Release files stored in %s", final)
	done := false
	defer func() {
		if !done {
			d.dropComposeBuild(final)
		}
	}()
	cb := &composeBuild{code: final, dir: filepath.Join(final, filepath.Dir(rel)), file: filepath.Base(rel), images: map[string]string{}}
	d.compose = cb
	files := []string{filepath.Join(cb.dir, cb.file), filepath.Join(cb.dir, ".env")}
	p, err := loadComposeAt(ctx, d.app.Name, cb.code, cb.dir, cb.file, d.composeEnv(), d.spec.Build.Profiles, func(f string) { files = append(files, f) })
	if err != nil {
		return err
	}
	cb.project = p
	for _, svcs := range []types.Services{p.Services, p.DisabledServices} {
		for _, svc := range svcs {
			for _, f := range svc.EnvFiles {
				files = append(files, f.Path)
			}
		}
	}
	cb.source = filepath.Join(s.deps.Data, "apps", d.app.ID, "source", name)
	if err := snapshotSource(cb.code, cb.source, files); err != nil {
		return fmt.Errorf("keep the compose files: %w", err)
	}
	if err := checkComposeServices(p, d.spec.Run, cb.code); err != nil {
		return err
	}
	if err := d.checkHostReach(p, cb.code, cb.code, filepath.Join(cb.dir, cb.file)); err != nil {
		return err
	}
	if err := d.checkSubnets(p); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		if b := p.Services[name].Build; b != nil && len(b.Platforms) > 0 {
			d.logf("warning: %s: build platforms are ignored, the image is built for this server", name)
		}
	}
	rt, err := s.runtimeOf(ctx, d.spec.Run.Runtime)
	if err != nil {
		return err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return err
	}
	if err := d.buildComposeImages(ctx, cli, rt.Name()); err != nil {
		return err
	}
	if err := d.pullComposeImages(ctx, cli, rt.Name()); err != nil {
		return err
	}
	if s.deps.CheckImage != nil {
		for _, svc := range slices.Sorted(maps.Keys(cb.images)) {
			if err := s.deps.CheckImage(ctx, d.logf, rt.Name(), cb.images[svc], d.app.Name+"/"+svc); err != nil {
				return err
			}
		}
	}
	done = true
	return nil
}

func (d *deployRun) dropComposeBuild(code string) {
	_ = os.RemoveAll(code)
	if d.compose != nil && d.compose.source != "" {
		_ = os.RemoveAll(d.compose.source)
	}
	if d.compose == nil || len(d.compose.built) == 0 {
		return
	}
	cli, err := d.composeClient(context.Background())
	if err != nil {
		return
	}
	for _, img := range d.compose.built {
		removeImage(context.Background(), cli, img, d.logf)
	}
}

func checkComposeServices(p *types.Project, run AppRun, code string) error {
	if _, ok := p.Services[run.Service]; !ok {
		return invalid("spec.run.service", "service %s is not in the compose file with the chosen profiles", run.Service)
	}
	for i, r := range run.Routes {
		if _, ok := p.Services[r.Service]; !ok {
			return invalid(fmt.Sprintf("spec.run.routes[%d].service", i), "service %s is not in the compose file with the chosen profiles", r.Service)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		b := p.Services[name].Build
		if b == nil {
			continue
		}
		if strings.Contains(b.Context, "://") || strings.HasPrefix(b.Context, "git@") {
			return fmt.Errorf("service %s: build contexts from a URL are not supported, keep the context in the repository", name)
		}
		if len(b.SSH) > 0 {
			return fmt.Errorf("service %s: build ssh is not supported", name)
		}
		inside := func(f string) bool {
			_, ok := within(code, f)
			return ok
		}
		if !inside(b.Context) {
			return fmt.Errorf("service %s: the build context must be a directory in the repository", name)
		}
		if df := b.Dockerfile; b.DockerfileInline == "" && df != "" {
			if !filepath.IsAbs(df) {
				df = filepath.Join(b.Context, df)
			}
			if !inside(df) {
				return fmt.Errorf("service %s: the Dockerfile must be in the repository", name)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(b.AdditionalContexts)) {
			if v := b.AdditionalContexts[k]; strings.Contains(v, "://") || strings.HasPrefix(v, "service:") || !inside(v) {
				return fmt.Errorf("service %s: additional context %s must be a directory in the repository", name, k)
			}
		}
		for _, ref := range b.Secrets {
			if sec, ok := p.Secrets[ref.Source]; ok && sec.File != "" && !inside(sec.File) {
				return fmt.Errorf("service %s: build secret %s must be a file in the repository or an environment variable", name, ref.Source)
			}
		}
	}
	return nil
}

func serviceTag(app, service string, seq int64, sha string) string {
	name := strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(service)), "-")
	return fmt.Sprintf("ingrest-app/%s-%s:%d-%s", app, name, seq, short(sha))
}

func (d *deployRun) buildComposeImages(ctx context.Context, cli *client.Client, runtime string) error {
	s, cb := d.s, d.compose
	var names []string
	for _, name := range slices.Sorted(maps.Keys(cb.project.Services)) {
		if cb.project.Services[name].Build != nil {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	if err := d.waitBuildSlot(ctx); err != nil {
		return err
	}
	defer s.releaseBuilder()
	limit := time.Duration(d.spec.Build.Timeout) * time.Minute
	bctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	b, err := s.ensureBuilder(bctx, d.logf)
	if err != nil {
		return err
	}
	if err := b.limit(bctx, d.spec.Build.CPU, d.spec.Build.Memory); err != nil {
		d.logf("warning: build limits were not applied: %v", err)
	}
	for _, name := range names {
		svc := cb.project.Services[name]
		tag := serviceTag(d.app.Name, name, d.rel.Seq, d.rel.CommitSha)
		d.logf("Building service %s", name)
		req := d.buildRequest(svc.Build.Context)
		req.image, req.roots = tag, []string{s.appFiles(d.app.Name)}
		req.service = &composeService{name: name, build: svc.Build, secrets: cb.project.Secrets, env: cb.project.Environment}
		err := s.build(bctx, b, req, func(r io.Reader) error {
			res, err := cli.ImageLoad(bctx, r, client.ImageLoadWithQuiet(true))
			if err != nil {
				return fmt.Errorf("load image into %s: %w", runtime, err)
			}
			defer func() { _ = res.Close() }()
			return engine.DrainJSON(res)
		})
		if err != nil {
			return timedOut(bctx, ctx, "the build", limit, fmt.Errorf("service %s: %w", name, err))
		}
		image, err := loadedImage(ctx, cli, tag)
		if err != nil {
			return err
		}
		cb.images[name] = image
		cb.built = append(cb.built, image)
		d.logf("Image %s loaded into %s", image, runtime)
	}
	return nil
}

func (d *deployRun) pullComposeImages(ctx context.Context, cli *client.Client, runtime string) error {
	s, cb := d.s, d.compose
	pulled := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(cb.project.Services)) {
		svc := cb.project.Services[name]
		if svc.Build != nil {
			continue
		}
		if svc.Image == "" {
			return fmt.Errorf("service %s has neither image nor build", name)
		}
		if pin, ok := pulled[svc.Image]; ok {
			cb.images[name] = pin
			continue
		}
		named, err := reference.ParseNormalizedNamed(svc.Image)
		if err != nil {
			return fmt.Errorf("service %s: %w", name, err)
		}
		if svc.PullPolicy == types.PullPolicyNever {
			ins, err := cli.ImageInspect(ctx, svc.Image)
			if err != nil {
				return fmt.Errorf("service %s: pull_policy never and %s is not on %s", name, svc.Image, runtime)
			}
			cb.images[name], pulled[svc.Image] = ins.ID, ins.ID
			continue
		}
		auth, cred, err := s.registryAuth(ctx, svc.Image)
		if err != nil {
			return err
		}
		if cred != nil {
			d.logf("Using credentials for %s", cred.Host)
		}
		unlock := s.lockPull(runtime + " " + named.Name())
		d.logf("Pulling %s for %s", svc.Image, name)
		pctx, cancel := context.WithTimeout(ctx, pullTimeout)
		streamed, err := pull(pctx, cli, svc.Image, auth, d.logf)
		cancel()
		if err != nil {
			unlock()
			err = timedOut(pctx, ctx, "the pull", pullTimeout, fmt.Errorf("pull %s: %w", svc.Image, err))
			if ctx.Err() != nil {
				return err
			}
			ins, ierr := cli.ImageInspect(ctx, svc.Image)
			if ierr != nil {
				return err
			}
			d.logf("warning: %v; using %s already on %s", err, ins.ID, runtime)
			cb.images[name], pulled[svc.Image] = ins.ID, ins.ID
			continue
		}
		ins, err := cli.ImageInspect(ctx, svc.Image)
		unlock()
		if err != nil {
			return err
		}
		pin := ""
		if dg, ok := named.(reference.Digested); ok {
			pin, _ = digestHex(dg.Digest().String())
		}
		sha, err := pulledDigest(named, ins.RepoDigests, streamed, pin)
		if err != nil {
			return fmt.Errorf("service %s: %w", name, err)
		}
		ref := named.Name() + "@sha256:" + sha
		cb.images[name], pulled[svc.Image] = ref, ref
		d.logf("Service %s: %s", name, ref)
	}
	return nil
}

func moveTree(from, to string) error {
	const dirMode os.FileMode = 0o755
	if err := os.Rename(from, to); err == nil {
		return os.Chmod(to, dirMode)
	}
	return copyTree(from, to)
}

func copyTree(from, to string) error {
	src, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	return copyRoot(src, to)
}

func copyRoot(src *os.Root, to string) error {
	const dirMode os.FileMode = 0o755
	if err := os.MkdirAll(to, dirMode); err != nil {
		return err
	}
	if err := os.Chmod(to, dirMode); err != nil {
		return err
	}
	dst, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	return copyInto(src, dst)
}

func copyInto(src, dst *os.Root) error {
	const dirMode os.FileMode = 0o755
	return fs.WalkDir(src.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == "." {
			return err
		}
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			target, err := src.Readlink(p)
			if err != nil {
				return err
			}
			return dst.Symlink(target, p)
		case e.IsDir():
			if err := dst.Mkdir(p, dirMode); err != nil {
				return err
			}
			return dst.Chmod(p, dirMode)
		case e.Type().IsRegular():
			info, err := e.Info()
			if err != nil {
				return err
			}
			in, err := src.Open(p)
			if err != nil {
				return err
			}
			defer func() { _ = in.Close() }()
			mode := info.Mode().Perm() | 0o644
			out, err := dst.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			return copyData(out, in, mode)
		}
		return nil
	})
}

func copyData(out *os.File, in io.Reader, mode os.FileMode) error {
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Chmod(mode); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyNew(in io.Reader, to string, mode os.FileMode) error {
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	return copyData(out, in, mode)
}

type composeOwner struct {
	path     string
	uid, gid int
}

type renderInput struct {
	appID, appName string
	code, shared   string
	loaded         string
	composeFile    string
	images         map[string]string
	ports          map[string]int
	network        string
}

type rendered struct {
	yaml     []byte
	seeds    []string
	owners   []composeOwner
	warnings []string
	web      map[string]string
}

func within(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

func under(root, p string) bool {
	rel, ok := within(root, p)
	return ok && rel != "."
}

func removable(root, p string) bool {
	realRoot, okRoot := resolvePath(root)
	real, ok := resolvePath(p)
	return under(root, p) && okRoot && ok && under(realRoot, real)
}

func codeMount(v types.ServiceVolumeConfig, composeFile string) bool {
	_, ok := within(v.Source, composeFile)
	return ok
}

func renderCompose(src *types.Project, in renderInput) (*rendered, error) {
	p, err := src.WithServicesEnvironmentResolved(true)
	if err != nil {
		return nil, err
	}
	if in.loaded != "" && in.loaded != in.code {
		move := func(f string) string {
			if rel, ok := within(in.loaded, f); ok && f != "" {
				return filepath.Join(in.code, rel)
			}
			return f
		}
		for name, sec := range p.Secrets {
			sec.File = move(sec.File)
			p.Secrets[name] = sec
		}
		for name, cfg := range p.Configs {
			cfg.File = move(cfg.File)
			p.Configs[name] = cfg
		}
		for name, vol := range p.Volumes {
			if dev, ok := vol.DriverOpts["device"]; ok {
				opts := maps.Clone(vol.DriverOpts)
				opts["device"] = move(dev)
				vol.DriverOpts = opts
				p.Volumes[name] = vol
			}
		}
		for name, svc := range p.Services {
			for i, v := range svc.Volumes {
				if v.Type == types.VolumeTypeBind {
					svc.Volumes[i].Source = move(v.Source)
				}
			}
			if svc.LabelFiles != nil {
				labels := make([]string, len(svc.LabelFiles))
				for i, f := range svc.LabelFiles {
					labels[i] = move(f)
				}
				svc.LabelFiles = labels
			}
			p.Services[name] = svc
		}
	}
	oneShot := map[string]bool{}
	for _, svc := range p.Services {
		for dep, d := range svc.DependsOn {
			if d.Condition == types.ServiceConditionCompletedSuccessfully {
				oneShot[dep] = true
			}
		}
	}
	shared := map[string]bool{}
	for _, svc := range p.Services {
		for _, v := range svc.Volumes {
			if v.Type != types.VolumeTypeBind || v.ReadOnly || codeMount(v, in.composeFile) {
				continue
			}
			if rel, ok := within(in.code, v.Source); ok && rel != "." {
				shared[rel] = true
			}
		}
	}
	out := &rendered{web: map[string]string{}}
	owners := map[string]composeOwner{}
	mixed := map[string]bool{}
	own := func(path string, user string) {
		uid, gid, ok := compose.NumericUser(user)
		if !ok {
			return
		}
		o := composeOwner{path: path, uid: uid, gid: gid}
		if prev, seen := owners[path]; seen && prev != o {
			mixed[path] = true
		}
		owners[path] = o
	}
	sharedList := slices.Sorted(maps.Keys(shared))
	services := types.Services{}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		svc := p.Services[name]
		var vols []types.ServiceVolumeConfig
		for _, v := range svc.Volumes {
			if v.Type != types.VolumeTypeBind {
				vols = append(vols, v)
				continue
			}
			rel, inside := within(in.code, v.Source)
			if !inside {
				out.warnings = append(out.warnings, fmt.Sprintf("%s mounts %s from the host", name, v.Source))
				vols = append(vols, v)
				continue
			}
			if shared[rel] {
				v.Source = filepath.Join(in.shared, rel)
				if !v.ReadOnly {
					own(v.Source, svc.User)
				}
				vols = append(vols, v)
				continue
			}
			vols = append(vols, v)
			if !v.ReadOnly {
				own(v.Source, svc.User)
			}
			for _, sp := range sharedList {
				inner, ok := within(v.Source, filepath.Join(in.code, sp))
				if !ok || inner == "." {
					continue
				}
				vols = append(vols, types.ServiceVolumeConfig{Type: types.VolumeTypeBind, Source: filepath.Join(in.shared, sp), Target: path.Join(v.Target, filepath.ToSlash(inner)), ReadOnly: v.ReadOnly, Bind: &types.ServiceVolumeBind{CreateHostPath: true}})
			}
		}
		svc.Volumes = vols
		if img, ok := in.images[name]; ok {
			svc.Image = img
			svc.Build = nil
			svc.PullPolicy = types.PullPolicyNever
		}
		if svc.Labels == nil {
			svc.Labels = types.Labels{}
		}
		svc.Profiles = nil
		if svc.Restart == "" && (svc.Deploy == nil || svc.Deploy.RestartPolicy == nil) {
			svc.Restart = types.RestartPolicyUnlessStopped
			if oneShot[name] {
				svc.Restart = types.RestartPolicyNo
			}
		}
		svc.Labels[LabelApp] = in.appID
		svc.Labels[LabelAppName] = in.appName
		if svc.Logging == nil {
			if lc := engine.LogConfig(); lc.Type != "" {
				svc.Logging = &types.LoggingConfig{Driver: lc.Type, Options: lc.Config}
			}
		}
		if in.network != "" && svc.NetworkMode == "" {
			if len(svc.Networks) == 0 {
				svc.Networks = map[string]*types.ServiceNetworkConfig{"default": nil}
			}
			svc.Networks[appNetwork] = nil
		}
		for _, key := range slices.Sorted(maps.Keys(in.ports)) {
			svcName, port, _ := strings.Cut(key, ":")
			if svcName != name {
				continue
			}
			target, err := strconv.ParseUint(port, 10, 32)
			if err != nil {
				return nil, err
			}
			svc.Ports = append(svc.Ports, types.ServicePortConfig{HostIP: "127.0.0.1", Published: strconv.Itoa(in.ports[key]), Target: uint32(target), Protocol: "tcp", Mode: "ingress"})
			out.web[key] = "127.0.0.1:" + strconv.Itoa(in.ports[key])
		}
		services[name] = svc
	}
	p.Services = services
	if in.network != "" {
		if _, ok := p.Networks[appNetwork]; ok {
			return nil, fmt.Errorf("the compose file declares the network %s, which the panel adds for the app network; rename it", appNetwork)
		}
		if p.Networks == nil {
			p.Networks = types.Networks{}
		}
		if _, ok := p.Networks["default"]; !ok {
			p.Networks["default"] = types.NetworkConfig{Name: p.Name + "_default"}
		}
		p.Networks[appNetwork] = types.NetworkConfig{Name: in.network, External: true}
	}
	p.DisabledServices = types.Services{}
	out.seeds = sharedList
	for _, path := range slices.Sorted(maps.Keys(owners)) {
		if mixed[path] {
			out.warnings = append(out.warnings, fmt.Sprintf("%s: services run as different users, the owner stays as it is", path))
			continue
		}
		out.owners = append(out.owners, owners[path])
	}
	raw, err := p.MarshalYAML()
	if err != nil {
		return nil, err
	}
	out.yaml = bytes.ReplaceAll(raw, []byte("$"), []byte("$$"))
	return out, nil
}

func containerOf(p *types.Project, service string) string {
	if svc, ok := p.Services[service]; ok && svc.ContainerName != "" {
		return svc.ContainerName
	}
	return p.Name + "-" + service + "-1"
}

func (s *Service) seedShared(code, shared string, seeds []string) error {
	if len(seeds) == 0 {
		return nil
	}
	src, err := os.OpenRoot(code)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(shared)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	for _, rel := range seeds {
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("%s is outside the shared directory", rel)
		}
		if link, err := compose.LinkIn(dst, rel); err != nil || link != "" {
			return cmp.Or(err, linkErr(filepath.Join(shared, link)))
		}
		if _, err := dst.Lstat(rel); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("shared %s: %w", rel, err)
		}
		if err := mkdirReadableIn(dst, filepath.Dir(rel)); err != nil {
			return err
		}
		fi, err := src.Lstat(rel)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := mkdirReadableIn(dst, rel); err != nil {
				return err
			}
		case err != nil:
			return err
		case fi.IsDir():
			if err := mkdirReadableIn(dst, rel); err != nil {
				return err
			}
			if err := copySub(src, dst, rel); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			in, err := src.Open(rel)
			if err != nil {
				return err
			}
			mode := fi.Mode().Perm() | 0o644
			out, err := dst.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err == nil {
				err = copyData(out, in, mode)
			}
			_ = in.Close()
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is not a file or a directory", rel)
		}
	}
	return nil
}

func copySub(src, dst *os.Root, rel string) error {
	from, err := src.OpenRoot(rel)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	to, err := dst.OpenRoot(rel)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	return copyInto(from, to)
}

func mkdirReadableIn(root *os.Root, rel string) error {
	const mode os.FileMode = 0o755
	if rel == "." {
		return nil
	}
	if err := root.MkdirAll(rel, mode); err != nil {
		return err
	}
	for d := rel; d != "." && d != string(filepath.Separator); d = filepath.Dir(d) {
		if err := root.Chmod(d, mode); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyComposeOwners(runtime, base string, owners []composeOwner, logf func(string, ...any)) {
	if s.chown == nil || len(owners) == 0 {
		return
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		logf("warning: owners not set: %v", err)
		return
	}
	defer func() { _ = root.Close() }()
	for _, o := range owners {
		rel, ok := within(base, o.path)
		if !ok {
			continue
		}
		uid, gid, err := compose.HostOwner(runtime, o.uid, o.gid)
		if err == nil {
			var changed bool
			if changed, err = compose.ApplyOwner(root, rel, uid, gid, s.chown); changed && err == nil {
				logf("%s: owner set for container user %d:%d", rel, o.uid, o.gid)
			}
		}
		if err != nil {
			logf("warning: %s: owner not set: %v", rel, err)
		}
	}
}

func readComposeMeta(dir string) (*composeMeta, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, composeMetaFile))
	if err != nil {
		return nil, nil, err
	}
	var m composeMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, err
	}
	file, err := os.ReadFile(filepath.Join(dir, composeRendered))
	if err != nil {
		return nil, nil, err
	}
	return &m, file, nil
}

func writeComposeRelease(dir string, m composeMeta, file []byte) error {
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, composeMetaFile), raw, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, composeRendered), file, 0o600)
}

var errBindLink = errors.New("containers of the app may have replaced it, put a real file or directory there and deploy again")

func linkErr(p string) error { return fmt.Errorf("%s is a symlink: %w", p, errBindLink) }

func bindSources(file []byte) ([]string, error) {
	var f struct {
		Services map[string]struct {
			Volumes []struct {
				Type   string `yaml:"type"`
				Source string `yaml:"source"`
			} `yaml:"volumes"`
			LabelFiles []string `yaml:"label_file"`
		} `yaml:"services"`
		Volumes map[string]struct {
			DriverOpts map[string]string `yaml:"driver_opts"`
		} `yaml:"volumes"`
		Secrets map[string]struct {
			File string `yaml:"file"`
		} `yaml:"secrets"`
		Configs map[string]struct {
			File string `yaml:"file"`
		} `yaml:"configs"`
	}
	if err := yaml.Unmarshal(file, &f); err != nil {
		return nil, err
	}
	var out []string
	for _, svc := range f.Services {
		for _, v := range svc.Volumes {
			if v.Type == types.VolumeTypeBind {
				out = append(out, v.Source)
			}
		}
		out = append(out, svc.LabelFiles...)
	}
	for _, v := range f.Volumes {
		out = append(out, v.DriverOpts["device"])
	}
	for _, sec := range f.Secrets {
		out = append(out, sec.File)
	}
	for _, cfg := range f.Configs {
		out = append(out, cfg.File)
	}
	for i, p := range out {
		out[i] = strings.ReplaceAll(p, "$$", "$")
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(p string) bool { return !filepath.IsAbs(p) }), nil
}

func checkBinds(shared, code string, paths []string) error {
	root, err := os.OpenRoot(shared)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if root != nil {
		defer func() { _ = root.Close() }()
	}
	realCode, _ := resolvePath(code)
	release := &hostPaths{code: code, disk: code, realDisk: realCode}
	for _, p := range paths {
		if rel, ok := within(shared, p); ok && root != nil {
			link, err := compose.LinkIn(root, rel)
			if err != nil {
				return err
			}
			if link != "" {
				return linkErr(filepath.Join(shared, link))
			}
		} else if _, ok := within(code, p); ok && !release.inRepo(p) {
			return fmt.Errorf("%s leads outside the release: %w", p, errBindLink)
		}
	}
	return nil
}

func (s *Service) settleBinds(ctx context.Context, rt engine.Runtime, app db.App, m *composeMeta, file []byte, out io.Writer) (undo func(), err error) {
	undo = func() {}
	paths, err := bindSources(file)
	if err != nil {
		return undo, fmt.Errorf("read the mounts of the release: %w", err)
	}
	files, shared := s.appFiles(app.Name), filepath.Join(s.appFiles(app.Name), "shared")
	check := func(paths []string) error {
		return checkBinds(shared, m.Code, slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !under(files, p) }))
	}
	paths = slices.DeleteFunc(paths, func(p string) bool { return !under(files, p) })
	if err := check(paths); err != nil {
		return undo, err
	}
	stopped, err := compose.StopWriters(ctx, out, rt, m.Project, paths)
	undo = func() { stopped.Restart(ctx, check) }
	if err != nil || !stopped.Any() {
		return undo, err
	}
	return undo, check(paths)
}

func (s *Service) composeRun(ctx context.Context, app db.App, run AppRun, m *composeMeta, file []byte, out io.Writer, args ...string) error {
	if s.deps.Compose == nil {
		return errors.New("docker compose is not available")
	}
	rt, err := s.runtimeOf(ctx, run.Runtime)
	if err != nil {
		return err
	}
	var auths []compose.RegistryAuth
	if s.deps.Registries != nil {
		if auths, err = s.deps.Registries(ctx); err != nil {
			return err
		}
	}
	cred, err := compose.Cred(run.Runtime)
	if err != nil {
		return err
	}
	dir := m.Dir
	if fi, err := os.Stat(dir); dir == "" || err != nil || !fi.IsDir() {
		dir = "/"
	}
	undo := func() {}
	if len(args) > 0 && args[0] == "up" {
		compose.DropInterrupted(ctx, out, rt, m.Project, "", stopGraces(file))
		if !run.HostAccess || app.ParentID != "" {
			if undo, err = s.settleBinds(ctx, rt, app, m, file, out); err != nil {
				undo()
				return err
			}
		}
	}
	err = s.deps.Compose.Run(ctx, compose.Invocation{Project: m.Project, Dir: dir, File: composeRendered, Stdin: file, EnvFile: os.DevNull, Socket: rt.Socket(), Auths: auths, Args: args, Out: out, Cred: cred})
	if err != nil {
		undo()
	}
	return err
}

func stopGraces(file []byte) map[string]time.Duration {
	var f struct {
		Services map[string]struct {
			StopGracePeriod string `yaml:"stop_grace_period"`
		} `yaml:"services"`
	}
	stops := map[string]time.Duration{}
	if yaml.Unmarshal(file, &f) != nil {
		return stops
	}
	for name, sv := range f.Services {
		if d, err := time.ParseDuration(sv.StopGracePeriod); err == nil {
			stops[name] = d
		}
	}
	return stops
}

type logLines struct{ logf func(string, ...any) }

func (l logLines) Write(p []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(p), "\r\n"), "\n") {
		l.logf("%s", strings.TrimRight(line, "\r"))
	}
	return len(p), nil
}

func (d *deployRun) composeOut() io.Writer { return logLines{d.logf} }

func (d *deployRun) activateCompose(ctx context.Context, prev *db.AppRelease) error {
	s := d.s
	cb := d.compose
	if d.rel.SourceRelease != "" {
		var err error
		if cb, err = d.reloadCompose(ctx); err != nil {
			return err
		}
	}
	if cb == nil {
		return errors.New("nothing was built")
	}
	recorded := false
	if d.rel.SourceRelease == "" {
		defer func() {
			if !recorded {
				d.dropComposeBuild(cb.code)
			}
		}()
	}
	ports := map[string]int{}
	var prevPorts map[string]int
	if prev != nil && prev.Path != "" {
		if pm, _, err := readComposeMeta(prev.Path); err == nil {
			prevPorts = pm.Ports
		}
	}
	want := []string{portKey(d.spec.Run.Service, d.spec.Run.Port)}
	for _, r := range d.spec.Run.Routes {
		want = append(want, portKey(r.Service, r.Port))
	}
	for _, k := range want {
		if _, ok := ports[k]; ok {
			continue
		}
		if p, ok := prevPorts[k]; ok {
			ports[k] = p
			continue
		}
		p, err := s.freePort(ctx)
		if err != nil {
			return err
		}
		defer s.releasePort(p)
		ports[k] = p
	}
	sharedDir := filepath.Join(s.appFiles(d.app.Name), "shared")
	r, err := renderCompose(cb.project, renderInput{appID: d.app.ID, appName: d.app.Name, code: cb.code, loaded: cb.loaded, shared: sharedDir, composeFile: filepath.Join(cb.dir, cb.file), images: cb.images, ports: ports, network: d.spec.Run.Network})
	if err != nil {
		return fmt.Errorf("render compose: %w", err)
	}
	for _, w := range r.warnings {
		d.logf("warning: %s", w)
	}
	if err := mkdirReadable(s.deps.AppsRoot, sharedDir); err != nil {
		return err
	}
	if err := s.seedShared(cb.code, sharedDir, r.seeds); err != nil {
		return fmt.Errorf("shared folders: %w", err)
	}
	s.applyComposeOwners(d.spec.Run.Runtime, s.appFiles(d.app.Name), r.owners, d.logf)
	routes := map[string]string{}
	for _, rt := range d.spec.Run.Routes {
		routes[rt.Path] = r.web[portKey(rt.Service, rt.Port)]
	}
	m := &composeMeta{Project: cb.project.Name, Code: cb.code, Source: cb.source, Dir: cb.dir, File: cb.file, Images: cb.images, Built: cb.built, Ports: ports, Web: containerOf(cb.project, d.spec.Run.Service), Routes: routes}
	file := r.yaml
	dir := s.composeDir(d.app.ID, d.rel.Seq)
	if err := writeComposeRelease(dir, *m, file); err != nil {
		return err
	}
	addr := "127.0.0.1:" + strconv.Itoa(m.Ports[portKey(d.spec.Run.Service, d.spec.Run.Port)])
	if err := s.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Path: dir, Container: m.Web, Address: addr, ID: d.rel.ID}); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	recorded = true
	d.rel.Path, d.rel.Container, d.rel.Address = dir, m.Web, addr
	wait := d.spec.Run.HealthTimeout
	out := d.composeOut()
	d.logf("$ docker compose up")
	err = s.composeRun(ctx, d.app, d.spec.Run, m, file, out, "up", "--detach", "--remove-orphans", "--no-build", "--pull", "never", "--wait", "--wait-timeout", strconv.Itoa(wait))
	if err == nil {
		var cli *client.Client
		if cli, err = d.composeClient(ctx); err == nil {
			err = d.waitHealthy(ctx, cli, m.Web, addr)
		}
	}
	bctx := context.WithoutCancel(ctx)
	if err != nil {
		_ = s.composeRun(bctx, d.app, d.spec.Run, m, file, out, "logs", "--no-color", "--tail", composeLogsOnFail)
		if errors.Is(err, errBindLink) {
			d.startPrevious(bctx, prev, out)
		} else {
			d.rollbackCompose(bctx, prev, out)
		}
		return err
	}
	if err := d.ensureSite(bctx, SiteRef{Address: addr, Routes: siteRoutes(m.Routes)}); err != nil {
		return d.undoCompose(bctx, prev, out, err)
	}
	if err := d.commit(bctx); err != nil {
		return d.undoCompose(bctx, prev, out, err)
	}
	return nil
}

func (d *deployRun) rollbackCompose(ctx context.Context, prev *db.AppRelease, out io.Writer) *composeMeta {
	if !d.spec.Run.AutoRollback {
		return nil
	}
	return d.startPrevious(ctx, prev, out)
}

func (d *deployRun) startPrevious(ctx context.Context, prev *db.AppRelease, out io.Writer) *composeMeta {
	if prev == nil || prev.Path == "" {
		return nil
	}
	pm, pf, err := readComposeMeta(prev.Path)
	if err != nil {
		d.logf("warning: the previous release cannot start: %v", err)
		return nil
	}
	d.logf("Starting release #%d again", prev.Seq)
	if err := d.s.composeRun(ctx, d.app, d.spec.Run, pm, pf, out, "up", "--detach", "--remove-orphans", "--no-build", "--pull", "never"); err != nil {
		d.logf("warning: the previous release did not start: %v", err)
		return nil
	}
	return pm
}

func (d *deployRun) undoCompose(ctx context.Context, prev *db.AppRelease, out io.Writer, err error) error {
	pm := d.rollbackCompose(ctx, prev, out)
	if pm == nil {
		return err
	}
	if serr := d.ensureSite(ctx, SiteRef{Address: prev.Address, Routes: siteRoutes(pm.Routes)}); serr != nil {
		err = errors.Join(err, serr)
	}
	return err
}

func (s *Service) restoreCompose(ctx context.Context, app db.App, spec AppSpec, cur db.AppRelease) error {
	m, file, err := readComposeMeta(cur.Path)
	if err != nil {
		return err
	}
	if err := s.composeRun(ctx, app, spec.Run, m, file, io.Discard, "up", "--detach", "--remove-orphans", "--no-build", "--pull", "never"); err != nil {
		return err
	}
	if app.SiteID != "" && cur.Address != "" && s.deps.EnsureSite != nil {
		if _, err := s.deps.EnsureSite(ctx, app.SiteID, SiteRef{App: app.Name, Domain: spec.Run.Domain, Address: cur.Address, Routes: siteRoutes(m.Routes), Actor: "system"}); err != nil {
			return fmt.Errorf("point the site back: %w", err)
		}
	}
	return nil
}

func composeKeep(inUse map[string]bool) map[string]bool {
	keep := map[string]bool{}
	for p := range inUse {
		if km, _, err := readComposeMeta(p); err == nil {
			keep[km.Code] = true
			for _, img := range km.Built {
				keep[img] = true
			}
		}
	}
	return keep
}

func (s *Service) pruneCompose(ctx context.Context, cli *client.Client, r db.AppRelease, keep map[string]bool, logf func(string, ...any)) {
	m, _, err := readComposeMeta(r.Path)
	if err == nil {
		if !keep[m.Code] && removable(s.deps.AppsRoot, m.Code) {
			_ = os.RemoveAll(m.Code)
			if removable(filepath.Join(s.deps.Data, "apps"), m.Source) {
				_ = os.RemoveAll(m.Source)
			}
		}
		for _, img := range m.Built {
			if keep[img] || cli == nil {
				continue
			}
			removeImage(ctx, cli, img, logf)
		}
	}
	if removable(filepath.Join(s.deps.Data, "apps"), r.Path) {
		_ = os.RemoveAll(r.Path)
	}
}

func (s *Service) downCompose(ctx context.Context, app db.App, spec AppSpec, volumes bool, out io.Writer) error {
	m := &composeMeta{Project: ComposeProject(app.Name)}
	var file []byte
	if app.CurrentRelease != "" {
		if rel, err := s.deps.Store.Q.GetAppRelease(ctx, app.CurrentRelease); err == nil && rel.Path != "" {
			if cm, f, err := readComposeMeta(rel.Path); err == nil {
				m, file = cm, f
			}
		}
	}
	if file == nil {
		file = []byte("services: {}\n")
	}
	args := []string{"down", "--remove-orphans"}
	if volumes {
		args = append(args, "--volumes")
	}
	return s.composeRun(ctx, app, spec.Run, m, file, out, args...)
}

func plainField(v string) bool {
	return !strings.ContainsFunc(v, func(r rune) bool { return r == ',' || r == '"' || unicode.IsControl(r) })
}

func composeBuildArgs(workdir string, svc *composeService) ([]string, []string, []string, error) {
	b := svc.build
	var args, env, paths []string
	var dir, file string
	if b.DockerfileInline != "" {
		dir = filepath.Join(workdir, "compose", svc.name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, nil, err
		}
		file = "Dockerfile"
		if err := os.WriteFile(filepath.Join(dir, file), []byte(b.DockerfileInline), 0o600); err != nil {
			return nil, nil, nil, err
		}
	} else {
		df := cmp.Or(b.Dockerfile, "Dockerfile")
		if !filepath.IsAbs(df) {
			df = filepath.Join(b.Context, df)
		}
		if fi, err := os.Stat(df); err != nil || !fi.Mode().IsRegular() {
			return nil, nil, nil, fmt.Errorf("service %s: %s was not found in the repository", svc.name, cmp.Or(b.Dockerfile, "Dockerfile"))
		}
		dir, file = filepath.Dir(df), filepath.Base(df)
	}
	args = append(args, "--local", "dockerfile="+dir, "--frontend", "dockerfile.v0", "--opt", "filename="+file)
	paths = append(paths, dir)
	if b.Target != "" {
		args = append(args, "--opt", "target="+b.Target)
	}
	for _, k := range slices.Sorted(maps.Keys(b.Args)) {
		if v := b.Args[k]; v != nil {
			args = append(args, "--opt", "build-arg:"+k+"="+*v)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(b.AdditionalContexts)) {
		if strings.Contains(k, "=") {
			return nil, nil, nil, fmt.Errorf("service %s: the name of additional context %q must not contain =", svc.name, k)
		}
		args = append(args, "--local", k+"="+b.AdditionalContexts[k], "--opt", "context:"+k+"=local:"+k)
		paths = append(paths, b.AdditionalContexts[k])
	}
	for i, ref := range b.Secrets {
		sec, ok := svc.secrets[ref.Source]
		if !ok {
			return nil, nil, nil, fmt.Errorf("service %s: secret %s is not defined", svc.name, ref.Source)
		}
		id := cmp.Or(ref.Target, ref.Source)
		if !plainField(id) || !plainField(sec.File) {
			return nil, nil, nil, fmt.Errorf("service %s: build secret %q: commas, quotes and control characters are not allowed in its id and file name", svc.name, ref.Source)
		}
		switch {
		case sec.Environment != "":
			key := fmt.Sprintf("INGREST_COMPOSE_SECRET_%d", i)
			env = append(env, key+"="+svc.env[sec.Environment])
			args = append(args, "--secret", "id="+id+",env="+key)
		case sec.File != "":
			if fi, err := os.Stat(sec.File); err != nil || !fi.Mode().IsRegular() {
				return nil, nil, nil, fmt.Errorf("service %s: the file of build secret %s was not found in the repository", svc.name, ref.Source)
			}
			args = append(args, "--secret", "id="+id+",src="+sec.File)
			paths = append(paths, sec.File)
		default:
			return nil, nil, nil, fmt.Errorf("service %s: secret %s needs a file or an environment variable", svc.name, ref.Source)
		}
	}
	return args, env, paths, nil
}

func siteRoutes(m map[string]string) []SiteRoute {
	var out []SiteRoute
	for _, p := range slices.Sorted(maps.Keys(m)) {
		out = append(out, SiteRoute{Path: p, Address: m[p]})
	}
	return out
}

func (s *Service) deleteCompose(ctx context.Context, run *jobs.Run, r db.App, sp AppSpec, rels []db.AppRelease, p DeleteParams) error {
	err := s.downCompose(ctx, r, sp, p.Volumes, logLines{run.Logf})
	if err != nil {
		if !p.Force {
			return fmt.Errorf("compose down: %w; delete with force to leave containers behind", err)
		}
		run.Logf("warning: compose down failed: %v", err)
	}
	if rt, err := s.runtimeOf(ctx, sp.Run.Runtime); err == nil {
		if cli, err := engine.APIOf(rt); err == nil {
			seen := map[string]bool{}
			for _, rel := range rels {
				if rel.Path == "" {
					continue
				}
				m, _, err := readComposeMeta(rel.Path)
				if err != nil {
					continue
				}
				for _, img := range m.Built {
					if seen[img] {
						continue
					}
					seen[img] = true
					if removeImage(ctx, cli, img, run.Logf) {
						run.Logf("Removed image %s", img)
					}
				}
			}
		}
	}
	dir := s.appFiles(r.Name)
	if err := os.RemoveAll(filepath.Join(dir, "releases")); err != nil {
		return err
	}
	if p.Volumes {
		if err := os.RemoveAll(filepath.Join(dir, "shared")); err != nil {
			return err
		}
		run.Logf("Removed %s", dir)
	} else if _, err := os.Stat(filepath.Join(dir, "shared")); err == nil {
		run.Logf("Kept the app data in %s", filepath.Join(dir, "shared"))
	}
	_ = os.Remove(dir)
	return nil
}

func (d *deployRun) composeClient(ctx context.Context) (*client.Client, error) {
	rt, err := d.s.runtimeOf(ctx, d.spec.Run.Runtime)
	if err != nil {
		return nil, err
	}
	return engine.APIOf(rt)
}

func releaseRoutes(sp AppSpec, rel db.AppRelease) []SiteRoute {
	if !sp.Compose() || rel.Path == "" {
		return nil
	}
	m, _, err := readComposeMeta(rel.Path)
	if err != nil {
		return nil
	}
	return siteRoutes(m.Routes)
}

func (d *deployRun) reloadCompose(ctx context.Context) (*composeBuild, error) {
	if d.rel.Path == "" {
		return nil, errors.New("the release has no compose files")
	}
	m, _, err := readComposeMeta(d.rel.Path)
	if err != nil {
		return nil, fmt.Errorf("compose files of the release: %w", err)
	}
	if _, err := os.Stat(m.Code); err != nil {
		return nil, fmt.Errorf("release files are missing: %w", err)
	}
	rel, ok := within(m.Code, m.Dir)
	if m.Source == "" || !ok {
		return nil, errors.New("the release has no saved compose files; deploy the commit again")
	}
	dir := filepath.Join(m.Source, rel)
	p, err := loadComposeAt(ctx, d.app.Name, m.Source, dir, m.File, d.composeEnv(), d.spec.Build.Profiles, nil)
	if err != nil {
		return nil, err
	}
	if err := checkComposeServices(p, d.spec.Run, m.Source); err != nil {
		return nil, err
	}
	if err := d.checkHostReach(p, m.Source, m.Code, filepath.Join(dir, m.File)); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		if _, ok := m.Images[name]; !ok {
			return nil, fmt.Errorf("service %s has no image in release %s; deploy the commit again", name, short(d.rel.CommitSha))
		}
	}
	return &composeBuild{source: m.Source, loaded: m.Source, code: m.Code, dir: m.Dir, file: m.File, project: p, images: m.Images, built: m.Built}, nil
}

func snapshotSource(code, dst string, files []string) error {
	_ = os.RemoveAll(dst)
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	realCode, err := filepath.EvalSymlinks(code)
	if err != nil {
		return err
	}
	for _, f := range files {
		real, err := filepath.EvalSymlinks(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		rel, ok := within(realCode, real)
		if !ok {
			return fmt.Errorf("%s is outside the project directory", f)
		}
		if lex, ok := within(code, f); ok {
			rel = lex
		}
		to := filepath.Join(dst, rel)
		if _, err := os.Stat(to); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		in, err := os.Open(real)
		if err != nil {
			return err
		}
		err = copyNew(in, to, 0o600)
		_ = in.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
