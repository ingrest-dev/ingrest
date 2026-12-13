package containers

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	LabelSpec = "dev.ingrest.spec"
	JobCreate = "containers.create"
)

var (
	ErrNameTaken = errors.New("container name is already used")
	ErrCompose   = errors.New("container belongs to a compose project")

	ErrAppContainer = errors.New("container belongs to a git app; change it in the app instead")
	ErrAutoRemove   = errors.New("the container runs with --rm and is removed when it stops, so it cannot be replaced")
	errUnrecorded   = errors.New("the new container runs but is not recorded yet; the panel records it within a minute")
	ErrSwapOpen     = errors.New("an update or recreate of this container is not finished; it is restored or completed first")
)

type FormPlan struct {
	Form       ContainerForm `json:"form"`
	Compose    string        `json:"compose" doc:"docker-compose equivalent of the form; secrets appear as ${KEY}"`
	ImageLocal bool          `json:"image_local" doc:"The image is present in the runtime; otherwise it is pulled first"`
	Warnings   []string      `json:"warnings"`
}

type CtrFormOut struct {
	Form    ContainerForm `json:"form"`
	Managed bool          `json:"managed" doc:"The container was created by the panel and its form is stored; otherwise the form is derived from inspect"`
}

type CreateParams struct {
	SpecID  string `json:"spec_id"`
	Replace string `json:"replace,omitempty"`
	Spec    string `json:"spec,omitempty"`
	Secrets []byte `json:"secrets,omitempty"`
}

