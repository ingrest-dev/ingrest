package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/guard"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systemd"
	"github.com/ingrest-dev/ingrest/internal/vulns"
)

const (
	installedBinary = config.Root + "/bin/ingrest"
	binaryLink      = "/usr/local/bin/ingrest"
	buildkitName    = "ingrest-buildkit"
	labelComponent  = "dev.ingrest.component"
	labelOnce       = "dev.ingrest.once"
)

var panelComponents = []string{"buildkit", guard.Component}

var panelRoles = []string{edge.RoleEdge, "edge-test"}

var hostSettingGlobs = []string{
	"/etc/ssh/sshd_config.d/*ingrest*",
	"/etc/systemd/journald.conf.d/*ingrest*",
	"/etc/sysctl.d/*ingrest*",
	"/etc/modules-load.d/*ingrest*",
	"/etc/systemd/system/ingrest.swap.swap",
	"/etc/systemd/system/ingrest-forward.service",
	"/etc/systemd/system/ingrest-pg-shutdown.service",
	"/etc/systemd/system/" + panel.BootGuardUnit + ".service",
	"/etc/systemd/system/" + panel.BootGuardUnit + ".timer",
	"/ingrest.swap",
	"/etc/systemd/system/*.service.d/*ingrest*",
	"/etc/systemd/user/*.service.d/*ingrest*",
}

var protectedRoots = []string{"/", "/etc", "/var", "/var/lib", "/var/log", "/var/cache", "/run", "/srv", "/usr", "/usr/local", "/root", "/home", "/opt", "/tmp"}

func init() {
	register("uninstall", "remove the panel from this host and keep sites, containers, databases and backups", runUninstall)
}

type rtObject struct {
	rt   engine.Runtime
	id   string
	name string
}

type uninstallPlan struct {
	keepWeb    bool
	web        *webEdge
	edgeProxy  bool
	containers []rtObject
	volumes    []rtObject
	images     []rtObject
	nft        bool
	bootFW     bool
	worker     bool
	unit       bool
	binary     string
	link       bool
	binaryNote string

	sites     []string
	stacks    []string
	apps      []string
	pg        []postgres.Handover
	procs     []string
	rootless  []string
	hostFiles []string
	pitr      []string
	outbound  bool

	dataKeep   []string
	configKeep []string
	edgeKeep   []string
	runKeep    []string
	notes      map[string]string
}

var dataKept = []struct{ dir, why string }{
	{"postgres", "PostgreSQL dumps and the directories mounted into the database containers"},
	{"certs-export", "certificates exported for containers"},
	{"trash", "files deleted in the file manager"},
	{"backups/safety", "safety snapshots of volumes (password in keys.txt)"},
}

func runUninstall(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	yes := fs.Bool("yes", false, "make the changes; without it the command only prints the plan")
	purge := fs.Bool("purge", false, "also delete the panel config, database, web server files and binary")
	saveTo := fs.String("save-to", "/root", "with --purge, where to save the panel archive and the keys file first")
	keepWeb := fs.Bool("keep-web", false, "keep the web server running the sites as configured now, without the panel (on by default once the web server was kept)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: ingrest uninstall [--keep-web] [--purge] [--yes]")
		fmt.Fprintln(fs.Output(), "\nWithout --yes the command prints what it would remove and keep, and changes nothing.")
		fmt.Fprintln(fs.Output(), "Without --purge the config and data stay, so `ingrest service install` brings the panel back.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root")
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
	e, err := openEnv(ctx, *cfgPath)
	if err != nil {
		return err
	}
	defer e.Close()
	rts := systemRuntimes(ctx, e.sockets(ctx))
	defer func() {
		for _, rt := range rts {
			rt.Close()
		}
	}()
	keep := *keepWeb
	if _, err := os.Stat(edge.PathsFor(e.cfg).DetachedReadme()); err == nil && !flagSet(fs, "keep-web") {
		keep = true
	}
	p, err := planUninstall(ctx, e, rts, *purge, keep)
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	save := filepath.Join(*saveTo, "ingrest-"+stamp)
	if *purge {
		p.dataKeep = append(p.dataKeep, save)
	}
	printPlan(e, p, *purge, save)
	if p.outbound {
		return errors.New("DNS or connection tracking is on: turn them off on the Outbound page first, so Docker and this host get their old settings back")
	}
	if len(p.pitr) > 0 {
		return fmt.Errorf("point-in-time recovery is on for %s: turn it off on the Databases page first, otherwise PostgreSQL keeps every WAL file once the panel is gone", strings.Join(p.pitr, ", "))
	}
	if !*yes {
		fmt.Println("\nNothing was changed. Run again with --yes to proceed.")
		return nil
	}
	if *purge {
		if err := saveHandover(ctx, e, p, save); err != nil {
			return fmt.Errorf("save the panel archive (nothing was removed): %w", err)
		}
		fmt.Printf("\nSaved %s\n", save)
	}
	var errs []error
	step := func(what string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
			fmt.Printf("  failed: %s: %v\n", what, err)
			return
		}
		fmt.Printf("  removed %s\n", what)
	}
	fmt.Println()
	if p.unit {
		if err := systemd.Run(ctx, "disable", "--now", serviceName); err != nil {
			return err
		}
		fmt.Printf("  stopped %s\n", serviceName)
	} else if systemd.IsActive(ctx, serviceName) {
		if err := systemd.Run(ctx, "stop", serviceName); err != nil {
			return err
		}
	}
	panel.DisarmGuards(ctx)
	if p.web != nil {
		if err := detachEdge(ctx, e, p.web); err != nil {
			return fmt.Errorf("keep the web server: %w", err)
		}
		fmt.Printf("  detached the web server: see %s\n", p.web.paths.DetachedReadme())
	}
	for _, c := range p.containers {
		cli, err := engine.APIOf(c.rt)
		if err == nil {
			_, err = cli.ContainerRemove(ctx, c.id, client.ContainerRemoveOptions{Force: true})
		}
		if cerrdefs.IsNotFound(err) {
			err = nil
		}
		step("container "+c.name+" ("+c.rt.Name()+")", err)
	}
	for _, v := range p.volumes {
		cli, err := engine.APIOf(v.rt)
		if err == nil {
			_, err = cli.VolumeRemove(ctx, v.name, client.VolumeRemoveOptions{})
		}
		if cerrdefs.IsNotFound(err) {
			err = nil
		}
		step("volume "+v.name+" ("+v.rt.Name()+")", err)
	}
	for _, im := range p.images {
		cli, err := engine.APIOf(im.rt)
		if err == nil {
			_, err = cli.ImageRemove(ctx, im.id, client.ImageRemoveOptions{PruneChildren: true})
		}
		switch {
		case err == nil, cerrdefs.IsNotFound(err):
			fmt.Printf("  removed image %s (%s)\n", im.name, im.rt.Name())
		default:
			fmt.Printf("  kept image %s (%s): %v\n", im.name, im.rt.Name(), err)
		}
	}
	if p.edgeProxy && !p.keepWeb {
		step("container discovery "+edge.ProxyUnit, removeEdgeProxy(ctx))
	}
	if run := edge.PathsFor(e.cfg).Run; safeRoot(run) && !p.keepWeb {
		step(run, os.RemoveAll(run))
	}
	if p.nft {
		out, err := exec.CommandContext(ctx, "nft", "delete", "table", "inet", "ingrest").CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		step("firewall table inet ingrest", err)
	}
	if p.bootFW {
		step("firewall rules at boot ("+firewall.BootUnit+")", firewall.RemoveBoot(ctx, firewallDir(e), firewall.OSCmd))
	}
	if p.unit {
		step(unitPath, removeUnit(ctx))
	}
	if safeRoot(e.cfg.Paths.Run) {
		if _, err := removeExcept(e.cfg.Paths.Run, p.runKeep); err != nil {
			step(e.cfg.Paths.Run, err)
		} else {
			fmt.Printf("  removed %s\n", e.cfg.Paths.Run)
		}
	}
	if p.worker && !p.keepWeb {
		step("system user "+edge.WorkerUser, removeWorker(ctx))
	}
	if *purge {
		e.Close()
		for _, d := range []struct {
			path string
			keep []string
		}{
			{e.cfg.Dir(), p.configKeep},
			{e.cfg.Paths.Data, p.dataKeep},
			{e.cfg.Paths.Edge, p.edgeKeep},
		} {
			if !safeRoot(d.path) {
				fmt.Printf("  kept %s: not a dedicated panel directory\n", d.path)
				continue
			}
			keep := append(slices.Clone(d.keep), e.cfg.Paths.Sites, e.cfg.Paths.Stacks, e.cfg.Paths.Apps)
			if slices.Contains(keep, d.path) {
				fmt.Printf("  kept %s\n", d.path)
				continue
			}
			kept, err := removeExcept(d.path, keep)
			if err == nil && kept {
				fmt.Printf("  cleaned %s (kept the paths listed above)\n", d.path)
				continue
			}
			step(d.path, err)
		}
		if p.link {
			step(binaryLink, os.Remove(binaryLink))
		}
		if p.binary != "" {
			step(p.binary, os.Remove(p.binary))
		}
		removeEmptyParents(e.cfg.Dir(), e.cfg.Paths.Data, e.cfg.Paths.Edge, installedBinary)
	}
	fmt.Println()
	if len(errs) > 0 {
		fmt.Println("Some steps failed; fix the cause and run the same command again: it skips what is already gone.")
		return errors.Join(errs...)
	}
	if *purge {
		fmt.Printf("Done. The panel is gone; %s holds the panel archive and keys.txt with the backup and database passwords.\n", save)
		if p.binaryNote != "" {
			fmt.Println(p.binaryNote)
		}
	} else {
		fmt.Println("Done. The panel config and data stay: run `ingrest service install` to bring the panel back, or `ingrest uninstall --purge --yes` to delete them.")
	}
	return nil
}