type CreateResult struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Site     string   `json:"site,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

func imageRef(image string) string {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return image
	}
	named = reference.TagNameOnly(named)
	return reference.FamiliarString(named)
}

func (s *Service) ensureImage(ctx context.Context, run *jobs.Run, h handle, kind, raw string) (string, func(), error) {
	norm, err := NormalizeImage(raw)
	if err != nil {
		return "", func() {}, err
	}
	var releases []func()
	for _, ref := range heldRefs(norm) {
		releases = append(releases, s.hold(kind, ref))
	}
	release := func() {
		for _, r := range releases {
			r()
		}
	}
	image := imageRef(raw)
	if _, err := h.cli.ImageInspect(ctx, image); err != nil {
		if !cerrdefs.IsNotFound(err) {
			return image, release, runtimeErr(err)
		}
		if _, err := s.Pull(ctx, run, PullParams{Image: norm, Runtime: kind}); err != nil {
			return image, release, err
		}
	}
	return image, release, nil
}

func heldRefs(norm string) []string {
	named, err := reference.ParseNormalizedNamed(norm)
	if err != nil {
		return []string{norm}
	}
	c, ok := named.(reference.Canonical)
	if !ok {
		return []string{norm}
	}
	tagged, ok := named.(reference.Tagged)
	if !ok {
		return []string{norm}
	}
	byDigest, err := reference.WithDigest(reference.TrimNamed(named), c.Digest())
	if err != nil {
		return []string{norm}
	}
	byTag, err := reference.WithTag(reference.TrimNamed(named), tagged.Tag())
	if err != nil {
		return []string{norm, byDigest.String()}
	}
	return []string{norm, byDigest.String(), byTag.String()}
}

func specContext(id string) string { return "container-spec:" + id }

func (s *Service) Plan(ctx context.Context, f *ContainerForm, replace string) (*FormPlan, error) {
	if err := f.normalize(); err != nil {
		return nil, err
	}
	h, err := s.handle(ctx, f.Runtime)
	if err != nil {
		return nil, err
	}
	var old *container.InspectResponse
	if replace != "" {
		cur, ins, err := s.find(ctx, replace)
		if err != nil {
			return nil, err
		}
		if err := s.replaceableNow(ctx, ins); err != nil {
			return nil, err
		}
		if cur.rt.Name() != f.Runtime {
			return nil, invalid("runtime", "a container cannot move to another runtime; create a new one instead")
		}
		old, replace = &ins, ins.ID
	}
	if ins, err := h.cli.ContainerInspect(ctx, f.Name, client.ContainerInspectOptions{}); err == nil && ins.Container.ID != replace {
		return nil, &fielderr.Error{Field: "name", Msg: f.Name + ": " + ErrNameTaken.Error(), Err: errors.Join(ErrInvalid, ErrNameTaken)}
	}
	if f.Network != "" && f.Network != "host" {
		if _, err := h.cli.NetworkInspect(ctx, f.Network, client.NetworkInspectOptions{}); err != nil {
			return nil, invalid("network", "network %s does not exist in %s", f.Network, f.Runtime)
		}
	}
	server := ""
	if f.Site != nil {
		if err := s.siteFree(ctx, SiteName(f.Name), f.Site.Domain, old); err != nil {
			return nil, err
		}
		if server, err = s.siteServer(ctx, *f); err != nil {
			return nil, err
		}
	}
	plan := &FormPlan{Form: *f, Compose: f.Compose(server == ""), Warnings: []string{}}
	plan.Form.Env = slices.Clone(f.Env)
	for i := range plan.Form.Env {
		if plan.Form.Env[i].Secret {
			plan.Form.Env[i].Value = ""
		}
	}
	_, err = h.cli.ImageInspect(ctx, imageRef(f.Image))
	plan.ImageLocal = err == nil
	for _, p := range f.Ports {
		if p.HostPort > 0 && p.HostIP == "" {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("port %d/%s is published on all interfaces; published ports bypass the firewall INPUT rules", p.HostPort, p.Protocol))
		}
	}
	for _, v := range f.Volumes {
		if strings.HasPrefix(v.Source, "/") && !v.ReadOnly {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s is mounted from the host with write access", v.Source))
		}
	}
	if old != nil {
		plan.Warnings = append(plan.Warnings, s.linkWarnings(ctx, h, *old)...)
	}
	return plan, nil
}

func (s *Service) linkWarnings(ctx context.Context, h handle, old container.InspectResponse) []string {
	names, err := s.dependents(ctx, h, old)
	var out []string
	for _, name := range names {
		out = append(out, fmt.Sprintf("%s shares the network, namespaces or volumes of this container and keeps pointing at the old one; recreate it too", name))
	}
	if err != nil {
		out = append(out, fmt.Sprintf("Other containers were not all checked for links to this one: %v", err))
	}
	return out
}

func (s *Service) dependents(ctx context.Context, h handle, old container.InspectResponse) ([]string, error) {
	ids, err := containerIDs(ctx, h)
	if err != nil {
		return nil, err
	}
	name := trimName(old.Name)
	refers := func(ref string) bool { return ref == name || (ref != "" && strings.HasPrefix(old.ID, ref)) }
	found, errs := inspectAll(ctx, h, slices.DeleteFunc(ids, func(id string) bool { return id == old.ID }))
	var out []string
	for _, ins := range found {
		if ins.HostConfig == nil {
			continue
		}
		hc := ins.HostConfig
		refs := []string{string(hc.NetworkMode), string(hc.IpcMode), string(hc.PidMode), string(hc.UTSMode)}
		hit := slices.ContainsFunc(refs, func(mode string) bool {
			ref, ok := strings.CutPrefix(mode, "container:")
			return ok && refers(ref)
		}) || slices.ContainsFunc(hc.VolumesFrom, func(v string) bool {
			ref, _, _ := strings.Cut(v, ":")
			return refers(ref)
		})
		if hit {
			out = append(out, trimName(ins.Name))
		}
	}
	slices.Sort(out)
	return out, errors.Join(errs...)
}

func trimName(name string) string { return strings.TrimPrefix(name, "/") }

func (s *Service) siteFree(ctx context.Context, name, domain string, owner *container.InspectResponse) error {
	if s.deps.Sites == nil {
		return nil
	}
	list, err := s.deps.Sites(ctx)
	if err != nil {
		return err
	}
	for _, site := range list {
		if site.Name != name || slices.Contains(site.Domains, domain) || ownsSite(owner, site) {
			continue
		}
		return invalid("site.domain", "a site named %s already exists and does not serve %s; rename the container or delete that site", name, domain)
	}
	return nil
}

func ownsSite(ins *container.InspectResponse, site SiteInfo) bool {
	if ins == nil {
		return false
	}
	labels := map[string]string{}
	if ins.Config != nil {
		labels = ins.Config.Labels
	}
	return len(linkSites(labels, portItems(*ins), []SiteInfo{site})) > 0
}

func (s *Service) siteServer(ctx context.Context, f ContainerForm) (string, error) {
	if s.deps.Discovery == nil {
		return "", nil
	}
	kind, err := s.deps.Discovery(ctx)
	if err != nil {
		return "", &RuntimeError{Err: fmt.Errorf("find the runtime of the web server: %w", err)}
	}
	if kind == "" || kind == f.Runtime {
		return "", nil
	}
	for _, p := range f.Ports {
		if p.ContainerPort != f.Site.Port || p.HostPort == 0 || p.Protocol != "tcp" {
			continue
		}
		ip := p.HostIP
		if ip == "" || ip == "0.0.0.0" || ip == "::" {
			ip = "127.0.0.1"
		}
		return net.JoinHostPort(ip, strconv.Itoa(p.HostPort)), nil
	}
	return "", invalid("site.port", "The web server discovers containers in %s; publish container port %d on the host (127.0.0.1 is enough) so the site can reach it from %s", kind, f.Site.Port, f.Runtime)
}

func (s *Service) replaceableNow(ctx context.Context, ins container.InspectResponse) error {
	if err := replaceable(ins); err != nil {
		return err
	}
	return s.notSwapping(ctx, ins)
}

func (s *Service) notSwapping(ctx context.Context, ins container.InspectResponse) error {
	swaps, err := s.openSwaps(ctx)
	if err != nil {
		return err
	}
	if swaps[ins.ID] || ins.Config != nil && swaps[ins.Config.Labels[labelSwap]] {
		return &RuntimeError{Err: ErrSwapOpen}
	}
	return nil
}

func replaceable(ins container.InspectResponse) error {
	if systemContainer(ins) {
		return ErrSystem
	}
	if ins.Config != nil {
		if ins.Config.Labels[LabelApp] != "" {
			return &RuntimeError{Err: ErrAppContainer}
		}
		if p := ins.Config.Labels[LabelProject]; p != "" {
			return &RuntimeError{Err: fmt.Errorf("%w %s; change it in the stack instead", ErrCompose, p)}
		}
	}
	if autoRemoved(ins) {
		return &RuntimeError{Err: ErrAutoRemove}
	}
	return nil
}

func autoRemoved(ins container.InspectResponse) bool {
	return ins.HostConfig != nil && ins.HostConfig.AutoRemove
}

func (s *Service) openSpec(id, spec string, sealed []byte) (ContainerForm, map[string]string, error) {
	var f ContainerForm
	if err := json.Unmarshal([]byte(spec), &f); err != nil {
		return f, nil, err
	}
	values := map[string]string{}
	if len(sealed) > 0 {
		plain, err := s.deps.Box.Open(sealed, specContext(id))
		if err != nil {
			return f, nil, err
		}
		if err := json.Unmarshal(plain, &values); err != nil {
			return f, nil, err
		}
	}
	for i, e := range f.Env {
		if v, ok := values[e.Key]; ok && !e.Secret {
			f.Env[i].Value = v
		}
	}
	return f, values, nil
}

func (s *Service) loadSpec(ctx context.Context, id string) (db.ContainerSpec, ContainerForm, map[string]string, error) {
	rec, err := s.deps.Store.Q.GetContainerSpec(ctx, id)
	if err != nil {
		return rec, ContainerForm{}, nil, err
	}
	f, values, err := s.openSpec(rec.ID, rec.Spec, rec.Secrets)
	return rec, f, values, err
}

func (s *Service) Save(ctx context.Context, f ContainerForm, replace string) (CreateParams, error) {
	if s.deps.Store == nil || s.deps.Box == nil {
		return CreateParams{}, errors.New("container specs are not configured")
	}
	id := ""
	old := map[string]string{}
	secret := map[string]bool{}
	if replace != "" {
		_, ins, err := s.findIn(ctx, f.Runtime, replace)
		if err != nil {
			return CreateParams{}, err
		}
		if ins.Config != nil && ins.Config.Labels[LabelSpec] != "" {
			if rec, prev, sec, err := s.loadSpec(ctx, ins.Config.Labels[LabelSpec]); err == nil {
				id, old = rec.ID, sec
				for _, e := range prev.Env {
					secret[e.Key] = e.Secret
				}
			}
		}
		if id == "" && ins.Config != nil {
			for _, kv := range ins.Config.Env {
				k, v, _ := strings.Cut(kv, "=")
				old[k] = v
			}
		}
	}
	f.Env = slices.Clone(f.Env)
	values := map[string]string{}
	for i, e := range f.Env {
		v := e.Value
		if e.Secret && v == "" {
			v = old[e.Key]
			if v == "" {
				return CreateParams{}, invalid(fmt.Sprintf("env[%d].value", i), "enter a value for the secret %s", e.Key)
			}
		}
		if !e.Secret && v == "" && secret[e.Key] {
			return CreateParams{}, invalid(fmt.Sprintf("env[%d].value", i), "enter a new value to make %s a plain variable", e.Key)
		}
		values[e.Key] = v
		f.Env[i].Value = ""
	}
	if id == "" {
		id = uuid.Must(uuid.NewV7()).String()
	}
	spec, err := json.Marshal(f)
	if err != nil {
		return CreateParams{}, err
	}
	p := CreateParams{SpecID: id, Replace: replace, Spec: string(spec)}
	if len(values) > 0 {
		plain, _ := json.Marshal(values)
		if p.Secrets, err = s.deps.Box.Seal(plain, specContext(id)); err != nil {
			return CreateParams{}, err
		}
	}
	return p, nil
}

func writeSpec(ctx context.Context, q *db.Queries, rec db.ContainerSpec) error {
	now := store.Now()
	if err := q.DeleteContainerSpecByName(ctx, db.DeleteContainerSpecByNameParams{NodeID: store.LocalNode, Runtime: rec.Runtime, Name: rec.Name}); err != nil {
		return err
	}
	return q.UpsertContainerSpec(ctx, db.UpsertContainerSpecParams{
		ID: rec.ID, NodeID: store.LocalNode, Runtime: rec.Runtime, Name: rec.Name, Spec: rec.Spec, Secrets: rec.Secrets, CreatedAt: now, UpdatedAt: now,
	})
}

func (s *Service) storeSpec(ctx context.Context, rec db.ContainerSpec) error {
	return s.deps.Store.Tx(ctx, func(q *db.Queries) error { return writeSpec(ctx, q, rec) })
}

func (s *Service) pendingSpec(p CreateParams) (db.ContainerSpec, ContainerForm, map[string]string, error) {
	f, values, err := s.openSpec(p.SpecID, p.Spec, p.Secrets)
	if err != nil {
		return db.ContainerSpec{}, f, nil, err
	}
	return db.ContainerSpec{ID: p.SpecID, NodeID: store.LocalNode, Runtime: f.Runtime, Name: f.Name, Spec: p.Spec, Secrets: p.Secrets}, f, values, nil
}

func (s *Service) Form(ctx context.Context, id string) (*CtrFormOut, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := replaceable(ins); err != nil {
		return nil, err
	}
	f, managed, err := s.currentForm(ctx, h, ins)
	if err != nil {
		return nil, err
	}
	return &CtrFormOut{Form: f, Managed: managed}, nil
}

func (s *Service) currentForm(ctx context.Context, h handle, ins container.InspectResponse) (ContainerForm, bool, error) {
	if ins.Config != nil && ins.Config.Labels[LabelSpec] != "" && s.deps.Store != nil {
		_, f, _, err := s.loadSpec(ctx, ins.Config.Labels[LabelSpec])
		if err == nil {
			f.Name = trimName(ins.Name)
			return f, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return f, false, err
		}
	}
	return s.derive(ctx, h, ins), false, nil
}

func (s *Service) derive(ctx context.Context, h handle, ins container.InspectResponse) ContainerForm {
	f := ContainerForm{Runtime: h.rt.Name(), Name: trimName(ins.Name), Restart: "no"}
	var imgEnv []string
	var imgCmd []string
	if ins.Config != nil {
		f.Image = ins.Config.Image
		if img, err := h.cli.ImageInspect(ctx, ins.Image); err == nil && img.Config != nil {
			imgEnv, imgCmd = img.Config.Env, img.Config.Cmd
		}
		if !slices.Equal(ins.Config.Cmd, imgCmd) {
			f.Command = ins.Config.Cmd
		}
		for _, kv := range ins.Config.Env {
			if slices.Contains(imgEnv, kv) {
				continue
			}
			k, v, _ := strings.Cut(kv, "=")
			f.Env = append(f.Env, CtrFormEnv{Key: k, Value: v})
		}
	}
	if hc := ins.HostConfig; hc != nil {
		if hc.RestartPolicy.Name != "" {
			f.Restart = string(hc.RestartPolicy.Name)
		}
		f.Ports = derivePorts(hc)
		mode := string(hc.NetworkMode)
		if mode != "" && mode != "default" && mode != "bridge" && !strings.HasPrefix(mode, "container:") {
			f.Network = mode
		}
		if hc.NanoCPUs > 0 {
			f.CPUs = float64(hc.NanoCPUs) / 1e9
		}
		if hc.Memory > 0 {
			f.Memory = strconv.FormatInt(hc.Memory>>20, 10) + "m"
		}
		if hc.PidsLimit != nil && *hc.PidsLimit > 0 {
			f.PIDs = *hc.PidsLimit
		}
	}
	f.Volumes = deriveVolumes(ins)
	f.Site = s.deriveSite(ctx, ins)
	return f
}

func derivePorts(hc *container.HostConfig) []CtrFormPort {
	var out []CtrFormPort
	for port, binds := range hc.PortBindings {
		proto := string(port.Proto())
		if proto != "tcp" && proto != "udp" {
			continue
		}
		for _, b := range binds {
			row := CtrFormPort{ContainerPort: int(port.Num()), Protocol: proto}
			if n, err := strconv.Atoi(b.HostPort); err == nil && n > 0 {
				row.HostPort = n
				if b.HostIP.IsValid() && !b.HostIP.IsUnspecified() {
					row.HostIP = b.HostIP.String()
				}
			}
			if !slices.Contains(out, row) {
				out = append(out, row)
			}
		}
	}
	slices.SortFunc(out, func(a, b CtrFormPort) int {
		return cmp.Or(cmp.Compare(a.ContainerPort, b.ContainerPort), cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.HostPort, b.HostPort), cmp.Compare(a.HostIP, b.HostIP))
	})
	return out
}

func deriveVolumes(ins container.InspectResponse) []CtrFormMount {
	var out []CtrFormMount
	for _, m := range ins.Mounts {
		src := m.Source
		switch m.Type {
		case mount.TypeVolume:
			src = m.Name
			if !volNameRe().MatchString(src) {
				continue
			}
		case mount.TypeBind:
			if !validTarget(src) {
				continue
			}
		default:
			continue
		}
		if validTarget(m.Destination) {
			out = append(out, CtrFormMount{Source: src, Target: m.Destination, ReadOnly: !m.RW})
		}
	}
	return out
}

func (s *Service) deriveSite(ctx context.Context, ins container.InspectResponse) *CtrFormSite {
	if ins.Config == nil {
		return nil
	}
	name := SiteName(trimName(ins.Name))
	port, err := strconv.Atoi(ins.Config.Labels[siteLabel(name)])
	if err != nil {
		return nil
	}
	list, err := s.sites(ctx)
	if err != nil {
		return nil
	}
	for _, site := range list {
		if site.Name == name && site.Domain != "" {
			return &CtrFormSite{Domain: site.Domain, Port: port}
		}
	}
	return nil
}

func (s *Service) RunCreate(ctx context.Context, run *jobs.Run, p CreateParams) (*CreateResult, error) {
	rec, f, secrets, err := s.pendingSpec(p)
	if err != nil {
		return nil, fmt.Errorf("load spec: %w", err)
	}
	h, err := s.handle(ctx, f.Runtime)
	if err != nil {
		return nil, err
	}
	image, release, err := s.ensureImage(ctx, run, h, f.Runtime, f.Image)
	defer release()
	if err != nil {
		return nil, err
	}
	var old *container.InspectResponse
	if p.Replace != "" {
		_, ins, err := s.findIn(ctx, f.Runtime, p.Replace)
		if err != nil {
			return nil, err
		}
		if err := s.replaceableNow(ctx, ins); err != nil {
			return nil, err
		}
		old = &ins
	}
	site, server := "", ""
	if f.Site != nil {
		site = SiteName(f.Name)
		if err := s.siteFree(ctx, site, f.Site.Domain, old); err != nil {
			return nil, err
		}
		if server, err = s.siteServer(ctx, f); err != nil {
			return nil, err
		}
	}
	res := &CreateResult{Name: f.Name}
	if old != nil {
		prev, _, err := s.currentForm(ctx, h, *old)
		if err != nil {
			return nil, err
		}
		base, err := imageBase(ctx, h, old.Image)
		if err != nil {
			return nil, err
		}
		opts, err := recreateOptions(*old, base, prev, f, image, secrets)
		if err != nil {
			return nil, err
		}
		setSiteLabels(opts.Config.Labels, []string{trimName(old.Name), f.Name}, f.Site, server)
		opts.Config.Labels[LabelSpec] = rec.ID
		res.ID, err = s.replace(ctx, run, h, *old, opts, true, &rec, nil)
		if err != nil {
			return nil, err
		}
	} else {
		labels := map[string]string{LabelSpec: rec.ID}
		setSiteLabels(labels, []string{f.Name}, f.Site, server)
		opts, err := createOptions(f, image, secrets, labels)
		if err != nil {
			return nil, err
		}
		res.ID, err = s.createAndStart(ctx, run, h, opts, true)
		if res.ID != "" {
			if serr := s.storeSpec(context.WithoutCancel(ctx), rec); serr != nil {
				err = errors.Join(err, fmt.Errorf("save spec: %w", serr))
			}
		}
		if err != nil {
			return nil, err
		}
	}
	run.Progress(100)
	if site != "" && s.deps.EnsureSite != nil {
		run.Logf("Creating site %s for %s", site, f.Site.Domain)
		id, err := s.deps.EnsureSite(ctx, site, f.Site.Domain, server, run.Actor())
		if err != nil {
			msg := fmt.Sprintf("site %s was not created: %v", site, err)
			run.Logf("Warning: %s", msg)
			res.Warnings = append(res.Warnings, msg)
		} else {
			res.Site = id
		}
	}
	run.Logf("Done: %s %s", f.Name, shortID(res.ID))
	return res, nil
}

func setSiteLabels(labels map[string]string, names []string, site *CtrFormSite, server string) {
	for _, name := range names {
		for _, kind := range []string{"http", "stream"} {
			prefix := "ingrest." + kind + ".upstreams." + SiteName(name) + "_"
			maps.DeleteFunc(labels, func(k, _ string) bool { return strings.HasPrefix(k, prefix) })
		}
	}
	if site != nil && server == "" {
		labels[siteLabel(SiteName(names[len(names)-1]))] = strconv.Itoa(site.Port)
	}
}

func imageBase(ctx context.Context, h handle, id string) (*container.Config, error) {
	old, err := h.cli.ImageInspect(ctx, id)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil, nil
		}
		return nil, runtimeErr(err)
	}
	if old.Config == nil {
		return nil, nil
	}
	base := &container.Config{Env: old.Config.Env, Cmd: old.Config.Cmd, Entrypoint: old.Config.Entrypoint, Labels: old.Config.Labels, WorkingDir: old.Config.WorkingDir, User: old.Config.User, Volumes: old.Config.Volumes, Healthcheck: old.Config.Healthcheck}
	base.ExposedPorts = network.PortSet{}
	for p := range old.Config.ExposedPorts {
		if port, err := network.ParsePort(p); err == nil {
			base.ExposedPorts[port] = struct{}{}
		}
	}
	return base, nil
}

func createOptions(f ContainerForm, image string, secrets, labels map[string]string) (client.ContainerCreateOptions, error) {
	cfg := &container.Config{Image: image, Labels: labels}
	if len(f.Command) > 0 {
		cfg.Cmd = f.Command
	}
	for _, e := range f.Env {
		v := e.Value
		if e.Secret {
			v = secrets[e.Key]
		}
		cfg.Env = append(cfg.Env, e.Key+"="+v)
	}
	hc := &container.HostConfig{RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyMode(f.Restart)}, LogConfig: engine.LogConfig()}
	if f.Restart == "on-failure" {
		hc.RestartPolicy.MaximumRetryCount = 5
	}
	if len(f.Ports) > 0 {
		cfg.ExposedPorts = network.PortSet{}
		hc.PortBindings = network.PortMap{}
		for _, p := range f.Ports {
			port, err := network.ParsePort(fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol))
			if err != nil {
				return client.ContainerCreateOptions{}, invalid("ports", "%v", err)
			}
			cfg.ExposedPorts[port] = struct{}{}
			if p.HostPort == 0 {
				continue
			}
			b := network.PortBinding{HostPort: strconv.Itoa(p.HostPort)}
			if p.HostIP != "" {
				b.HostIP, _ = netip.ParseAddr(p.HostIP)
			}
			hc.PortBindings[port] = append(hc.PortBindings[port], b)
		}
	}
	for _, v := range f.Volumes {
		if v.Source == "" {
			if cfg.Volumes == nil {
				cfg.Volumes = map[string]struct{}{}
			}
			cfg.Volumes[v.Target] = struct{}{}
			continue
		}
		bind := v.Source + ":" + v.Target
		if v.ReadOnly {
			bind += ":ro"
		}
		hc.Binds = append(hc.Binds, bind)
	}
	if f.Network != "" {
		hc.NetworkMode = container.NetworkMode(f.Network)
	}
	if f.CPUs > 0 {
		hc.NanoCPUs = int64(f.CPUs * 1e9)
	}
	if f.Memory != "" {
		mem, err := parseMemory(f.Memory)
		if err != nil {
			return client.ContainerCreateOptions{}, invalid("memory", "%v", err)
		}
		hc.Memory = mem
	}
	if f.PIDs > 0 {
		pids := f.PIDs
		hc.PidsLimit = &pids
	}
	return client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: f.Name}, nil
}

func (s *Service) createAndStart(ctx context.Context, run *jobs.Run, h handle, opts client.ContainerCreateOptions, start bool) (string, error) {
	run.Logf("Creating container %s from %s", opts.Name, opts.Config.Image)
	cctx, cancel := context.WithTimeout(ctx, s.removeWait())
	defer cancel()
	res, err := h.cli.ContainerCreate(cctx, opts)
	if err != nil {
		return "", runtimeErr(err)
	}
	for _, w := range res.Warnings {
		run.Logf("Warning: %s", w)
	}
	if !start {
		run.Logf("Not starting %s: the previous one was stopped", shortID(res.ID))
		return res.ID, nil
	}
	run.Logf("Starting %s", shortID(res.ID))
	sctx, cancel := context.WithTimeout(ctx, s.removeWait())
	defer cancel()
	if _, err := h.cli.ContainerStart(sctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return res.ID, fmt.Errorf("container %s was created but did not start: %w", opts.Name, runtimeErr(err))
	}
	return res.ID, nil
}

func stopOld(ctx context.Context, h handle, old container.InspectResponse) error {
	wait := 10
	if old.Config != nil && old.Config.StopTimeout != nil {
		wait = max(wait, *old.Config.StopTimeout)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(wait)*time.Second+stopMargin)
	defer cancel()
	_, err := h.cli.ContainerStop(sctx, old.ID, client.ContainerStopOptions{})
	return err
}

func (s *Service) replace(ctx context.Context, run *jobs.Run, h handle, old container.InspectResponse, opts client.ContainerCreateOptions, start bool, spec *db.ContainerSpec, verify func(context.Context, handle, string) error) (string, error) {
	if verify == nil {
		verify = s.waitStable
	}
	oldName := trimName(old.Name)
	running := old.State != nil && old.State.Running
	cleanup := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	}
	swap, err := s.beginSwap(ctx, h.rt.Name(), old, opts.Name, running, spec)
	if err != nil {
		return "", err
	}
	if opts.Config.Labels == nil {
		opts.Config.Labels = map[string]string{}
	}
	opts.Config.Labels[labelSwap] = swap.ID
	backup := fmt.Sprintf("%s%s%d", oldName, backupMarker, time.Now().Unix())
	rctx, rcancel := context.WithTimeout(ctx, mutateWait)
	_, err = h.cli.ContainerRename(rctx, old.ID, client.ContainerRenameOptions{NewName: backup})
	rcancel()
	if err != nil {
		cctx, cancel := cleanup()
		defer cancel()
		if uerr := renameBack(cctx, h, old.ID, backup, oldName); uerr != nil {
			return "", errors.Join(runtimeErr(err), uerr)
		}
		return "", errors.Join(runtimeErr(err), s.endSwap(cctx, swap.ID))
	}
	rollback := func(cause error) (string, error) {
		run.Logf("Rolling back: %v", cause)
		cctx, cancel := cleanup()
		defer cancel()
		errs := []error{removeResults(cctx, h, swap.ID)}
		if _, err := h.cli.ContainerRename(cctx, old.ID, client.ContainerRenameOptions{NewName: oldName}); err != nil {
			errs = append(errs, fmt.Errorf("rename the old container back: %w", err))
		}
		if running {
			if _, err := h.cli.ContainerStart(cctx, old.ID, client.ContainerStartOptions{}); err != nil {
				errs = append(errs, fmt.Errorf("restart the old container: %w", err))
				cause = notTheImage(cause)
			}
		}
		failed := errors.Join(errs...)
		if failed != nil {
			run.Logf("Rollback failed: %v", failed)
			return "", fmt.Errorf("%w; rollback failed, the panel retries within a minute: %w", cause, failed)
		}
		if err := s.endSwap(cctx, swap.ID); err != nil {
			run.Logf("Warning: %v", err)
		}
		return "", cause
	}
	if running {
		run.Logf("Stopping %s", oldName)
		if err := stopOld(ctx, h, old); err != nil {
			return rollback(runtimeErr(err))
		}
	}
	id, err := s.createAndStart(ctx, run, h, opts, start)
	if err != nil {
		return rollback(startFailed(err))
	}
	if start {
		if err := verify(ctx, h, id); err != nil {
			return rollback(err)
		}
	}
	if err := s.verifiedSwap(ctx, swap); err != nil {
		return rollback(err)
	}
	cctx, cancel := cleanup()
	defer cancel()
	if err := s.commitSwap(cctx, swap); err != nil {
		return id, fmt.Errorf("%w: %w", errUnrecorded, err)
	}
	run.Logf("Removing the previous container %s", shortID(old.ID))
	if _, err := h.cli.ContainerRemove(cctx, old.ID, client.ContainerRemoveOptions{Force: true}); err != nil {
		run.Logf("Warning: previous container %s was not removed: %v", backup, err)
		return id, nil
	}
	if err := s.endSwap(cctx, swap.ID); err != nil {
		run.Logf("Warning: %v", err)
	}
	return id, nil
}

func renameBack(ctx context.Context, h handle, id, backup, name string) error {
	res, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("check the name of the old container: %w", runtimeErr(err))
	}
	if trimName(res.Container.Name) != backup {
		return nil
	}
	if _, err := h.cli.ContainerRename(ctx, id, client.ContainerRenameOptions{NewName: name}); err != nil {
		return fmt.Errorf("rename the old container back: %w", runtimeErr(err))
	}
	return nil
}

func (s *Service) waitStable(ctx context.Context, h handle, id string) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(s.stableWait):
	}
	ictx, cancel := context.WithTimeout(ctx, s.limit())
	defer cancel()
	ins, err := h.cli.ContainerInspect(ictx, id, client.ContainerInspectOptions{})
	if err != nil {
		return runtimeErr(err)
	}
	st := ins.Container.State
	if st == nil || !st.Running || st.Restarting {
		code := 0
		if st != nil {
			code = st.ExitCode
		}
		return fmt.Errorf("new container exited with code %d right after start", code)
	}
	return nil
}