func systemRuntimes(ctx context.Context, sockets []string) []engine.Runtime {
	seen := map[string]bool{}
	var out []engine.Runtime
	for _, s := range sockets {
		real, err := filepath.EvalSymlinks(s)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		rt, err := engine.Connect(ctx, real)
		if err != nil {
			continue
		}
		out = append(out, rt)
	}
	return out
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func planUninstall(ctx context.Context, e *env, rts []engine.Runtime, purge, keepWeb bool) (*uninstallPlan, error) {
	p := &uninstallPlan{keepWeb: keepWeb, notes: map[string]string{}}
	for _, f := range []string{egress.UnitPath, egress.SysctlFile} {
		if _, err := os.Stat(f); err == nil {
			p.outbound = true
		}
	}
	if keepWeb {
		web, err := planEdge(ctx, e)
		if err != nil {
			return nil, err
		}
		p.web = web
		ap := edge.PathsFor(e.cfg)
		p.runKeep = []string{ap.Upstreams}
	}
	if _, err := os.Stat(edge.ProxyUnitPath); err == nil {
		p.edgeProxy = true
	}
	for _, rt := range rts {
		if err := planRuntime(ctx, rt, p, keepWeb); err != nil {
			return nil, fmt.Errorf("%s: %w", rt.Name(), err)
		}
	}
	p.nft = exec.CommandContext(ctx, "nft", "list", "table", "inet", "ingrest").Run() == nil
	p.bootFW = firewall.HasBoot(firewallDir(e))
	if _, err := user.Lookup(edge.WorkerUser); err == nil {
		p.worker = true
	}
	if _, err := os.Stat(unitPath); err == nil {
		p.unit = true
	}
	if err := planKept(ctx, e, p); err != nil {
		return nil, err
	}
	if purge {
		planBinary(ctx, p)
		data := e.cfg.Paths.Data
		if keepWeb {
			ap := edge.PathsFor(e.cfg)
			p.edgeKeep = append(p.edgeKeep, ap.Edge)
			p.notes[ap.Edge] = "config, certificates, logs and cache of the web server that keeps running"
		}
		for _, d := range dataKept {
			if path := filepath.Join(data, d.dir); nonEmpty(path) {
				p.dataKeep = append(p.dataKeep, path)
				p.notes[path] = d.why
			}
		}
		archives, _ := filepath.Glob(filepath.Join(data, "backups", "ingrest-*.tar.gz"))
		for _, a := range archives {
			p.dataKeep = append(p.dataKeep, a)
			p.notes[a] = "panel archive from ingrest backup"
		}
		if len(p.procs) > 0 {
			path := filepath.Join(e.cfg.Dir(), "procs")
			p.configKeep = append(p.configKeep, path)
			p.notes[path] = "environment files the managed process units read"
		}
	}
	return p, nil
}

func planRuntime(ctx context.Context, rt engine.Runtime, p *uninstallPlan, keepWeb bool) error {
	cli, err := engine.APIOf(rt)
	if err != nil {
		return err
	}
	res, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", edge.LabelSystem)})
	if err != nil {
		return err
	}
	for _, c := range res.Items {
		_, once := c.Labels[labelOnce]
		if !once && !slices.Contains(panelRoles, c.Labels[edge.LabelRole]) && !slices.Contains(panelComponents, c.Labels[labelComponent]) {
			continue
		}
		if keepWeb && c.Labels[edge.LabelRole] == edge.RoleEdge {
			continue
		}
		name := c.ID[:12]
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		p.containers = append(p.containers, rtObject{rt: rt, id: c.ID, name: name})
	}
	for _, v := range []string{buildkitName, apps.RailpackVolume} {
		if _, err := cli.VolumeInspect(ctx, v, client.VolumeInspectOptions{}); err == nil {
			p.volumes = append(p.volumes, rtObject{rt: rt, id: v, name: v})
		}
	}
	imgs, err := cli.ImageList(ctx, client.ImageListOptions{All: true, Filters: client.Filters{}.Add("label", edge.LabelImage)})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	refs := slices.Compact(slices.Sorted(slices.Values([]string{
		apps.BuildkitImage, apps.CurrentBuildkit(), apps.RailpackFrontend, apps.CurrentRailpack(), vulns.TrivyImage, vulns.CurrentTrivy(),
	})))
	if keepWeb {
		imgs.Items = nil
	}
	for _, im := range imgs.Items {
		name := im.ID
		if len(im.RepoTags) > 0 {
			name = im.RepoTags[0]
		}
		seen[im.ID] = true
		p.images = append(p.images, rtObject{rt: rt, id: im.ID, name: name})
	}
	for _, ref := range refs {
		ins, err := cli.ImageInspect(ctx, ref)
		if err != nil || seen[ins.ID] {
			continue
		}
		seen[ins.ID] = true
		name, _, _ := strings.Cut(ref, "@")
		p.images = append(p.images, rtObject{rt: rt, id: ins.ID, name: name})
	}
	return nil
}

func planKept(ctx context.Context, e *env, p *uninstallPlan) error {
	q := e.st.Q
	sites, err := q.ListSites(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, s := range sites {
		p.sites = append(p.sites, s.Name)
	}
	stacks, err := q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, s := range stacks {
		p.stacks = append(p.stacks, s.Name+" ("+s.Dir+")")
	}
	appRows, err := q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, a := range appRows {
		p.apps = append(p.apps, a.Name)
	}
	procs, err := q.ListProcesses(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, pr := range procs {
		p.procs = append(p.procs, "ingrest-proc-"+pr.Name+".service")
	}
	users, err := q.ListRootlessUsers(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, u := range users {
		p.rootless = append(p.rootless, u.Username)
	}
	if p.pg, err = postgres.NewService(postgres.Deps{Store: e.st, Box: e.box}).Handover(ctx); err != nil {
		return err
	}
	for _, h := range p.pg {
		if h.Pitr {
			p.pitr = append(p.pitr, h.Name)
		}
	}
	for _, g := range hostSettingGlobs {
		m, _ := filepath.Glob(g)
		p.hostFiles = append(p.hostFiles, m...)
	}
	bak := "/etc/docker/daemon.json.ingrest-bak"
	if f := engine.Detect(ctx, nil, "").ConfigFile; f != "" {
		bak = f + ".ingrest-bak"
	}
	if _, err := os.Stat(bak); err == nil {
		p.hostFiles = append(p.hostFiles, bak)
	}
	return nil
}

func (e *env) sockets(ctx context.Context) []string {
	return engine.Detect(ctx, e.cfg.RuntimeSockets, runtimes.ManualSocket(ctx, e.st)).Sockets
}

func planBinary(ctx context.Context, p *uninstallPlan) {
	bin, err := os.Executable()
	if err == nil {
		bin, err = filepath.EvalSymlinks(bin)
	}
	switch {
	case err != nil:
		return
	case bin == installedBinary:
		p.binary = bin
		if dst, err := os.Readlink(binaryLink); err == nil && dst == installedBinary {
			p.link = true
		}
	case exec.CommandContext(ctx, "dpkg", "-S", bin).Run() == nil:
		p.binaryNote = "The binary " + bin + " belongs to a package: remove it with apt remove ingrest."
	case exec.CommandContext(ctx, "rpm", "-qf", bin).Run() == nil:
		p.binaryNote = "The binary " + bin + " belongs to a package: remove it with dnf remove ingrest."
	default:
		p.binaryNote = "The binary " + bin + " stays: it is not in " + installedBinary + "."
	}
}

func printPlan(e *env, p *uninstallPlan, purge bool, save string) {
	cfg := e.cfg
	item := func(format string, args ...any) { fmt.Printf("  - "+format+"\n", args...) }
	list := func(names []string) string {
		if len(names) > 8 {
			return strings.Join(names[:8], ", ") + fmt.Sprintf(" and %d more", len(names)-8)
		}
		return strings.Join(names, ", ")
	}
	fmt.Println("Remove:")
	if p.unit {
		item("service %s (%s, %s)", serviceName, unitPath, tmpfilesPath)
	}
	if p.keepWeb {
		item("runtime directory %s (except %s)", cfg.Paths.Run, edge.PathsFor(cfg).Upstreams)
	} else {
		item("runtime directories %s, %s", cfg.Paths.Run, edge.PathsFor(cfg).Run)
	}
	if p.edgeProxy && !p.keepWeb {
		item("container discovery %s (%s, %s)", edge.ProxyUnit, edge.ProxyUnitPath, edge.TmpfilesPath)
	}
	for _, c := range p.containers {
		item("container %s (%s)", c.name, c.rt.Name())
	}
	for _, v := range p.volumes {
		item("volume %s (%s): build cache", v.name, v.rt.Name())
	}
	for _, im := range p.images {
		item("image %s (%s), unless something else uses it", im.name, im.rt.Name())
	}
	if p.nft {
		item("firewall table inet ingrest: the host keeps no firewall rules from the panel")
	}
	if p.bootFW {
		item("%s and its saved rules: the firewall does not come back at boot", firewall.BootUnit)
	}
	if p.worker && !p.keepWeb {
		item("system user %s", edge.WorkerUser)
	}
	if purge {
		item("%s: config, master key, panel TLS", cfg.Dir())
		item("%s: the panel database (lists of sites, apps, databases, backups, users, jobs, metrics), tools", cfg.Paths.Data)
		if !p.keepWeb {
			item("%s: web server config, certificates, logs and cache", cfg.Paths.Edge)
		}
		if p.binary != "" {
			item("binary %s", p.binary)
		}
		if p.link {
			item("link %s", binaryLink)
		}
		fmt.Println("\nSave first:")
		item("%s/panel.tar.gz: config, master key, TLS and database (restore the panel from it later)", save)
		item("%s/keys.txt: backup repository and PostgreSQL passwords", save)
	}
	fmt.Println("\nKeep:")
	if p.web != nil {
		item("the web server %s on %s, serving the sites as configured now (%s)", edge.ContainerName, p.web.runtime, p.web.socket)
		item("%s and its rotation timer %s, run by a copy of the binary in %s", edge.ProxyUnit, edgeRotateTimer, p.web.paths.DetachedBin())
		item("system user %s (the web server workers)", edge.WorkerUser)
	}
	if len(p.sites) > 0 {
		item("sites: %s (files in %s)", list(p.sites), cfg.Paths.Sites)
	} else {
		item("site files in %s", cfg.Paths.Sites)
	}
	if len(p.apps) > 0 {
		item("deployed apps and their containers: %s", list(p.apps))
	}
	if len(p.stacks) > 0 {
		item("stacks and library apps: %s", list(p.stacks))
	}
	for _, h := range p.pg {
		if h.Container != "" {
			item("PostgreSQL %s: container %s, volume and data, %s:%d", h.Name, h.Container, h.Host, h.Port)
		}
	}
	if len(p.procs) > 0 {
		item("managed processes: %s", list(p.procs))
	}
	if len(p.rootless) > 0 {
		item("rootless Docker users and their containers: %s", list(p.rootless))
	}
	item("all other containers, images, volumes and networks; Docker itself")
	item("backup repositories in their storages")
	for _, k := range slices.Concat(p.edgeKeep, p.dataKeep, p.configKeep) {
		if why := p.notes[k]; purge && why != "" {
			item("%s: %s", k, why)
		}
	}
	if len(p.hostFiles) > 0 {
		item("host settings made through the panel (delete them by hand if unwanted):")
		for _, f := range p.hostFiles {
			fmt.Printf("      %s\n", f)
		}
	}
	fmt.Println("\nStops working:")
	if p.web != nil {
		item("the web server config can only be changed by hand; the panel address answers 502")
		if len(p.web.certs) > 0 {
			item("certificates are no longer renewed; the first one expires %s", p.web.certs[0].expires)
		}
	} else {
		item("sites and apps are no longer served on ports 80/443: the web server goes away with the panel (keep it with --keep-web)")
	}
	item("scheduled backups, panel cron jobs, certificate renewal, alerts and security scans")
	if p.outbound {
		fmt.Println("\nBlocked:")
		item("DNS or connection tracking is on: turn them off on the Outbound page first")
	}
	if len(p.pitr) > 0 {
		fmt.Println("\nBlocked:")
		item("point-in-time recovery is on for %s: turn it off on the Databases page first", list(p.pitr))
	}
}

func saveHandover(ctx context.Context, e *env, p *uninstallPlan, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := writeBackup(ctx, e.cfg, filepath.Join(dir, "panel.tar.gz")); err != nil {
		return err
	}
	pg := postgres.NewService(postgres.Deps{Store: e.st, Box: e.box})
	keys, err := backups.NewService(backups.Deps{Store: e.st, Box: e.box, Data: e.cfg.Paths.Data, PG: pg}).ExportKeys(ctx)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.Write(keys)
	for _, h := range p.pg {
		b.WriteString("\n# PostgreSQL " + h.Name)
		if h.Container != "" {
			b.WriteString(" (container " + h.Container + ")")
		}
		b.WriteString("\n")
		fmt.Fprintf(&b, "PGHOST='%s' PGPORT='%d' PGUSER='%s' PGPASSWORD='%s' PGDATABASE='%s'\n", h.Host, h.Port, h.User, h.Password, h.Database)
	}
	if err := os.WriteFile(filepath.Join(dir, "keys.txt"), []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "README.txt"), []byte(restoreReadme(e.cfg.Dir(), e.cfg.Paths.Data)), 0o600)
}

func restoreReadme(cfgDir, data string) string {
	return `This directory was written by ingrest uninstall --purge.

keys.txt      passwords of the backup repositories and PostgreSQL instances
panel.tar.gz  panel config, master key, TLS and database

To bring the panel back with its sites, apps, databases and backup sets:

  mkdir -p /tmp/ingrest-restore && tar xzf panel.tar.gz -C /tmp/ingrest-restore
  install -d -m700 ` + cfgDir + ` ` + data + `
  cp -a /tmp/ingrest-restore/ingrest/config.yaml /tmp/ingrest-restore/ingrest/master.key /tmp/ingrest-restore/ingrest/tls ` + cfgDir + `/
  cp -a /tmp/ingrest-restore/ingrest/ingrest.db ` + data + `/
  install -D -m755 <ingrest binary> ` + installedBinary + `
  ln -sfn ` + installedBinary + ` ` + binaryLink + `
  ingrest service install

The web server is rebuilt on start. Certificates are issued again (ACME) or regenerated (self-signed);
uploaded certificates have to be uploaded again.
`
}

func removeEdgeProxy(ctx context.Context) error {
	if err := systemd.Run(ctx, "disable", "--now", edge.ProxyUnit); err != nil {
		return err
	}
	for _, f := range []string{edge.ProxyUnitPath, edge.TmpfilesPath} {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return systemd.Run(ctx, "daemon-reload")
}

func removeUnit(ctx context.Context) error {
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(tmpfilesPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return systemd.Run(ctx, "daemon-reload")
}

func removeWorker(ctx context.Context) error {
	if out, err := exec.CommandContext(ctx, "userdel", edge.WorkerUser).CombinedOutput(); err != nil {
		return fmt.Errorf("userdel: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if _, err := user.LookupGroup(edge.WorkerUser); err == nil {
		if out, err := exec.CommandContext(ctx, "groupdel", edge.WorkerUser).CombinedOutput(); err != nil {
			return fmt.Errorf("groupdel: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func safeRoot(path string) bool {
	clean := filepath.Clean(path)
	return filepath.IsAbs(path) && clean == path && !slices.Contains(protectedRoots, clean) && strings.Count(clean, "/") >= 2
}

func removeEmptyParents(paths ...string) {
	for _, p := range paths {
		for dir := filepath.Dir(p); safeRoot(dir); dir = filepath.Dir(dir) {
			if os.Remove(dir) != nil {
				break
			}
		}
	}
}

func nonEmpty(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

func removeExcept(root string, keep []string) (bool, error) {
	inside := false
	for _, k := range keep {
		k = filepath.Clean(k)
		if k == root || strings.HasPrefix(root, k+"/") {
			return true, nil
		}
		if strings.HasPrefix(k, root+"/") {
			inside = true
		}
	}
	if !inside {
		return false, os.RemoveAll(root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return true, err
	}
	var errs []error
	for _, en := range entries {
		if _, err := removeExcept(filepath.Join(root, en.Name()), keep); err != nil {
			errs = append(errs, err)
		}
	}
	return true, errors.Join(errs...)
}
