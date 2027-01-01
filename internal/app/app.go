package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/hostaddr"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/httpx"

	"github.com/ingrest-dev/ingrest/internal/agent"
	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/aievents"
	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/analytics"
	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/certs"
	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/components/catalog"
	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/coreapi"
	"github.com/ingrest-dev/ingrest/internal/cron"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/egress"
	"github.com/ingrest-dev/ingrest/internal/egress/dnsbin"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fail2ban"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/files"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/geoip"
	"github.com/ingrest-dev/ingrest/internal/guard"
	"github.com/ingrest-dev/ingrest/internal/hints"
	"github.com/ingrest-dev/ingrest/internal/hostsys"
	"github.com/ingrest-dev/ingrest/internal/idempotency"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/library"
	"github.com/ingrest-dev/ingrest/internal/logs"
	"github.com/ingrest-dev/ingrest/internal/maint"
	"github.com/ingrest-dev/ingrest/internal/mcpserver"
	"github.com/ingrest-dev/ingrest/internal/mesh"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/migrate"
	"github.com/ingrest-dev/ingrest/internal/netifs"
	"github.com/ingrest-dev/ingrest/internal/netmatch"
	"github.com/ingrest-dev/ingrest/internal/node"
	"github.com/ingrest-dev/ingrest/internal/notices"
	"github.com/ingrest-dev/ingrest/internal/oauth"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/pairing"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/procs"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/reboot"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/replication"
	"github.com/ingrest-dev/ingrest/internal/report"
	"github.com/ingrest-dev/ingrest/internal/rootless"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/server"
	"github.com/ingrest-dev/ingrest/internal/shield"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/sshd"
	"github.com/ingrest-dev/ingrest/internal/stacks"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/summary"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/terminal"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
	"github.com/ingrest-dev/ingrest/internal/tools"
	"github.com/ingrest-dev/ingrest/internal/updates"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/version"
	"github.com/ingrest-dev/ingrest/internal/vulns"
	"github.com/ingrest-dev/ingrest/internal/waf"
	"github.com/ingrest-dev/ingrest/web"
)

type App struct {
	keptAllow  *httpx.PrefixSet
	keptIPs    []string
	flushers   sync.WaitGroup
	async      background
	libUpdates reuse[[]alerts.LibraryUpdate]
	ctrUpdates reuse[[]alerts.ContainerUpdate]
	Drift      *drift.Board
	History    *updlog.Log
	Updates    *updates.Service
	Components *components.Service
	Config     *config.Config
	Store      *store.Store
	Box        *secrets.Box
	Auth       *auth.Service
	Audit      *audit.Recorder
	Term       *terminal.Manager
	TermUsers  *terminal.Users
	Files      *files.Service
	Uploads    *files.Uploads
	Broker     *events.Broker
	Jobs       *jobs.Runner
	Engines    *engine.Discovery
	Nodes      *node.Service
	Edge       *edge.Manager
	Sites      *sites.Service
	Certs      *certs.Service
	SSH        *sshd.Service
	Fail2ban   *fail2ban.Service
	FW         *firewall.Service
	GeoIP      *geoip.Service
	Shield     *shield.Service
	Monitor    *shield.Monitor
	Ctrs       *containers.Service
	Stacks     *stacks.Service
	Apps       *apps.Service
	Cron       *cron.Service
	Sys        *systasks.Service
	Procs      *procs.Service
	Rootless   *rootless.Rootless
	publish    func(api.Change)
	hub        *realtime.Hub
	bans       *realtime.Coalesced
	PG         *postgres.Service
	Backups    *backups.Service
	Repl       *replication.Service
	Library    *library.Service
	Logs       *logs.Service
	Mesh       *mesh.Service
	Panel      *panel.Service
	Crash      *crash.Service
	Maint      *maint.Service
	Analytics  *analytics.Service
	Egress     *egress.Service
	Guard      *guard.Service
	AIEvents   *aievents.Service
	Vulns      *vulns.Service
	AI         *ai.Service
	OS         *osupdates.Service
	Runtimes   *runtimes.Service
	Host       *hostsys.Service
	HostAddr   *hostaddr.Service
	Metrics    *metrics.Service
	Alerts     *alerts.Service
	Reboot     *reboot.Service
	Tools      *tools.Tools
	Regs       *registries.Service
	Agent      *agent.Agent
	Controller *agent.Controller
	Server     *server.Server
	MCP        *mcpserver.Server
	Idem       *idempotency.Store
	OAuth      *oauth.Service
	Pairing    *pairing.Service
	Summary    *summary.Service
}

func New(ctx context.Context, cfg *config.Config) (*App, error) {
	box, err := secrets.LoadKey(cfg.MasterKeyPath())
	if err != nil {
		return nil, err
	}
	st, err := store.OpenMigrated(ctx, cfg.DatabasePath())
	if err != nil {
		return nil, err
	}
	broker := events.NewBroker()
	a := &App{
		Drift:   drift.New(),
		History: updlog.New(st),
		Config:  cfg,
		Store:   st,
		Box:     box,
		Audit:   audit.NewRecorder(st),
		Broker:  broker,
		Jobs:    jobs.NewRunner(st, broker, 4),
		Metrics: metrics.NewService(st, broker),
	}
	if a.Auth, err = auth.NewService(cfg, st, box); err != nil {
		st.Close()
		return nil, err
	}
	if len(cfg.Dev.RateLimitExempt) > 0 {
		slog.Warn("dev.rate_limit_exempt is set: these addresses skip per-address request, sign-in and OAuth limits (an account lock still applies); never use this in production", "addrs", cfg.Dev.RateLimitExempt)
	}
	if cfg.Dev.InsecureSkip2FA {
		slog.Warn("dev.insecure_skip_2fa is on: sign-in and sudo do not ask for a second factor; never use this in production")
	}
	if err := panel.EnsurePublicPath(cfg); err != nil {
		slog.Error("public path: MCP and OAuth stay under the entry path on the public address", "err", err)
	}
	if err := panel.AdoptMeshPanel(ctx, st, cfg); err != nil {
		slog.Error("move the private network restriction to the panel listen", "err", err)
	}
	if a.Server, err = server.New(cfg, a.Auth, box, a.Audit, web.Dist()); err != nil {
		st.Close()
		return nil, err
	}
	coreapi.Register(a.Server.Registry(), coreapi.Deps{
		Auth:          a.Auth,
		Store:         st,
		Jobs:          a.Jobs,
		Broker:        broker,
		SessionCookie: server.SessionCookie,
		OnLogin:       a.onLogin,
	})
	a.Regs = registries.NewService(st, box)
	registries.Register(a.Server.Registry(), a.Regs)
	notices.Register(a.Server.Registry(), web.Notices())
	sockets := cfg.RuntimeSockets
	if len(sockets) == 0 {
		sockets = engine.DefaultSockets
	}
	a.Tools = tools.New(filepath.Join(cfg.Paths.Data, "tools"))
	a.Tools.Sweep(time.Hour)
	a.Tools.Drop("cosign")
	a.Tools.Drop("trivy")
	a.Tools.Drop("buildctl")
	a.Tools.Drop("railpack")
	a.Tools.Drop("docker-compose")
	a.Engines = engine.NewDiscovery(sockets)
	a.Engines.SetResolver(func(ctx context.Context) engine.Layout {
		return engine.Detect(ctx, cfg.RuntimeSockets, runtimes.ManualSocket(ctx, st))
	}, a.socketChanged)
	a.Edge = edge.NewManager(edge.PathsFor(cfg), st, a.Engines, edge.OSHost{})
	a.Edge.SetImageChannel(edgeChannel(cfg, func(ctx context.Context) (updpolicy.KindPolicy, error) {
		p, err := updpolicy.Load(ctx, st)
		return p.Deps, err
	}))
	a.Edge.SetDrift(a.Drift)
	a.Edge.SetArmor(edge.NewHostArmor())
	a.Edge.SetHistory(a.History)
	a.Metrics.SetEdge(a.Edge)
	a.HostAddr = hostaddr.New(context.Background(), hostaddr.Deps{
		Store: st, Domains: func(ctx context.Context) ([]string, error) { return a.Panel.Domains(ctx) },
		OnChange: func() {
			for tag, scope := range map[string]string{"Host": "system:read", "Nodes": "nodes:read", "Panel": "panel:read"} {
				a.hub.Publish(api.Change{Op: "setExternalAddress", Tag: tag, Scope: scope})
			}
			a.async.Go(func(ctx context.Context) {
				if err := a.Fail2ban.Refresh(ctx); err != nil {
					slog.Warn("fail2ban after an external address change", "err", err)
				}
				if a.Monitor != nil {
					a.Monitor.RefreshProtected(ctx)
				}
			})
		},
	})
	hostaddr.Register(a.Server.Registry(), a.HostAddr)
	local := node.NewLocal(a.Engines, a.Edge)
	a.Nodes = node.NewService(st, local)
	a.Nodes.SetExternal(a.HostAddr.External)
	node.Register(a.Server.Registry(), a.Nodes)
	edge.Register(a.Server.Registry(), a.Edge, a.Jobs)
	edge.RegisterStubs(a.Server.Registry(), a.Edge)
	edge.RegisterCacheZones(a.Server.Registry(), a.Edge)
	edge.RegisterFiles(a.Server.Registry(), a.Edge)
	ap := a.Edge.Paths()
	a.Certs = certs.NewService(st, box, a.Jobs, a.Engines, certs.Paths{Certs: ap.Certs, ACME: ap.ACME, Export: certsExportDir(cfg)})
	a.Certs.SetDrift(a.Drift)
	certs.Register(a.Server.Registry(), a.Certs)
	a.GeoIP = geoip.NewService(st, box, a.Jobs, ap.GeoIP)
	geoip.Register(a.Server.Registry(), a.GeoIP)
	a.Sites = sites.NewService(st, a.Edge, a.Certs)
	a.Sites.SetContainers(a.containers)
	sites.Register(a.Server.Registry(), a.Sites)
	a.Certs.SetHooks(certs.Hooks{InUse: a.certInUse, Changed: a.certChanged, EdgeUp: a.edgeUp, Inbound: a.acmeInbound, OpenInbound: a.openACME})
	a.Sites.SetInboundHint(a.acmeInbound)
	a.Sites.SetGeoIP(a.geoipFiles)
	a.SSH = sshd.NewService(sshd.DefaultPaths(), nil)
	a.SSH.SetWatch(st, a.Drift)
	a.SSH.SetListeners(func() ([]sshd.Listener, error) {
		list, err := firewall.TCPListeners()
		out := make([]sshd.Listener, 0, len(list))
		for _, l := range list {
			out = append(out, sshd.Listener{Addr: l.Addr, Port: l.Port, IPv4: l.IPv4, IPv6: l.IPv6})
		}
		return out, err
	})
	a.FW = firewall.NewService(st, hostNFT, firewall.Env{
		PanelPort: listenPort(cfg.Listen),
		PublicPort: func() int {
			if a.Server.PublicClosed() {
				return 0
			}
			return listenPort(a.Server.PublicAddr())
		},
		NodePort: func() int {
			if a.Controller == nil {
				return 0
			}
			return a.Controller.EndpointPort()
		},
		PanelAudience:    a.panelAudience,
		PublicInterfaces: a.Server.PublicInterfaces,
		SSHPorts:         a.SSH.Ports,
		SitePorts:        a.sitePorts,
		SiteNames:        a.siteNames,
		PanelKept:        func() (*httpx.PrefixSet, []string) { return a.keptAllow, a.keptIPs },
		Runtimes: func(ctx context.Context) []engine.Runtime {
			rts, _ := a.Engines.All(ctx)
			return rts
		},
		Bridges:    func(ctx context.Context) ([]string, error) { return a.Ctrs.BridgeNames(ctx) },
		Countries:  a.GeoIP.CountryNetworks,
		Country:    func(ip netip.Addr) string { return a.GeoIP.Lookup(ip).Country },
		ASNs:       a.GeoIP.ASNNetworks,
		ASN:        func(ip netip.Addr) uint32 { return a.GeoIP.Lookup(ip).ASN },
		ListsDir:   filepath.Join(cfg.Paths.Data, "firewall-lists"),
		Workloads:  a.firewallWorkloads,
		HostNeeds:  a.firewallNeeds,
		Cmd:        firewall.OSCmd,
		ForwardDir: filepath.Join(cfg.Paths.Data, "firewall"),
		BootDir:    filepath.Join(cfg.Paths.Data, "firewall"),
		DaemonFile: func(ctx context.Context) string { return a.Engines.Layout(ctx).ConfigFile },
		Drift:      a.Drift,
		Protected:  a.sessionIPs,
		Resolver: func(ctx context.Context) string {
			if a.Egress == nil {
				return ""
			}
			return a.Egress.ResolverSubnet(ctx)
		},

		PeerPorts:       a.peerPorts,
		Uplinks:         firewall.Uplinks,
		RepairNetwork:   a.repairNetwork,
		NetworkExpected: a.networkExpected,
	})
	a.Fail2ban = fail2ban.NewService(fail2ban.OSRunner{}, fail2ban.DefaultPaths(), fail2ban.Env{SSHPorts: a.SSH.Ports, Protected: a.protected})
	a.FW.SetFail2ban(a.Fail2ban.JailOf)
	if err := a.adoptAllowIPs(ctx); err != nil {
		return nil, err
	}
	a.FW.OnPanelAccess(a.setPanelAllow)
	panelSet, err := a.FW.PanelAccess(ctx)
	if err != nil {
		return nil, err
	}
	a.setPanelAllow(panelSet)
	a.SSH.OnChange(func(ctx context.Context) error {
		return errors.Join(a.FW.Refresh(ctx), a.Fail2ban.Refresh(ctx))
	})
	a.Sites.OnChange(func(ctx context.Context) error {
		if a.Monitor != nil {
			a.Monitor.RefreshScopes(ctx)
		}
		return a.FW.Refresh(ctx)
	})
	a.Edge.SetProxyNeed(a.Sites.EdgeProxyNeeded)
	if os.Geteuid() == 0 {
		a.Sites.OnProxyNeed(a.Edge.SyncProxy)
	}
	firewall.Register(a.Server.Registry(), a.FW)
	a.Shield = shield.NewService(st, shield.Deps{
		Sites: a.Sites, Allowlist: a.allowlist, GeoIP: a.geoipFiles, Drift: a.Drift,
		BotsFile:    filepath.Join(cfg.Paths.Data, "shield", "bots.json"),
		TrustedBots: a.FW.TrustedBotsOn,
		BotsNow: func() {
			if err := a.Sys.RunNow("shield.bots"); err != nil && !errors.Is(err, systasks.ErrRunning) {
				slog.Warn("download crawler address ranges", "err", err)
			}
		},
		Preview: func(ctx context.Context, req shield.PreviewRequest) (*shield.RulePreview, error) {
			return a.Monitor.Preview(ctx, req)
		},
		CRS:       waf.NewService(waf.Deps{Store: st, Dir: filepath.Join(ap.Conf, "crs")}),
		WAFModule: a.wafModule,
		WAFRules:  filepath.Join(ap.VersionDir(), shield.WAFFile),
		WAFLog:    filepath.Join(ap.Logs, "waf.log"),
	})
	a.Sites.SetGuard(a.Shield.SitesGuard)
	shield.Register(a.Server.Registry(), a.Shield)
	a.FW.OnEntriesChange(func(ctx context.Context, set string) {
		if set != firewall.SetAllow {
			return
		}
		if a.Monitor != nil {
			a.Monitor.RefreshProtected(ctx)
		}
		if err := a.Shield.Refresh(ctx, "shield: allowlist changed"); err != nil {
			slog.Error("refresh shield after allowlist change", "err", err)
		}
		if err := a.Fail2ban.Refresh(ctx); err != nil {
			slog.Error("refresh fail2ban after allowlist change", "err", err)
		}
	})
	a.FW.OnEntryLifted(func(_ context.Context, set, cidr string) {
		if set == firewall.SetBlock && a.Monitor != nil {
			a.Monitor.Forget(cidr)
		}
	})
	var trustedBots atomic.Bool
	trustedBots.Store(a.FW.TrustedBotsOn(ctx))
	a.FW.OnConfirm(func(ctx context.Context) {
		if err := a.Fail2ban.Refresh(ctx); err != nil {
			slog.Error("refresh fail2ban after firewall change", "err", err)
		}
		if a.Monitor != nil {
			a.Monitor.RefreshProtected(ctx)
			if err := a.Monitor.LiftExempt(ctx); err != nil {
				slog.Error("lift excepted edge bans", "err", err)
			}
		}
		if on := a.FW.TrustedBotsOn(ctx); trustedBots.Swap(on) != on {
			if err := a.Shield.TrustedBotsChanged(ctx); err != nil {
				slog.Error("refresh shield after the trusted bots switch", "err", err)
			}
		}
	})
	a.GeoIP.OnUpdate(func(ctx context.Context) error {
		return errors.Join(a.Shield.Refresh(ctx, "shield: GeoIP databases updated"), a.FW.Refresh(ctx))
	})
	a.Analytics = analytics.NewService(st, a.country)
	a.Analytics.SetStatic(a.Edge.TakeStatic)
	analytics.Register(a.Server.Registry(), a.Analytics, a.siteName)
	hints.Register(a.Server.Registry(), hints.NewService(hints.Deps{
		Store:  st,
		LogDir: ap.Logs,
		Site: func(ctx context.Context, id string) (sites.Site, error) {
			s, err := a.Sites.Get(ctx, id)
			if errors.Is(err, sites.ErrNotFound) {
				return sites.Site{}, api.NotFound()
			}
			if err != nil {
				return sites.Site{}, err
			}
			return s.Public(cfg.Paths.Sites), nil
		},
		Shield: func(ctx context.Context, site sites.Site) (hints.ShieldView, error) {
			c, err := a.Shield.Config(ctx)
			return hints.ShieldFor(c, site), err
		},
	}))
	a.Monitor = shield.NewMonitor(st, broker, shield.MonitorDeps{
		AccessLog: filepath.Join(ap.Logs, "access.log"),
		WAFLog:    filepath.Join(ap.Logs, "waf.log"),
		Geo:       a.geo,
		Lists:     a.firewallLists,
		Ban:       a.ban,
		Protected: a.protected,
		Scopes:    a.banScopes,
		Edge: shield.NewEdgeBans(shield.EdgeDeps{
			Store: st, File: ap.BansFile(), GID: a.Edge.WorkerGID, Scopes: a.banScopes,
			Exempt: a.FW.Exempt, Exceptions: a.FW.BanExceptions,
		}),
		OnRequest: a.Metrics.Request,
		OnAccess:  a.Analytics.Record,
		ProbeUA:   alerts.ProbeUA,
	})
	shield.RegisterMonitor(a.Server.Registry(), a.Monitor)
	a.Term = terminal.NewManager(filepath.Join(cfg.Paths.Data, "recordings"), a.Audit, a.Auth.SessionActive)
	a.Term.SetRunDir(filepath.Join(cfg.Paths.Run, "terminal"))
	a.Ctrs = containers.NewService(a.Engines, broker, containers.Deps{Sites: a.containerSites, HostMemory: hostTotalMemory, Registry: a.registryCred, EnsureSite: a.ensureSite, Discovery: a.discoveryKind, Store: st, Box: box, StackManaged: a.stackManaged, StackLibrary: a.stackLibrary, StackID: a.stackID, StackUpdate: a.stackUpdate, StackCanTag: a.stackCanTag, StackRetag: a.stackRetag, Snapshot: a.snapshotVolumes, VolumeBackups: a.volumeBackups, CheckImage: a.checkImage, Fixable: a.fixable, Window: func(ctx context.Context) relchan.Window {
		p, _ := updpolicy.Load(ctx, st)
		return p.Win()
	}, SystemImages: func(ctx context.Context) []string {
		refs := []string{apps.CurrentBuildkit(), apps.CurrentRailpack(), vulns.CurrentTrivy()}
		if a.Guard != nil && a.Guard.Enabled(ctx) {
			refs = append(refs, guard.CurrentImage())
		}
		return refs
	}})
	composeTool := compose.NewTool()
	a.Stacks = stacks.NewService(stacks.Deps{Engines: a.Engines, Store: st, Box: box, Registries: a.registryAuths, Root: cfg.Paths.Stacks, Tool: composeTool, Snapshot: a.snapshotStack, KeyPair: func(ctx context.Context, id string) (string, []byte, error) { return a.Apps.KeyPair(ctx, id) }})
	containers.Register(a.Server.Registry(), a.Ctrs, a.Jobs, a.Term)
	stacks.Register(a.Server.Registry(), a.Stacks, a.Jobs)
	a.Apps = apps.NewService(apps.Deps{
		Engines: a.Engines, Store: st, Box: box, Broker: broker, Hostname: hostsys.LiveHostname, Data: cfg.Paths.Data, Run: cfg.Paths.Run, SitesRoot: cfg.Paths.Sites,
		EnsureSite: a.appSite, SiteAccess: a.appSiteAccess, DeleteSite: a.deleteSiteAndCert, CheckSite: a.checkAppSite, SelfSigned: a.hooksSelfSigned, CheckImage: a.checkImage,
		Drift: a.Drift, Registries: a.registryAuths, AppsRoot: cfg.Paths.Apps, Compose: composeTool,
	})
	a.Sites.SetAfterRollback(a.Apps.ReapplySites)
	a.Server.MountPublic(apps.WebhookPath+"*", http.HandlerFunc(apps.Register(a.Server.Registry(), a.Apps, a.Jobs)))
	sshd.Register(a.Server.Registry(), a.SSH)
	fail2ban.Register(a.Server.Registry(), a.Fail2ban, a.Jobs)
	a.TermUsers = terminal.NewUsers(st, a.SSH, a.Drift, func(op, target string) {
		a.hub.Publish(api.Change{Op: op, Tag: "Terminal", Target: target, Scope: "terminal:read"})
	})
	a.SSH.SetAdmins(a.TermUsers.Admins)
	terminal.Register(a.Server.Registry(), a.Term, a.TermUsers, hostsys.LiveHostname)
	a.Files = files.NewService(files.Paths{Data: cfg.Paths.Data, Config: cfg.Dir(), Edge: cfg.Paths.Edge, Run: cfg.Paths.Run, Conf: ap.Conf, Logs: ap.Logs, Sites: cfg.Paths.Sites, Stacks: cfg.Paths.Stacks, Apps: cfg.Paths.Apps})
	a.Files.SetVolumes(a.volumesDir)
	files.Register(a.Server.Registry(), a.Files, a.Jobs)
	hub := realtime.NewHub(broker, a.Auth.SessionActive)
	a.publish = hub.Publish
	a.Term.Watch(broker)
	a.Server.Registry().OnChange(hub.Publish)
	coreapi.RegisterRealtime(hub, coreapi.Deps{Jobs: a.Jobs, Broker: broker})
	shield.RegisterRealtime(hub, a.Monitor)
	containers.RegisterRealtime(hub, a.Ctrs)
	apps.RegisterRealtime(hub, a.Apps)
	a.PG = postgres.NewService(postgres.Deps{Store: st, Box: box, Drift: a.Drift, History: a.History, Metrics: a.Metrics, Engines: a.Engines, Tools: a.Tools, Data: cfg.Paths.Data, Storage: func(ctx context.Context, id, sub string) (*postgres.WalgStorage, error) {
		return a.Backups.WalgStorage(ctx, id, sub)
	}, StorageAt: func(ctx context.Context, id, sub string, at time.Time) (*postgres.WalgStorage, error) {
		return a.Backups.WalgStorageAt(ctx, id, sub, at)
	}, HoldRefs: func() func() { return a.Backups.HoldRefs() }, HostMemory: hostTotalMemory, OnChange: func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "PostgreSQL", Target: target, Scope: "postgres:read"})
	}, Links: a.pgLinks, Rotated: a.pgRotated, HostAddrs: a.HostAddr.All, FirewallReady: a.FW.FiltersContainers, FirewallChanged: func(ctx context.Context) error {
		return errors.Join(a.FW.Refresh(ctx), a.Fail2ban.Refresh(ctx))
	}})
	postgres.Register(a.Server.Registry(), a.PG, a.Jobs)
	a.Metrics.AddSource(a.PG.PoolerGauges)
	a.Backups = backups.NewService(backups.Deps{
		Store: st, Box: box, Tools: a.Tools, Runner: a.Jobs, PG: a.PG, Databases: a.PG, Containers: a.Ctrs, Data: cfg.Paths.Data, Sockets: filepath.Join(cfg.Paths.Run, "devices"),
		Panel: []string{cfg.Dir(), ap.Certs, ap.ACME, ap.GeoIP}, MasterKey: cfg.MasterKeyPath(), Secrets: liveSecrets(cfg, ap.Certs), OnChange: func(op, target string) {
			hub.Publish(api.Change{Op: op, Tag: "Backups", Target: target, Scope: "backups:read"})
		},
		Drift: a.Drift, ConfigPath: cfg.Path(), ForeignRoots: []string{cfg.Paths.Sites, cfg.Paths.Apps, cfg.Paths.Stacks},
		Lockouts: a.restoreLockouts, StartSwap: a.restoreSwapStarter(), CarryRevoked: panel.CarryRevoked,
		EntryNext: restoredEntryCookie,
	})
	a.PG.SetBackupHold(func(ctx context.Context) bool { return a.Backups.RestoreHold(ctx) != nil })
	backups.Register(a.Server.Registry(), a.Backups, a.Jobs, cron.Timezone)
	migrate.Register(a.Server.Registry(), migrate.NewService(migrate.Deps{
		Stage: a.importStage, Submit: a.Backups.SubmitStaged, Keys: migrateKeys{a.Backups},
		Sites: a.Sites, Certs: a.Certs, Shield: a.Shield, PG: a.PG, CreatePG: a.migratePG, Apps: a.Apps, Registries: a.Regs, Volumes: a.Ctrs, AppsDir: cfg.Paths.Apps, Store: st, Data: cfg.Paths.Data, SitesDir: cfg.Paths.Sites,
	}), a.Jobs)
	a.Library, err = library.NewService(library.Deps{
		Store: st, Box: box, Stacks: a.Stacks, PG: a.PG, Backups: a.Backups, Runtimes: a.PG.RuntimeKinds, Data: cfg.Paths.Data, WebLogs: a.Edge.Paths().Logs,
		EnsureSite: a.librarySite, SiteFree: a.librarySiteFree, DeleteSite: a.deleteSiteAndCert, SiteShield: a.siteShield,
		OnChange: func(op, target string) {
			a.libUpdates.reset()
			hub.Publish(api.Change{Op: op, Tag: "Library", Target: target, Scope: "library:read"})
		},
	})
	if err != nil {
		return nil, err
	}
	library.Register(a.Server.Registry(), a.Library, a.Jobs)
	a.Mesh = mesh.NewService(mesh.Deps{
		OnAddrs:   a.meshAddrs,
		Reconcile: a.Server.Reconcile,
		OnChange: func(op string) {
			hub.Publish(api.Change{Op: op, Tag: "Private network", Scope: "mesh:read"})
		},
	})
	a.Sites.SetMesh(a.Mesh.Addrs)
	a.Sites.SetExternal(a.HostAddr.External)
	for _, old := range []string{sites.PanelSocket, sites.PublicSocket} {
		_ = os.Remove(filepath.Join(ap.Upstreams, old))
	}
	a.Server.SetEdgeSocket(filepath.Join(ap.Panel, sites.PanelSocket), a.Edge.WorkerGID())
	a.Server.SetPublicEdgeSocket(filepath.Join(ap.Panel, sites.PublicSocket))
	a.Panel = panel.NewService(panel.Deps{
		History: a.History,
		Store:   st, Config: cfg, Sites: a.Sites, Server: a.Server, CertOK: a.Certs.Exists, CertFor: a.publicCert, Jobs: a.Jobs, Sockets: ap.Panel, HostIP: a.HostAddr.Interface, Outward: a.HostAddr.Hosts, ControllerHold: a.controllerHold,
		OnAccess:  a.refreshPanelFirewall,
		SetBinds:  a.Server.SetListen,
		Listening: a.Server.Listening,
		EdgeUp:    a.Edge.Healthy,
		Network: func(ip netip.Addr) (uint32, string) {
			info := a.GeoIP.Lookup(ip)
			return info.ASN, info.Org
		},
	})
	a.Components = components.New(components.Deps{Store: st, Known: catalog.Known(), Panel: version.Version, Built: version.BuiltAt(), History: a.History, DropImage: a.dropComponentImage, EngineEpoch: engine.DaemonEpoch, AfterCheck: func(ctx context.Context) {
		if a.Updates != nil {
			a.Updates.ComponentsNow(ctx)
		}
	}, Channel: func(ctx context.Context) (components.Source, error) {
		base, pk, err := a.Panel.Channel()
		if errors.Is(err, panel.ErrNotConfigured) {
			return components.Source{}, components.ErrNotConfigured
		}
		if err != nil {
			return components.Source{}, err
		}
		us, err := a.Panel.UpdateSettings(ctx)
		return components.Source{Base: base, Channel: us.Channel, Key: pk}, err
	}})
	if err := a.Components.Start(ctx); err != nil {
		slog.Warn("components state", "err", err)
	}
	components.Use(a.Components)
	if err := a.Panel.ApplyPublic(ctx); err != nil {
		slog.Warn("public port certificate", "err", err)
	}
	if err := a.Panel.ApplyPanelCert(ctx); err != nil && !errors.Is(err, errNotIssued) {
		slog.Warn("panel domain certificate", "err", err)
	}
	a.Sites.SetPanel(a.Panel.Sites)
	a.Sites.SetPanelDomains(a.Panel.Domains)
	a.Sites.SetPanelPorts(func() []int {
		ports := []int{listenPort(cfg.Listen)}
		for _, b := range a.Server.Listening() {
			addr, _, _ := strings.Cut(b, "@")
			if p := listenPort(addr); p > 0 && !slices.Contains(ports, p) {
				ports = append(ports, p)
			}
		}
		if p := listenPort(a.Server.PublicAddr()); p > 0 {
			ports = append(ports, p)
		}
		if a.Controller != nil {
			if p := a.Controller.EndpointPort(); p > 0 {
				ports = append(ports, p)
			}
		}
		return ports
	})
	a.Auth.SetPasskeyOrigins(a.Panel.PasskeyOrigins)
	a.Panel.RegisterJobs(a.Jobs)
	panel.Register(a.Server.Registry(), a.Panel)
	mesh.Register(a.Server.Registry(), a.Mesh)
	a.Maint = maint.NewService(maint.Deps{
		Store: st, Containers: a.Ctrs, Trash: a.Files, Reopen: a.Edge.Reopen, Backups: a.Backups.LocalPaths,
		LogDir: ap.Logs, DataDir: cfg.Paths.Data, Recordings: filepath.Join(cfg.Paths.Data, "recordings"), TrashDir: a.Files.TrashDir(),
		BuildKit: func(ctx context.Context) (int64, error) {
			u, err := a.Apps.BuildCacheUsage(ctx)
			return u.Reclaimable, err
		},
		PruneBK: func(ctx context.Context) (int64, error) { return a.Apps.PruneBuildCache(ctx, 0) },
		OnChange: func(op, target string) {
			hub.Publish(api.Change{Op: op, Tag: "Disk", Target: target, Scope: "disk:read"})
		},
		FillDays: func(ctx context.Context) map[string]float64 {
			out := map[string]float64{}
			for _, m := range a.Metrics.Mounts(ctx) {
				out[m.Path] = m.Days
			}
			return out
		},
	})
	maint.Register(a.Server.Registry(), a.Maint, a.Jobs)
	a.AI = ai.NewService(ai.Deps{Store: st, Box: box, OnChange: func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "AI", Target: target, Scope: "ai:read"})
	}})
	ai.Register(a.Server.Registry(), a.AI)
	a.Vulns = vulns.NewService(vulns.Deps{
		Store: st, Runner: a.Jobs, Docker: a.dockerRuntime, Data: cfg.Paths.Data, Containers: a.Ctrs.List, RootFS: a.Ctrs.RootFS, Host: vulns.ReadHost, Sites: a.publicSites,
		ExportFS: a.Ctrs.ExportFS, SaveImage: a.Ctrs.SaveImage, Images: a.Ctrs.ListImages,
		SetMaintenance: func(ctx context.Context, id string, on bool, actor string) (bool, error) {
			return a.Sites.SetMaintenance(ctx, id, on, sites.Options{Actor: actor})
		},
		ContainerAction: a.vulnContainerAction, DropImage: a.dropComponentImage, AI: a.AI, RegistryAuth: a.registryLogin, Reschedule: func(key string) { a.Sys.Reschedule(key) },
		OnChange: func(op, target string) {
			hub.Publish(api.Change{Op: op, Tag: "Vulnerabilities", Target: target, Scope: "vulns:read"})
		},
	})
	a.Vulns.Register(a.Jobs)
	vulns.Register(a.Server.Registry(), a.Vulns)
	a.Cron = cron.NewService(cron.Deps{Store: st, Box: box, Containers: a.Ctrs, Backups: a.Backups, Cleanup: a.cronCleanup, Reboot: a.cronReboot, AIReport: aiReport{a}, Edited: func() { a.async.Go(func(ctx context.Context) { a.OS.ApplyHold(ctx) }) }, OnChange: func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "Cron", Target: target, Scope: "cron:read"})
	}})
	cron.Register(a.Server.Registry(), a.Cron)
	a.Sys = systasks.New(st, func() { hub.Publish(api.Change{Op: "system", Tag: "Cron", Scope: "cron:read"}) })
	systasks.Register(a.Server.Registry(), a.Sys)
	a.Procs = procs.NewService(procs.Deps{Store: st, Box: box, Dir: filepath.Join(cfg.Dir(), "procs"), OnChange: func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "Processes", Target: target, Scope: "processes:read"})
	}})
	procs.Register(a.Server.Registry(), a.Procs)
	rootlessChanged := func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "Rootless", Target: target, Scope: "containers:read"})
	}
	users := rootless.New(st, a.Engines, rootlessChanged)
	a.Rootless = users
	users.SetDrift(a.Drift)
	a.Engines.SetUserSockets(users.Sockets)
	rootless.Register(a.Server.Registry(), users, a.Jobs)
	a.Egress = egress.NewService(egress.Deps{
		Store: st, Runner: a.Jobs, Broker: broker, Drift: a.Drift, Data: cfg.Paths.Data, Host: egress.OSHost{},
		Binary: egressBinary, Helper: dnsbin.Install, Containers: a.egressContainers, Bridges: a.Ctrs.BridgeNames, Servers: a.Ctrs.DNSServers, GeoIP: a.GeoIP.Lookup,
		DockerDNS: func(ctx context.Context) ([]string, bool, error) { return a.Runtimes.DockerDNS(ctx) },
		SetDocker: func(ctx context.Context, dns []string, restart bool, log func(string)) error {
			return a.Runtimes.SetDockerDNS(ctx, dns, restart, logWriter(log))
		},
		Users:   a.egressUsers,
		Tailnet: a.Mesh.TailnetSuffix,
		Agent:   func() string { return a.Guard.AgentState(context.Background()) },
		Restart: func(ctx context.Context, _, id string) error {
			_, err := a.Ctrs.Action(ctx, id, "restart")
			return err
		},
		UserDNS:    users.UserDNS,
		SetUserDNS: users.SetUserDNS,
		Firewall:   a.FW.Refresh,
		DaemonMark: func(ctx context.Context, runtime string) (string, error) {
			if user, ok := strings.CutPrefix(runtime, "docker@"); ok {
				return users.DaemonMark(ctx, user)
			}
			return engine.UnitMark(ctx, nil)
		},
		OnChange: func(op string) {
			hub.Publish(api.Change{Op: op, Tag: "Outbound", Scope: "egress:read"})
		},
	})
	egress.Register(a.Server.Registry(), a.Egress)
	a.Guard = guard.NewService(guard.Deps{
		Store: st, Runner: a.Jobs, Drift: a.Drift, Data: cfg.Paths.Data, Panel: panelBinary(), Docker: guard.DockerOf(a.Engines), Host: guard.OSHost{},
		Containers: func(ctx context.Context) ([]containers.ContainerSummary, error) {
			inv, err := a.egressContainers(ctx)
			if err == nil && len(inv.Failed) > 0 {
				err = guard.ErrPartialList
			}
			return inv.Items, err
		},
		OnChange: func(op string) {
			hub.Publish(api.Change{Op: op, Tag: "Runtime", Scope: "runtime:read"})
			if op == "update" || op == "stream" {
				hub.Publish(api.Change{Op: "update", Tag: "Outbound", Scope: "egress:read"})
			}
		},
		OnConnect: a.egressConnect,
		ConnOn:    a.Egress.ConnEnabled,
	})
	guard.Register(a.Server.Registry(), a.Guard)
	metrics.Register(a.Server.Registry(), a.Metrics)
	a.Logs = logs.NewService(logs.Deps{
		Store: st, Containers: a.Ctrs, Broker: broker, AccessLog: filepath.Join(ap.Logs, "access.log"), StreamLog: filepath.Join(ap.Logs, "stream.log"), ErrorLog: filepath.Join(ap.Logs, "error.log"),
		Box: box, LibraryURL: a.victoriaURL, LibraryParam: a.libraryParam, ProbeUA: alerts.ProbeUA, Node: func() string { return a.Agent.Fingerprint()[:16] },
	})
	logs.Register(a.Server.Registry(), a.Logs)
	a.Audit.OnRecord(a.Logs.AuditRecorded)
	metrics.RegisterRealtime(hub, a.Metrics)
	a.OS = osupdates.NewService(st, nil, func() {
		hub.Publish(api.Change{Op: "checkOSUpdates", Tag: "OS updates", Scope: "system:read"})
	})
	a.OS.SetDrift(a.Drift)
	a.OS.SetRebootHeld(a.Cron.RebootScheduled)
	a.OS.SetHistory(a.History)
	osupdates.Register(a.Server.Registry(), a.OS, a.Jobs)
	a.Runtimes = runtimes.NewService(runtimes.Deps{Store: st, History: a.History, Upgradable: a.upgradable, RootlessUsers: users.Names, RootlessCtl: users.Control, Layout: a.Engines.Layout, DaemonArgs: engine.DaemonArgs, Info: a.dockerInfo, Swarm: a.dockerSwarm, LiveRestore: a.dockerLiveRestore, Refresh: a.Engines.Refresh, OnChange: func() {
		hub.Publish(api.Change{Op: "installRuntime", Tag: "Container runtimes", Scope: "system:read"})
	}})
	runtimes.Register(a.Server.Registry(), a.Runtimes, a.Jobs, func() {
		a.async.Go(func(ctx context.Context) { _, _ = a.OS.Check(ctx) })
	})
	a.Host = hostsys.New(hostsys.Deps{Engines: a.hostEngines, Jobs: a.hostJobs, Sites: a.hostSites, OnChange: func(op string) {
		hub.Publish(api.Change{Op: op, Tag: "Host", Scope: "system:read"})
	}})
	hostsys.Register(a.Server.Registry(), a.Host, a.Jobs)
	netifs.Register(a.Server.Registry(), netifs.List)
	a.Updates = updates.New(updates.Deps{
		History: a.History, Jobs: a.Jobs, Panel: a.Panel, Edge: a.Edge, Postgres: a.PG, Runtimes: a.Runtimes, OS: a.OS,
		Store: st, Runner: a.Jobs, Containers: a.Ctrs, PanelSettings: a.Panel, Components: a.Components, Nodes: a.nodePanels, OnChange: func() {
			hub.Publish(api.Change{Op: "checkUpdates", Tag: "Updates", Scope: "updates:read"})
		},
	})
	updates.Register(a.Server.Registry(), a.Updates, a.Jobs)
	a.registerComponents()
	a.Alerts = alerts.NewService(alerts.Deps{
		Store: st, Box: box, Metrics: a.Metrics, Sites: a.alertSites, Certs: a.alertCerts, Containers: a.alertContainers,
		Backups: a.Backups.Health, Cron: a.Cron.Failing, Autobans: a.autobans, Timezone: cron.Timezone, Hostname: hostsys.LiveHostname,
		Processes: a.alertProcesses, MeshPeers: a.alertMeshPeers, Nodes: a.alertNodes, Controllers: a.alertControllers, DevSettings: a.Config.Dev.Set, Upstreams: a.alertUpstreams, PgPools: a.alertPgPools, PgReplicas: a.alertPgReplicas, OSUpdates: a.alertOSUpdates, LibraryUpdates: a.alertLibraryUpdates, ContainerUpdates: a.alertContainerUpdates, Deploys: a.alertDeploys, Vulns: a.alertVulns, NewCountries: a.alertNewCountries, Drift: a.Drift.List, Egress: a.egressFindings, Runtime: a.runtimeFindings, EdgeDenials: a.edgeDenials, PasskeyFallback: a.Auth.PasskeyFallback,
		ClockSynced: func(context.Context) (bool, error) { return hostsys.ClockSynced() }, TimeService: hostsys.TimeServiceInstalled, FailedUnits: alertFailedUnits, SSHKeyName: a.sshKeyName, GeoIP: a.GeoIP.Lookup,
		OnChange: func(op, target string) {
			hub.Publish(api.Change{Op: op, Tag: "Alerts", Target: target, Scope: "alerts:read"})
		},
		AIWants: func(ctx context.Context, kind string) alerts.AIPlan { return a.AIEvents.Wants(ctx, kind) },
		Assess:  func(ctx context.Context, f alerts.IncidentFacts) *alerts.IncidentAI { return a.AIEvents.Assess(ctx, f) },
		Audit:   a.Audit,
	})
	alerts.Register(a.Server.Registry(), a.Alerts)
	a.Crash = crash.NewService(crash.Deps{
		Store: st, Dir: filepath.Join(cfg.Paths.Data, "crashes"), Current: crash.Current(), Host: a.crashHost(local),
		Notify: func(_ context.Context, e crash.CrashEntry) {
			a.async.Go(func(ctx context.Context) {
				defer crash.Recover("alerts.crash", nil)
				nctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
				defer cancel()
				a.Alerts.Crash(nctx, alerts.CrashNotice{ID: e.ID, Kind: e.Kind, Source: e.Source, Message: e.Message})
			})
		},
		OnChange: func(op, target string) {
			hub.Publish(api.Change{Op: op, Tag: "Panel", Target: target, Scope: "panel:read"})
		},
	})
	crash.Register(a.Server.Registry(), a.Crash)
	a.AIEvents = a.newAIEvents()
	aievents.Register(a.Server.Registry(), a.AIEvents)
	a.Reboot = a.newReboot()
	a.applyDevTimers(cfg.Dev)
	a.FW.OnExpire(func() {
		hub.Publish(api.Change{Op: "expireFirewallChange", Tag: "Firewall", Scope: "firewall:write"})
	})
	a.Server.Mount(realtime.Path, hub)
	registerTopics(a.Server.Registry().API.OpenAPI())
	a.hub = hub
	a.bans = realtime.NewCoalesced(time.Second, func() {
		hub.Publish(api.Change{Op: "autoban", Tag: "Firewall", Scope: "firewall:read"})
	})
	a.Server.Mount(terminal.Path, a.Term)
	a.Uploads = files.NewUploads(a.Files, a.Audit, func(path string) {
		hub.Publish(api.Change{Op: "uploadFile", Tag: "Files", Target: path, Scope: "files:write"})
	})
	a.Server.Mount(backups.OfferChannelPath, http.HandlerFunc(a.Backups.OfferChannel))
	a.Server.Mount(backups.DeviceChannelPath, http.HandlerFunc(a.Backups.DeviceChannel))
	a.Server.Mount(files.UploadPath, a.Uploads)
	a.Server.Mount(files.UploadPath+"/*", a.Uploads)
	nodesChanged := func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "Nodes", Target: target, Scope: "nodes:read"})
	}
	inner := sync.OnceValue(a.Server.RemoteHandler)
	if a.Controller, err = agent.NewController(agent.ControllerDeps{
		Store: st, Dir: controllerDir(cfg), Name: hostsys.LiveHostname, OnChange: nodesChanged, Audit: a.Audit, Version: version.Version,
		DefaultHost: func(context.Context) string { return a.HostAddr.Main() },
		OnEndpoint: func(ctx context.Context) {
			if err := a.FW.Refresh(ctx); err != nil {
				slog.Warn("firewall refresh for the node endpoint", "err", err)
			}
		},
	}); err != nil {
		return nil, err
	}
	a.Summary = summary.New(a.summaryDeps())
	if a.Agent, err = agent.NewAgent(agent.AgentDeps{
		Store: st, Dir: agentDir(cfg), Version: version.Version, OnChange: nodesChanged, Audit: a.Audit,
		Inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { inner().ServeHTTP(w, r) }),
		Info:  a.Nodes.LocalItem,
		Panel: a.panelPolicy, Summary: a.Summary.Local,
		Name: hostsys.LiveHostname,
		Self: a.Controller.Fingerprint,
	}); err != nil {
		return nil, err
	}
	a.Server.SetNodeRouter(a.Controller.Proxy)
	a.Server.SetTokenSeen(a.onTokenSeen)
	a.Auth.SetSourceResolver(netmatch.Resolver{Lookup: a.geoLookup, List: a.FW.SourceList})
	a.Nodes.OnRename(func(ctx context.Context) {
		if err := a.Controller.Reload(context.WithoutCancel(ctx)); err != nil {
			slog.Warn("reload nodes", "err", err)
		}
	})
	a.Nodes.SetRemotes(func(id string) (node.RemoteStatus, bool) {
		st, ok := a.Controller.Status(id)
		return node.RemoteStatus{Online: st.Online, Version: st.Version, APILevel: st.APILevel, Compat: string(agent.CompatOf(st.APILevel)), Error: st.Error, ConnectedAt: st.ConnectedAt, Node: st.Node}, ok
	})
	agent.Register(a.Server.Registry(), a.Agent, a.Controller)
	a.Summary.Register(a.Server.Registry())
	report.Register(a.Server.Registry(), report.New(a.reportSources()))
	a.Repl = replication.New(a.Server, st)
	replication.Register(a.Server.Registry(), a.Repl)
	a.Idem = idempotency.New(st, box)
	a.Server.SetAPIMiddleware(a.Idem.Middleware)
	a.MCP = mcpserver.New(a.Server.Registry(), a.Server, mcpserver.Deps{Store: st, Box: box, Audit: a.Audit, NodeLocal: server.NodeLocal, Remotes: a.Controller.Remotes, Notify: a.Alerts.MCPApproval, OnChange: func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "MCP", Target: target})
	}})
	a.MCP.Register(a.Server.Registry())
	a.Server.Mount("/mcp", a.MCP.HTTPHandler())
	a.OAuth = oauth.New(oauth.Deps{Store: st, Auth: a.Auth, EntryPath: cfg.EntryPath, EnterCookie: a.Server.EnterCookie, Consent: a.consentURL, Prefix: a.oauthPrefix, OnChange: func(op, target string) {
		hub.Publish(api.Change{Op: op, Tag: "MCP", Target: target})
	}, OnRefused: func(grant, name string, ip netip.Addr) {
		a.onTokenSeen(server.TokenUse{Name: name, Grant: grant, IP: ip, MCP: true, Refused: true})
	}})
	a.OAuth.Register(a.Server.Registry())
	a.Pairing = pairing.New(pairing.Deps{Auth: a.Auth, Link: a.pairingLink})
	a.Pairing.Register(a.Server.Registry())
	a.Server.SetPairing(a.Pairing.Known)
	a.Server.MountPrefixed(a.OAuth.Routes)
	a.Server.MountOpen(a.OAuth.MCPPath(), a.OAuth.ProtectMCP(a.MCP.HTTPHandler()))
	a.MCP.SetConsentOrigin(a.consentOrigin)
	a.MCP.SetOAuthPath(func() string {
		if a.Server.PublicOn() {
			return a.Server.PublicPrefix() + "/mcp"
		}
		return a.OAuth.MCPPath()
	})
	return a, nil
}

func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	crash.SetSink(a.Crash.Sink(ctx))
	defer crash.SetSink(nil)
	go func() {
		if err := a.Crash.Collect(ctx); err != nil {
			slog.Warn("collect crash files", "err", err)
		}
	}()
	if err := a.Apps.KeepExternal(ctx); err != nil {
		slog.Error("keep external volumes and networks of apps", "err", err)
	}
	if err := a.Apps.FailStale(ctx); err != nil {
		slog.Error("fail stale releases", "err", err)
	}
	if err := a.PG.FailStale(ctx); err != nil {
		slog.Error("fail stale dumps", "err", err)
	}
	if err := a.Backups.FailStale(ctx); err != nil {
		slog.Error("fail stale backup runs", "err", err)
	}
	if err := a.Library.FailStale(ctx); err != nil {
		slog.Error("fail stale library installs", "err", err)
	}
	if err := a.Jobs.Start(ctx); err != nil {
		return err
	}
	a.Maint.Init(ctx)
	a.Procs.Init(ctx)
	a.Mesh.Init(ctx)
	if err := a.Egress.Init(ctx); err != nil {
		slog.Error("start outbound tracking", "err", err)
	}
	go a.Guard.Init(ctx)
	go a.Term.SweepOrphans()
	if err := a.Edge.UpgradeStored(ctx); err != nil {
		slog.Error("upgrade stored web server configuration", "err", err)
	}
	if err := a.Sites.Rebase(ctx); err != nil {
		slog.Error("sync site configuration files", "err", err)
	}
	if err := a.Host.UpgradeTuning(ctx); err != nil {
		slog.Error("complete host tuning settings", "err", err)
	}
	a.Edge.UseTable(ctx)
	go func() {
		defer a.Edge.RaiseToFloor(ctx, a.Jobs)
		if a.Edge.StartedOutdated(ctx) {
			if _, err := a.Jobs.Submit(ctx, edge.JobSpec(edge.JobDeploy, "system")); err != nil {
				slog.Error("redeploy web server", "err", err)
			}
			return
		}
		if err := a.Edge.Sync(ctx, edge.Meta{Actor: "system", Message: "panel started"}); err != nil && !errors.Is(err, edge.ErrNotDeployed) {
			slog.Error("sync web server config", "err", err)
		}
	}()
	go a.Mesh.Run(ctx)
	go a.Agent.Run(ctx)
	go a.Controller.Run(ctx)
	go a.Maint.Run(ctx)
	go a.Rootless.Repair(ctx)
	go a.Sys.Loop(ctx, systasks.Task{Key: "stacks.sync", Every: stacks.SyncEvery, Run: a.Stacks.Sync})
	go a.Sys.Loop(ctx, a.Ctrs.RecoverTask(a.Jobs))
	go a.Edge.WatchDenials(ctx)
	go a.Edge.Watch(ctx, func(ctx context.Context) error {
		_, err := a.Jobs.Submit(ctx, edge.JobSpec(edge.JobRepair, "system"))
		return err
	})
	go a.watchFirewallWorkloads(ctx)
	go a.Guard.Watch(ctx)
	a.flushers.Go(func() { a.Guard.Run(ctx) })
	go a.Sys.Loop(ctx, systasks.Task{Key: "housekeeping", Every: 24 * time.Hour, First: untilNight(time.Now()), Align: untilNight, Run: a.housekeeping})
	go a.Sys.Loop(ctx, systasks.Task{Key: "panel.cert", Every: 24 * time.Hour, First: 10 * time.Minute, Run: a.renewPanelCert})
	go a.Sys.Loop(ctx, a.announce(systasks.Task{Key: "backups.rclone_push", Every: backups.WalPushEvery, First: time.Minute, Run: a.Backups.PushWalStages}, "PostgreSQL", "postgres:read"))
	go a.Sys.Loop(ctx, a.announce(systasks.Task{Key: "backups.rclone_tokens", Every: 24 * time.Hour, First: 10 * time.Minute, Run: a.Backups.RefreshTokens}, "Backups", "backups:read"))
	go a.Sys.Loop(ctx, a.announce(systasks.Task{Key: "postgres.fence_old", Every: time.Minute, First: 20 * time.Second, Run: a.Repl.Reconcile}, "PostgreSQL", "postgres:read"))
	go a.Sys.Loop(ctx, systasks.Task{Key: "disk.scan", Every: 24 * time.Hour, First: 15 * time.Minute, Pausable: true, Run: a.Maint.Scan})
	go a.Sys.Loop(ctx, systasks.Task{Key: "containers.prune", Every: 24 * time.Hour, First: 30 * time.Minute, Pausable: true, Run: a.Ctrs.AutoPrune})
	go a.Sys.Loop(ctx, a.announce(systasks.Task{Key: "shield.bots", Every: 24 * time.Hour, Interval: a.Shield.BotsEvery, First: 3 * time.Minute, Pausable: true, Run: a.Shield.UpdateBots}, "Shield", "shield:read"))
	go a.Sys.Loop(ctx, a.announce(systasks.Task{Key: "firewall.lists", Every: firewall.ListRefresh, First: 2 * time.Minute, Pausable: true, Run: func(ctx context.Context, manual bool) error {
		err := a.FW.UpdateLists(ctx, manual)
		if errors.Is(err, firewall.ErrListsBusy) {
			return nil
		}
		return err
	}}, "Firewall", "firewall:read"))
	go a.Sys.Loop(ctx, a.announce(a.Certs.Task(), "Certificates", "certificates:read"))
	go a.Sys.Loop(ctx, a.GeoIP.Task())
	a.watchTraffic(ctx)
	go a.Shield.Run(ctx)
	if err := a.SSH.Recover(ctx); err != nil {
		slog.Error("restore SSH port", "err", err)
	}
	a.flushers.Go(func() { a.FW.Run(ctx) })
	go func() {
		if err := a.Fail2ban.Recover(ctx); err != nil {
			slog.Warn("start failed fail2ban", "err", err)
		}
		if err := a.Fail2ban.Refresh(ctx); err != nil {
			slog.Warn("refresh fail2ban at start", "err", err)
		}
	}()
	go a.Cron.Run(ctx)
	go a.Backups.Run(ctx)
	go a.PG.RunPitr(ctx)
	go a.Sys.Loop(ctx, systasks.Task{Key: "postgres.drift", Every: a.PG.DriftInterval(), Run: a.PG.Drift})
	go func() {
		if err := a.PG.EnsureShutdownUnit(ctx); err != nil {
			slog.Warn("postgres shutdown unit", "err", err)
		}
	}()
	go a.Metrics.Run(ctx)
	a.flushers.Go(func() { a.Egress.Run(ctx) })
	go a.Alerts.Run(ctx)
	go a.Logs.WatchLogins(ctx, a.sshLoginAlert)
	go a.Reboot.Resume(ctx)
	go a.MCP.Run(ctx)
	go a.Idem.Run(ctx)
	go a.OAuth.Run(ctx)
	go a.Sys.Loop(ctx, a.OS.Task(ctx))
	go a.Sys.Loop(ctx, systasks.Task{Key: "terminal.users", Every: 10 * time.Minute, First: time.Minute, Run: a.TermUsers.Check})
	go a.Sys.Loop(ctx, systasks.Task{Key: "accounts.check", Every: 10 * time.Minute, First: time.Minute, Run: a.SSH.CheckAccounts})
	go a.Sys.Loop(ctx, systasks.Task{Key: "integrity.check", Every: time.Hour, First: 2 * time.Minute, Run: a.checkIntegrity})
	go a.Sys.Loop(ctx, a.OS.AutoTask())
	go a.Sys.Loop(ctx, a.Runtimes.Task())
	go a.Certs.WatchFiles(ctx)
	go a.Apps.WatchLive(ctx)
	go a.Sys.Loop(ctx, a.Panel.UpdateTask())
	go a.Sys.Loop(ctx, a.Edge.ImageTask(a.Jobs))
	go a.Sys.Loop(ctx, a.Updates.WindowTask())
	go a.Sys.Loop(ctx, a.Components.Task())
	go a.Sys.Loop(ctx, a.Apps.PollTask())
	go a.Sys.Loop(ctx, a.Apps.BuilderIdleTask())
	go a.Sys.Loop(ctx, a.Library.SyncTask())
	go a.Sys.Loop(ctx, a.Vulns.Task())
	go a.Vulns.Loop(ctx)
	a.flushers.Go(func() { a.Logs.Run(ctx) })
	go a.Ctrs.Run(ctx)
	go a.Sys.Loop(ctx, a.Ctrs.UpdatesTask(a.Jobs))
	go a.resetContainerUpdates(a.Broker.Subscribe(ctx, containers.TopicEvents))
	go func() {
		if err := a.Edge.EnsureEdgeProxy(ctx); err != nil {
			slog.Error("edge proxy", "err", err)
		}
	}()
	panel.DrainHistory(ctx, a.Config.Paths.Data, a.History)
	go panel.ConfirmUpdate(ctx, a.Config.Paths.Data, a.History)
	a.Backups.ReportSwap(ctx)
	go backups.ConfirmSwap(ctx, a.Config.Paths.Data)
	err := a.Server.Run(ctx)
	cancel()
	a.Jobs.Wait()
	return err
}

func (a *App) watchTraffic(ctx context.Context) {
	a.flushers.Go(func() { a.Monitor.Run(ctx) })
	a.flushers.Go(func() { a.Analytics.Run(ctx) })
}

func (a *App) meshAddrs(ctx context.Context, changed []string) {
	used, err := a.Sites.UsesInterfaces(ctx, changed)
	if err != nil || !used {
		return
	}
	if err := a.Sites.Refresh(ctx, "mesh addresses changed: "+strings.Join(changed, ", ")); err != nil {
		slog.Error("refresh private sites", "err", err)
	}
}

func (a *App) Close() error {
	end, async := time.Now().Add(flushWait), a.async.stop()
	flushed := waitGroup(&a.flushers, flushWait)
	settled := waitGroup(async, time.Until(end)-abortWait)
	if !settled {
		slog.Warn("panel stop: cancelling background alert and update tasks")
		a.async.abort()
		settled = waitGroup(async, time.Until(end))
	}
	if !settled || !flushed {
		slog.Warn("panel stop: loops still saving after the wait, closing the database")
	}
	if a.Term != nil {
		a.Term.Close()
	}
	if a.Engines != nil {
		a.Engines.Close()
	}
	return a.Store.Close()
}

const (
	flushWait = 10 * time.Second
	abortWait = time.Second
)

func waitGroup(wg *sync.WaitGroup, limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

func listenPort(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(port)
	return n
}

func (a *App) siteNames(ctx context.Context) ([]string, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, s.Name)
	}
	return out, nil
}

func (a *App) sitePorts(ctx context.Context) ([]firewall.Port, error) {
	list, err := a.Sites.StreamPorts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]firewall.Port, 0, len(list)+1)
	for _, p := range list {
		out = append(out, firewall.Port{Protocol: p.Protocol, Port: p.Port, Reason: "site " + p.Site, Service: "site:" + p.Site})
	}
	h3, err := a.Sites.HTTP3Sites(ctx)
	if err != nil {
		return nil, err
	}
	if len(h3) > 0 {
		out = append(out, firewall.Port{Protocol: "udp", Port: 443, Reason: "HTTP/3", Service: "web"})
	}
	return out, nil
}

func (a *App) cronCleanup(ctx context.Context, tasks []string, out io.Writer) error {
	_, err := a.Maint.Cleanup(ctx, tasks, out)
	return err
}

func untilNight(now time.Time) time.Duration {
	at := time.Date(now.Year(), now.Month(), now.Day(), 3, 30, 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at.Sub(now)
}

func (a *App) housekeeping(ctx context.Context, _ bool) error {
	var errs []error
	if err := a.Auth.PurgeExpiredSessions(ctx); err != nil {
		errs = append(errs, fmt.Errorf("purge sessions: %w", err))
	}
	if err := a.Apps.PruneKeys(ctx); err != nil {
		errs = append(errs, fmt.Errorf("prune deploy keys: %w", err))
	}
	a.Apps.SweepPreviews(ctx)
	a.Term.PruneRecordings(90 * 24 * time.Hour)
	a.Files.PruneTrash()
	a.Uploads.Prune()
	a.PG.PruneDumps(ctx)
	if err := a.Logs.PruneSSHStats(ctx); err != nil {
		errs = append(errs, fmt.Errorf("prune ssh stats: %w", err))
	}
	if err := a.MCP.PruneCalls(ctx); err != nil {
		errs = append(errs, fmt.Errorf("prune mcp calls: %w", err))
	}
	return errors.Join(errs...)
}

func (a *App) containers(ctx context.Context) ([]engine.ContainerInfo, error) {
	rts, _ := a.Engines.Runtimes(ctx)
	var out []engine.ContainerInfo
	var errs []error
	for _, rt := range rts {
		l, ok := rt.(engine.ContainerLister)
		if !ok {
			continue
		}
		list, err := l.Containers(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, list...)
	}
	if len(out) == 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func (a *App) allowlist(ctx context.Context) ([]string, error) {
	entries, err := a.FW.Entries(ctx, firewall.SetAllow)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.CIDR)
	}
	return out, nil
}

func (a *App) wafModule(ctx context.Context) bool { return a.edgeModule(ctx, "modsecurity") }

func (a *App) edgeModule(ctx context.Context, name string) bool {
	settings, err := a.Edge.Settings(ctx)
	return err == nil && slices.Contains(settings.Modules, name)
}

func (a *App) geoipFiles(ctx context.Context) (country, asn string) {
	settings, err := a.Edge.Settings(ctx)
	if err != nil || !slices.Contains(settings.Modules, "geoip2") {
		return "", ""
	}
	if a.GeoIP.Present("country") {
		country = a.GeoIP.Path("country")
	}
	if a.GeoIP.Present("asn") {
		asn = a.GeoIP.Path("asn")
	}
	return country, asn
}

func (a *App) country(ip netip.Addr) string {
	return a.GeoIP.Lookup(ip).Country
}

func (a *App) siteName(ctx context.Context, id string) (string, error) {
	s, err := a.Sites.Get(ctx, id)
	if errors.Is(err, sites.ErrNotFound) {
		return "", api.NotFound()
	}
	if err != nil {
		return "", err
	}
	return s.Name, nil
}

func (a *App) geo(ip netip.Addr) (string, uint32, string) {
	info := a.GeoIP.Lookup(ip)
	return info.Country, info.ASN, info.Org
}

func (a *App) sessionIPs(ctx context.Context) []netip.Addr {
	sessions, err := a.Auth.ListSessions(ctx)
	if err != nil {
		slog.Warn("firewall: list sessions", "err", err)
		return nil
	}
	now := time.Now()
	var out []netip.Addr
	for _, s := range sessions {
		if ip, err := netip.ParseAddr(s.IP); err == nil && s.ExpiresAt.After(now) && !slices.Contains(out, ip.Unmap()) {
			out = append(out, ip.Unmap())
		}
	}
	return out
}

func (a *App) firewallLists(ctx context.Context) ([]shield.ListEntry, error) {
	var out []shield.ListEntry
	for _, set := range []string{firewall.SetAllow, firewall.SetBlock} {
		entries, err := a.FW.Entries(ctx, set)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			out = append(out, shield.ListEntry{ID: e.ID, Set: e.Set, CIDR: e.CIDR, Source: e.Source, Comment: e.Comment, ExpiresAt: e.ExpiresAt})
		}
	}
	return out, nil
}

func (a *App) banScopes(ctx context.Context) (map[string]string, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	return siteScopes(list), nil
}

func siteScopes(list []sites.Site) map[string]string {
	out := map[string]string{}
	for _, s := range list {
		if s.Type == sites.TypeStream {
			continue
		}
		if scope := sites.BanScope(s.Spec.RealIP); scope != "" {
			out[s.Name] = scope
		} else if s.Spec.RealIP != nil && len(sites.RealIPRanges(s.Spec.RealIP)) > 0 {
			out[s.Name] = "-"
		}
	}
	return out
}

func proxyRanges(list []sites.Site) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		if s.Spec.RealIP == nil {
			continue
		}
		for _, r := range sites.RealIPRanges(s.Spec.RealIP) {
			if p, err := netip.ParsePrefix(r); err == nil {
				if p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 16 {
					continue
				}
				out = append(out, p.Masked())
			} else if ip, err := netip.ParseAddr(r); err == nil {
				out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
			}
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		return cmp.Or(a.Addr().Compare(b.Addr()), cmp.Compare(a.Bits(), b.Bits()))
	})
	return slices.Compact(out)
}

func (a *App) ban(ctx context.Context, list []firewall.BanInput) ([]firewall.BanResult, error) {
	res, err := a.FW.BanAll(ctx, list)
	if err == nil {
		a.bans.Publish()
	}
	return res, err
}

func (a *App) announce(t systasks.Task, tag, scope string) systasks.Task {
	run := t.Run
	t.Run = func(ctx context.Context, manual bool) error {
		err := run(ctx, manual)
		if ctx.Err() == nil {
			a.hub.Publish(api.Change{Op: t.Key, Tag: tag, Scope: scope})
		}
		return err
	}
	return t
}

func (a *App) protected(ctx context.Context) ([]netip.Prefix, error) {
	var out []netip.Prefix
	allow, err := a.FW.Entries(ctx, firewall.SetAllow)
	if err != nil {
		return nil, err
	}
	for _, e := range allow {
		if p, err := netip.ParsePrefix(e.CIDR); err == nil {
			out = append(out, p)
		} else if ip, err := netip.ParseAddr(e.CIDR); err == nil {
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
		}
	}
	sessions, err := a.Auth.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, s := range sessions {
		if ip, err := netip.ParseAddr(s.IP); err == nil && s.ExpiresAt.After(now) {
			ip = ip.Unmap()
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
		}
	}
	exceptions, err := a.FW.ExceptionNetworks(ctx)
	if err != nil {
		return nil, err
	}
	for _, ip := range a.FW.PeerAddrs(ctx) {
		out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
	}
	for _, h := range hostres.GlobalAddrs(nil) {
		out = append(out, netip.PrefixFrom(h.Addr, h.Addr.BitLen()))
	}
	if ext, err := netip.ParseAddr(a.HostAddr.External()); err == nil {
		out = append(out, netip.PrefixFrom(ext, ext.BitLen()))
	}
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	return slices.Concat(out, exceptions, proxyRanges(list)), nil
}

func (a *App) peerPorts(ctx context.Context) []firewall.PeerPort {
	if a.PG == nil {
		return nil
	}
	var out []firewall.PeerPort
	for _, p := range a.PG.ReplPorts(ctx) {
		out = append(out, firewall.PeerPort{Name: "PostgreSQL " + p.Instance, Port: p.Port, Sources: p.Sources})
	}
	return out
}

var hostNFT firewall.NFT = firewall.OSNFT{}

var dockerHubHosts = map[string]bool{"docker.io": true, "index.docker.io": true, "registry-1.docker.io": true}

func (a *App) registryCred(ctx context.Context, id, host string) (*containers.RegistryCred, error) {
	if id == "" {
		list, err := a.Regs.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range list {
			if r.Host == host || (dockerHubHosts[r.Host] && dockerHubHosts[host]) {
				id = r.ID
				break
			}
		}
		if id == "" {
			return nil, nil
		}
	}
	r, pw, err := a.Regs.Credential(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Host != host && (!dockerHubHosts[r.Host] || !dockerHubHosts[host]) {
		return nil, fmt.Errorf("registry %s does not serve images from %s", r.Host, host)
	}
	return &containers.RegistryCred{Host: r.Host, Username: r.Username, Password: pw}, nil
}

func (a *App) registryAuths(ctx context.Context) ([]registries.Auth, error) {
	list, err := a.Regs.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]registries.Auth, 0, len(list))
	for _, item := range list {
		r, pw, err := a.Regs.Credential(ctx, item.ID)
		if errors.Is(err, registries.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, registries.Auth{Host: r.Host, Username: r.Username, Password: pw})
	}
	return out, nil
}

func (a *App) registryLogin(ctx context.Context, host string) (string, string, bool) {
	list, err := a.Regs.List(ctx)
	if err != nil {
		return "", "", false
	}
	for _, item := range list {
		if item.Host != host {
			continue
		}
		r, pw, err := a.Regs.Credential(ctx, item.ID)
		if err != nil || r.Host != host || r.Username == "" || pw == "" {
			continue
		}
		return r.Username, pw, true
	}
	return "", "", false
}

func (a *App) checkImage(ctx context.Context, logf func(string, ...any), runtime, image, subject string) error {
	if a.Vulns == nil {
		return nil
	}
	err := a.Vulns.CheckImage(ctx, logf, runtime, image, subject)
	if errors.Is(err, vulns.ErrImageBlocked) {
		return containers.ImageRefused(err)
	}
	return err
}

func (a *App) fixable(ctx context.Context, logf func(string, ...any), runtime, image string) (map[string]bool, error) {
	if a.Vulns == nil {
		return nil, nil
	}
	return a.Vulns.Fixable(ctx, logf, runtime, image)
}

func (a *App) stackManaged(ctx context.Context, ref containers.StackRef) error {
	if a.Stacks == nil {
		return stacks.ErrNotFound
	}
	return stackErr(a.Stacks.Managed(ctx, stacks.ProjectRef(ref)))
}

func (a *App) pgLinks(ctx context.Context, instance string) ([]postgres.PgLink, error) {
	var out []postgres.PgLink
	ls, err := a.Library.PgUsers(ctx, instance)
	if err != nil {
		return nil, err
	}
	for _, u := range ls {
		out = append(out, postgres.PgLink{Database: u.Database, Role: u.Database, Kind: "library", ID: u.ID, Name: u.Name, Pooled: u.Pooled})
	}
	bs, err := a.Backups.PgUsers(ctx, instance)
	if err != nil {
		return nil, err
	}
	for _, u := range bs {
		out = append(out, postgres.PgLink{Database: u.Database, Kind: "backup", ID: u.ID, Name: u.Name})
	}
	return out, nil
}

func (a *App) pgRotated(ctx context.Context, instance, role, password, actor string) []postgres.PgLinkUpdate {
	out := []postgres.PgLinkUpdate{}
	links, err := a.pgLinks(ctx, instance)
	if err != nil {
		return append(out, postgres.PgLinkUpdate{Error: err.Error()})
	}
	for _, l := range links {
		if l.Role != role || l.Kind == "backup" {
			continue
		}
		u := postgres.PgLinkUpdate{Kind: l.Kind, ID: l.ID, Name: l.Name}
		u.JobID, err = a.Library.RotatePg(ctx, a.Jobs, l.ID, password, actor)
		if err != nil {
			u.Error = err.Error()
		}
		out = append(out, u)
	}
	return out
}

func (a *App) volumeBackups(ctx context.Context) (map[string][]string, error) {
	if a.Backups == nil {
		return nil, nil
	}
	return a.Backups.VolumeSets(ctx)
}

func (a *App) snapshotVolumes(ctx context.Context, out io.Writer, reason, runtime string, volumes []string) error {
	return a.Backups.SnapshotVolumes(ctx, out, reason, runtime, volumes)
}

func (a *App) snapshotStack(ctx context.Context, out io.Writer, runtime, project string, volumes []string) error {
	return a.Backups.SnapshotStack(ctx, out, runtime, project, volumes)
}

func (a *App) stackUpdate(ctx context.Context, out io.Writer, ref containers.StackRef, service string) error {
	return stackErr(a.Stacks.UpdateService(ctx, out, stacks.ProjectRef(ref), service))
}

func (a *App) stackCanTag(ctx context.Context, ref containers.StackRef, service, from, tag string) error {
	return stackErr(a.Stacks.CheckRetag(ctx, stacks.ProjectRef(ref), service, from, tag))
}

func (a *App) stackRetag(ctx context.Context, out io.Writer, ref containers.StackRef, service, from, oldTag, newTag, actor string) (func(context.Context) error, error) {
	undo, err := a.Stacks.RetagService(ctx, out, stacks.ProjectRef(ref), service, from, oldTag, newTag, actor)
	if undo == nil {
		return nil, stackErr(err)
	}
	return func(ctx context.Context) error { return stackErr(undo(ctx)) }, stackErr(err)
}

type stackError struct{ err, is error }

func (e stackError) Error() string   { return e.err.Error() }
func (e stackError) Unwrap() []error { return []error{e.err, e.is} }

func stackErr(err error) error {
	switch {
	case errors.Is(err, stacks.ErrUnapplied):
		return stackError{err, containers.ErrStackUnapplied}
	case errors.Is(err, stacks.ErrChanged):
		return stackError{err, containers.ErrStackChanged}
	case errors.Is(err, stacks.ErrJoint):
		return stackError{err, containers.ErrStackJoint}
	}
	return err
}

func (a *App) stackID(ctx context.Context, ref containers.StackRef) (string, bool) {
	if a.Stacks == nil {
		return "", false
	}
	return a.Stacks.ProjectID(ctx, stacks.ProjectRef(ref))
}

func (a *App) stackLibrary(ctx context.Context, ref containers.StackRef) bool {
	if a.Stacks == nil || a.Library == nil {
		return false
	}
	id, ok := a.Stacks.ProjectID(ctx, stacks.ProjectRef(ref))
	if !ok {
		return false
	}
	installs, err := a.Library.Installs(ctx)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(installs, func(in library.LibraryInstall) bool { return in.StackID == id })
}

func (a *App) discoveryKind(ctx context.Context) (string, error) {
	kind, err := a.Edge.DiscoveryRuntime(ctx)
	return string(kind), err
}

func retargetSite(site *sites.Site, want sites.Upstream) bool {
	for i, up := range site.Spec.Upstreams {
		if up.Name != want.Name {
			continue
		}
		if up.Discovery == want.Discovery && slices.Equal(up.Servers, want.Servers) {
			return false
		}
		list := slices.Clone(site.Spec.Upstreams)
		list[i].Discovery, list[i].Servers = want.Discovery, want.Servers
		site.Spec.Upstreams = list
		return true
	}
	return false
}

func (a *App) ensureSite(ctx context.Context, name, domain, server, actor string) (string, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return "", err
	}
	up := sites.Upstream{Name: "app", Discovery: true}
	if server != "" {
		up = sites.Upstream{Name: "app", Servers: []sites.Server{{Address: server}}}
	}
	for _, site := range list {
		if site.Name == name {
			if !slices.Contains(site.Spec.Domains, domain) {
				return "", fmt.Errorf("a site named %s already exists and does not serve %s", name, domain)
			}
			if !retargetSite(&site, up) {
				return site.ID, nil
			}
			if _, err := a.Sites.Update(ctx, site.ID, site, sites.Options{Actor: actor}); err != nil {
				return "", err
			}
			return site.ID, nil
		}
	}
	res, err := a.Sites.Create(ctx, sites.Site{
		Name: name, Type: sites.TypeProxy, Enabled: true,
		Spec: sites.Spec{Domains: []string{domain}, Upstreams: []sites.Upstream{up}, Proxy: &sites.Proxy{Upstream: "app"}},
	}, sites.Options{Actor: actor})
	if err != nil {
		return "", err
	}
	return res.Site.ID, nil
}

func sitePorts(site sites.Site) []containers.SitePort {
	proto := "tcp"
	if site.Spec.Stream != nil {
		proto = cmp.Or(site.Spec.Stream.Protocol, proto)
	}
	var out []containers.SitePort
	for _, up := range site.Spec.Upstreams {
		for _, srv := range up.Servers {
			host, port, err := net.SplitHostPort(srv.Address)
			if err != nil {
				continue
			}
			ip, err := netip.ParseAddr(host)
			if (err != nil || !ip.IsLoopback()) && host != "localhost" {
				continue
			}
			if n, err := strconv.Atoi(port); err == nil {
				out = append(out, containers.SitePort{IP: ip, Port: n, Protocol: proto})
			}
		}
	}
	return out
}

func (a *App) containerSites(ctx context.Context) ([]containers.SiteInfo, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]containers.SiteInfo, 0, len(list))
	for _, site := range list {
		info := containers.SiteInfo{ID: site.ID, Name: site.Name, Domains: site.Spec.Domains}
		if len(site.Spec.Domains) > 0 {
			info.Domain = site.Spec.Domains[0]
		}
		for _, up := range site.Spec.Upstreams {
			if up.Discovery {
				info.Discovery = append(info.Discovery, sites.UpstreamName(site.Name, up.Name))
			}
		}
		info.Ports = sitePorts(site)
		out = append(out, info)
	}
	return out, nil
}

func appSiteShape(s sites.Site, ref apps.SiteRef) bool {
	if ref.Static != "" {
		return s.Type == sites.TypeStatic && s.Spec.Root == ref.Static
	}
	return s.Type == sites.TypeProxy && s.Spec.Proxy != nil && s.Spec.Proxy.Upstream == "app"
}

func (a *App) sameNameSite(ctx context.Context, ref apps.SiteRef) (*sites.Site, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if s.Name != ref.App {
			continue
		}
		linked, err := a.Apps.SiteLinked(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		if linked || !appSiteShape(s, ref) {
			return nil, fielderr.New(apps.ErrInvalid, "name", "a site named %s already exists and is not this app's; rename or delete it, or remove the domain from the app", ref.App)
		}
		return &s, nil
	}
	return nil, nil
}

func (a *App) checkAppSite(ctx context.Context, ref apps.SiteRef) error {
	if ref.Domain != "" && sites.Reserved(ref.App) != nil {
		return fielderr.New(apps.ErrInvalid, "name", "%s is reserved for the panel's own sites: create the app under another name", ref.App)
	}
	_, err := a.sameNameSite(ctx, ref)
	return err
}

func applyAppRef(site *sites.Site, ref apps.SiteRef) {
	if ref.Domain != "" && !slices.Contains(site.Spec.Domains, ref.Domain) {
		if len(site.Spec.Domains) > 0 {
			site.Spec.Domains = slices.Clone(site.Spec.Domains)
			site.Spec.Domains[0] = ref.Domain
		} else {
			site.Spec.Domains = []string{ref.Domain}
		}
	}
	if ref.Static != "" {
		if site.Spec.Static == nil {
			site.Spec.Static = &sites.Static{}
		}
		site.Spec.Root, site.Spec.Static.SPA = ref.Static, ref.SPA
		return
	}
	up := "app"
	if site.Spec.Proxy != nil && site.Spec.Proxy.Upstream != "" {
		up = site.Spec.Proxy.Upstream
	}
	ups := slices.Clone(site.Spec.Upstreams)
	i := slices.IndexFunc(ups, func(u sites.Upstream) bool { return u.Name == up })
	if i < 0 {
		ups = append(ups, sites.Upstream{Name: up})
		i = len(ups) - 1
	}
	ups[i].Servers, ups[i].Discovery = []sites.Server{{Address: ref.Address}}, false
	site.Spec.Upstreams = ups
	if site.Spec.Proxy == nil {
		site.Spec.Proxy = &sites.Proxy{Upstream: up}
	}
	applyAppRoutes(site, ref.Routes)
}

const appRoutePrefix = "app-r"

func applyAppRoutes(site *sites.Site, routes []apps.SiteRoute) {
	main := ""
	if site.Spec.Proxy != nil {
		main = site.Spec.Proxy.Upstream
	}
	owned := func(name string) bool {
		n, ok := strings.CutPrefix(name, appRoutePrefix)
		if !ok || n == "" || name == main {
			return false
		}
		_, err := strconv.ParseUint(n, 10, 16)
		return err == nil
	}
	site.Spec.Upstreams = slices.DeleteFunc(slices.Clone(site.Spec.Upstreams), func(u sites.Upstream) bool { return owned(u.Name) })
	site.Spec.Locations = slices.DeleteFunc(slices.Clone(site.Spec.Locations), func(l sites.Location) bool { return l.Action == "proxy" && owned(l.Upstream) })
	n := 0
	for _, r := range routes {
		var name string
		for {
			n++
			name = appRoutePrefix + strconv.Itoa(n)
			if !slices.ContainsFunc(site.Spec.Upstreams, func(u sites.Upstream) bool { return u.Name == name }) {
				break
			}
		}
		site.Spec.Upstreams = append(site.Spec.Upstreams, sites.Upstream{Name: name, Servers: []sites.Server{{Address: r.Address}}})
		site.Spec.Locations = append(site.Spec.Locations, sites.Location{Path: r.Path, Action: "proxy", Upstream: name, ProxyTuning: sites.ProxyTuning{NoBuffering: true}})
	}
	if len(site.Spec.Upstreams) == 0 {
		site.Spec.Upstreams = nil
	}
	if len(site.Spec.Locations) == 0 {
		site.Spec.Locations = nil
	}
}

func (a *App) appSite(ctx context.Context, siteID string, ref apps.SiteRef) (string, error) {
	var cur *sites.Site
	if siteID != "" {
		if s, err := a.Sites.Get(ctx, siteID); err == nil {
			cur = s
		}
	}
	if cur == nil {
		if ref.Domain == "" {
			return "", nil
		}
		existing, err := a.sameNameSite(ctx, ref)
		if err != nil {
			return "", err
		}
		cur = existing
	}
	certID, created, err := a.appCert(ctx, cur, ref)
	if err != nil {
		return "", err
	}
	undo := func() {
		if created {
			_ = a.Certs.Delete(context.WithoutCancel(ctx), certID)
		}
	}
	if cur == nil {
		site := sites.Site{Name: ref.App, Enabled: true, Spec: sites.Spec{Domains: []string{ref.Domain}}}
		if certID != "" {
			site.Spec.TLS = &sites.TLS{Certificate: certID}
		}
		if ref.Static != "" {
			site.Type = sites.TypeStatic
			site.Spec.Static, site.Spec.Root = &sites.Static{SPA: ref.SPA}, ref.Static
		} else {
			site.Type = sites.TypeProxy
			site.Spec.Upstreams = []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: ref.Address}}}}
			site.Spec.Proxy = &sites.Proxy{Upstream: "app"}
			applyAppRoutes(&site, ref.Routes)
		}
		if ref.Access != nil {
			site.Spec.Access, site.Spec.AuthUsers = previewSiteAccess(nil, *ref.Access)
		}
		res, err := a.Sites.Create(ctx, site, sites.Options{Actor: ref.Actor})
		if err != nil {
			undo()
			return "", err
		}
		return res.Site.ID, nil
	}
	site := *cur
	applyAppRef(&site, ref)
	if ref.Access != nil {
		site.Spec.Access, site.Spec.AuthUsers = previewSiteAccess(cur.Spec.AuthUsers, *ref.Access)
	}
	if certID != "" && (site.Spec.TLS == nil || site.Spec.TLS.Certificate != certID) {
		tls := sites.TLS{}
		if site.Spec.TLS != nil {
			tls = *site.Spec.TLS
		}
		tls.Certificate = certID
		site.Spec.TLS = &tls
	}
	if _, err := a.Sites.Update(ctx, site.ID, site, sites.Options{Actor: ref.Actor, Force: true}); err != nil {
		undo()
		return "", err
	}
	return site.ID, nil
}

func (a *App) appSiteAccess(ctx context.Context, siteID string, acc apps.SiteAccess, actor string) error {
	cur, err := a.Sites.Get(ctx, siteID)
	if err != nil {
		return err
	}
	site := *cur
	site.Spec.Access, site.Spec.AuthUsers = previewSiteAccess(cur.Spec.AuthUsers, acc)
	if reflect.DeepEqual(site.Spec.Access, cur.Spec.Access) && slices.Equal(site.Spec.AuthUsers, cur.Spec.AuthUsers) {
		return nil
	}
	_, err = a.Sites.Update(ctx, site.ID, site, sites.Options{Actor: actor, Force: true})
	return err
}

func previewSiteAccess(prev []sites.AuthUser, acc apps.SiteAccess) (*sites.Access, []sites.AuthUser) {
	if len(acc.Allow) == 0 && acc.Password == "" {
		return nil, nil
	}
	out := &sites.Access{}
	for _, src := range acc.Allow {
		out.Rules = append(out.Rules, sites.AccessRule{Action: "allow", Source: src})
	}
	if len(out.Rules) > 0 {
		out.Rules = append(out.Rules, sites.AccessRule{Action: "deny", Source: "all"})
	}
	if acc.Password == "" {
		return out, nil
	}
	out.Auth = true
	if len(out.Rules) > 0 {
		out.Satisfy = "any"
	}
	pw := acc.Password
	if i := slices.IndexFunc(prev, func(u sites.AuthUser) bool { return u.Name == acc.User }); i >= 0 && sites.PasswordMatches(prev[i].Password, pw) {
		pw = prev[i].Password
	}
	return out, []sites.AuthUser{{Name: acc.User, Password: pw}}
}

func (a *App) appCert(ctx context.Context, cur *sites.Site, ref apps.SiteRef) (string, bool, error) {
	if ref.Domain == "" || !ref.TLS && ref.Certificate == "" {
		return "", false, nil
	}
	if ref.Certificate != "" {
		c, err := a.Certs.Get(ctx, ref.Certificate)
		if err != nil {
			return "", false, fmt.Errorf("certificate %s: %w", ref.Certificate, err)
		}
		if !certs.Covers(*c, ref.Domain) {
			return "", false, fmt.Errorf("certificate %s does not cover %s", c.Name, ref.Domain)
		}
		return c.ID, false, nil
	}
	if cur != nil && cur.Spec.TLS != nil && cur.Spec.TLS.Certificate != "" {
		if c, err := a.Certs.Get(ctx, cur.Spec.TLS.Certificate); err == nil && c.Source != certs.SourceSelfSigned && certs.Covers(*c, ref.Domain) {
			return c.ID, false, nil
		}
	}
	list, err := a.Certs.List(ctx)
	if err != nil {
		return "", false, err
	}
	for _, c := range list {
		if c.Name == ref.App && c.Source == certs.SourceACME {
			if !slices.Equal(c.Spec.Domains, []string{ref.Domain}) {
				sp := c.Spec
				sp.Domains = []string{ref.Domain}
				if _, _, err := a.Certs.Update(ctx, c.ID, certs.Input{Spec: sp}, ref.Actor); err != nil {
					return "", false, fmt.Errorf("certificate: %w", err)
				}
			}
			return c.ID, false, nil
		}
	}
	for _, c := range list {
		if c.Source != certs.SourceSelfSigned && c.Status != certs.StatusRevoked && c.Status != certs.StatusFailed && certs.Covers(c, ref.Domain) {
			return c.ID, false, nil
		}
	}
	c, _, err := a.Certs.Create(ctx, certs.Input{Name: ref.App, Source: certs.SourceACME, Spec: a.Certs.AutoSpec(ctx, []string{ref.Domain})}, ref.Actor)
	if err != nil {
		return "", false, fmt.Errorf("certificate: %w", err)
	}
	return c.ID, true, nil
}

func (a *App) librarySiteFree(ctx context.Context, name string) error {
	if err := sites.Reserved(name); err != nil {
		return err
	}
	list, err := a.Sites.List(ctx)
	if err != nil {
		return err
	}
	for _, s := range list {
		if s.Name == name {
			return fmt.Errorf("%w: a site named %s already exists", library.ErrSiteTaken, name)
		}
	}
	return nil
}

func (a *App) librarySite(ctx context.Context, ref library.SiteRef) (string, error) {
	addr := []sites.Upstream{{Name: "app", Servers: []sites.Server{{Address: ref.Address}}}}
	if ref.SiteID != "" {
		cur, err := a.Sites.Get(ctx, ref.SiteID)
		if err != nil {
			return "", err
		}
		site := *cur
		site.Spec.Domains = []string{ref.Domain}
		if _, err := a.Sites.Update(ctx, site.ID, site, sites.Options{Actor: ref.Actor, Force: true}); err != nil {
			return "", err
		}
		return site.ID, nil
	}
	if err := a.librarySiteFree(ctx, ref.Name); err != nil {
		return "", err
	}
	site := sites.Site{Name: ref.Name, Type: sites.TypeProxy, Enabled: true, Spec: sites.Spec{
		Domains: []string{ref.Domain}, Upstreams: addr, Proxy: &sites.Proxy{Upstream: "app", ProxyTuning: sites.ProxyTuning{ReadTimeout: ref.ReadTimeout}}, MaxBodySize: ref.MaxBodySize,
	}}
	var certID string
	if ref.TLS {
		c, _, err := a.Certs.Create(ctx, certs.Input{Name: ref.Name, Source: certs.SourceACME, Spec: a.Certs.AutoSpec(ctx, []string{ref.Domain})}, ref.Actor)
		if err != nil {
			return "", fmt.Errorf("certificate: %w", err)
		}
		certID = c.ID
		site.Spec.TLS = &sites.TLS{Certificate: c.ID}
	}
	res, err := a.Sites.Create(ctx, site, sites.Options{Actor: ref.Actor})
	if err != nil {
		if certID != "" {
			_ = a.Certs.Delete(context.WithoutCancel(ctx), certID)
		}
		return "", err
	}
	return res.Site.ID, nil
}

func (a *App) deleteSiteAndCert(ctx context.Context, siteID, actor string) error {
	cur, err := a.Sites.Get(ctx, siteID)
	if errors.Is(err, sites.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := a.deleteSite(ctx, siteID, actor); err != nil {
		return err
	}
	if cur.Spec.TLS == nil {
		return nil
	}
	list, err := a.Sites.List(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(s sites.Site) bool {
		return s.Spec.TLS != nil && s.Spec.TLS.Certificate == cur.Spec.TLS.Certificate
	}) {
		return nil
	}
	if c, err := a.Certs.Get(ctx, cur.Spec.TLS.Certificate); err == nil && c.Name == cur.Name {
		return a.Certs.Delete(ctx, c.ID)
	}
	return nil
}

func (a *App) siteShield(ctx context.Context, siteID string, on bool) error {
	mode := shield.ModeOff
	if on {
		mode = shield.ModeOn
	}
	_, err := a.Shield.SetSiteMode(ctx, shield.Options{Actor: "library", Sudo: true}, siteID, mode)
	return err
}

func (a *App) deleteSite(ctx context.Context, siteID, actor string) error {
	_, err := a.Sites.Delete(ctx, siteID, sites.Options{Actor: actor})
	if errors.Is(err, sites.ErrNotFound) {
		return nil
	}
	return err
}

func (a *App) vulnContainerAction(ctx context.Context, runtime, name, action string) error {
	list, err := a.Ctrs.List(ctx)
	if err != nil {
		return err
	}
	for _, c := range list {
		if c.Runtime == runtime && c.Name == name {
			_, err := a.Ctrs.Action(ctx, c.ID, action)
			return err
		}
	}
	return fmt.Errorf("%w: %s", vulns.ErrContainerGone, name)
}

func (a *App) publicSites(ctx context.Context) ([]sites.Site, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	root := a.Edge.Paths().Sites
	for i := range list {
		list[i] = list[i].Public(root)
	}
	return list, nil
}

func (a *App) renewPanelCert(context.Context, bool) error {
	var errs []error
	for _, t := range []config.TLS{a.Config.TLS, a.Config.PublicTLS} {
		if t.Cert == "" || !tlsutil.NeedsRenewal(t.Cert, time.Now()) {
			continue
		}
		if err := tlsutil.GenerateNeutral(t.Cert, t.Key); err != nil {
			errs = append(errs, err)
			continue
		}
		slog.Info("panel certificate renewed", "cert", t.Cert)
	}
	return errors.Join(errs...)
}

func (a *App) certChanged(ctx context.Context, id string) error {
	err := a.Sites.CertificateChanged(ctx, id)
	if names, e := a.Sites.UsingCertificate(ctx, id); e == nil && len(names) > 0 {
		if h3, e := a.Sites.HTTP3Sites(ctx); e == nil && slices.ContainsFunc(h3, func(n string) bool { return slices.Contains(names, n) }) {
			if e := a.FW.Refresh(ctx); e != nil {
				slog.Warn("firewall after a certificate change", "err", e)
			}
		}
	}
	if a.Panel != nil && a.Panel.PublicCertificate(ctx) == id {
		if e := a.Panel.ApplyPublic(ctx); e != nil {
			slog.Warn("public port certificate", "err", e)
		}
	}
	if a.Panel != nil && a.Panel.PanelCertificate(ctx) == id {
		if e := a.Panel.ApplyPanelCert(ctx); e != nil {
			slog.Warn("panel domain certificate", "err", e)
		}
	}
	return err
}

func (a *App) consentURL(r *http.Request, path string) string {
	if !server.OnPublic(r.Context()) {
		return path
	}
	return strings.TrimSuffix(a.mainURL(r), a.Config.EntryPath) + path
}

func (a *App) consentOrigin(ctx context.Context) string {
	if !a.Server.PublicOn() {
		return ""
	}
	v, err := a.Panel.Access(ctx, netip.Addr{})
	if err != nil || v.PublicURL == "" {
		return ""
	}
	u, err := url.Parse(v.PublicURL)
	if err != nil {
		return ""
	}
	r := (&http.Request{Host: u.Host}).WithContext(ctx)
	return strings.TrimSuffix(a.mainURL(r), a.Config.EntryPath)
}

func (a *App) oauthPrefix(r *http.Request) string {
	if server.OnPublic(r.Context()) {
		return a.Server.PublicPrefix()
	}
	return a.Config.EntryPath
}

func (a *App) mainURL(r *http.Request) string {
	if urls := a.Panel.InterfaceURLs(); len(urls) > 0 {
		return urlFor(httpx.ClientIP(r.Context()), urls)
	}
	if v, err := a.Panel.Access(r.Context(), netip.Addr{}); err == nil && v.Domain != "" {
		for _, u := range v.URLs {
			if strings.HasPrefix(u, "https://"+v.Domain+"/") || strings.HasPrefix(u, "https://"+v.Domain+":") {
				return u
			}
		}
	}
	return "https://" + net.JoinHostPort(requestHost(r.Host), strconv.Itoa(listenPort(a.Config.Listen))) + a.Config.EntryPath
}

func urlFor(client netip.Addr, urls []string) string {
	if !client.IsValid() || hostres.PublicAddr(client.Unmap()) {
		return urls[0]
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !hostres.PublicAddr(ip) {
			return raw
		}
	}
	return urls[0]
}

func requestHost(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
}

var errNotIssued = errors.New("the certificate is not issued yet")

func (a *App) publicCert(ctx context.Context, id, domain string) (string, string, error) {
	c, err := a.Certs.Get(ctx, id)
	if err != nil {
		return "", "", err
	}
	if !certs.Covers(*c, domain) {
		return "", "", fmt.Errorf("the certificate does not cover %s", domain)
	}
	chain, key, ok := a.Certs.Files(id)
	if !ok {
		return "", "", errNotIssued
	}
	return chain, key, nil
}

func (a *App) certInUse(ctx context.Context, id string) ([]string, error) {
	users, err := a.Sites.UsingCertificate(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.Panel != nil && a.Panel.PublicCertificate(ctx) == id {
		users = append(users, "public address")
	}
	if a.Panel != nil && a.Panel.PanelCertificate(ctx) == id && !slices.Contains(users, sites.PanelSite) {
		users = append(users, sites.PanelSite)
	}
	return users, nil
}

func (a *App) refreshPanelFirewall(ctx context.Context) {
	if err := a.FW.Refresh(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("firewall after a panel access change", "err", err)
	}
}

func (a *App) panelAudience() firewall.Audience {
	aud := firewall.Audience{}
	if a.Panel != nil {
		aud.Interfaces = a.Panel.AudienceInterfaces()
		aud.Closed = a.Panel.PortClosed()
	}
	aud.Trusted, _ = config.ParsePrefixes(a.Config.TrustedProxies)
	return aud
}

func (a *App) adoptAllowIPs(ctx context.Context) error {
	if len(a.Config.AllowIPs) == 0 {
		return nil
	}
	sources, err := panelSources(a.Config.AllowIPs)
	if err != nil {
		return fmt.Errorf("allow_ips: %w", err)
	}
	adopted, err := a.FW.AdoptPanelSources(ctx, sources)
	if err != nil {
		prefixes, _ := config.ParsePrefixes(sources)
		a.keptAllow = httpx.NewPrefixSet(prefixes)
		a.keptIPs = sources
		slog.Error("panel allow_ips could not move to the firewall; they keep limiting the panel until the panel row of the firewall has sources", "err", err)
		return nil
	}
	next := *a.Config
	next.AllowIPs = nil
	if err := next.Save(a.Config.Path()); err != nil {
		return err
	}
	if adopted {
		slog.Info("panel allow_ips moved to the firewall access of the panel", "sources", a.Config.AllowIPs)
	} else {
		slog.Warn("panel allow_ips ignored: the firewall already has panel sources, edit them in the panel row", "ignored", a.Config.AllowIPs)
	}
	a.Config.AllowIPs = nil
	return nil
}

func (a *App) setPanelAllow(set *httpx.PrefixSet) {
	if set == nil {
		set = a.keptAllow
	}
	a.Server.SetAllow(set)
}

func panelSources(list []string) ([]string, error) {
	var out []string
	for _, raw := range list {
		p, err := config.ParsePrefix(raw)
		if err != nil {
			return nil, err
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		s := p.String()
		if p.IsSingleIP() {
			s = p.Addr().String()
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (a *App) hooksSelfSigned() bool {
	if a.Server.PublicOn() && a.Panel.PublicViaEdge(context.Background()) {
		return false
	}
	if a.Server.PublicOn() {
		return !a.Server.PublicDomainCert()
	}
	return tlsutil.SelfSigned(a.Config.TLS.Cert)
}

func (a *App) openACME(ctx context.Context) (func(), bool, error) {
	if a.FW == nil {
		return func() {}, false, nil
	}
	return a.FW.OpenACME(ctx)
}

func (a *App) acmeInbound(ctx context.Context) string {
	if a.FW == nil {
		return ""
	}
	if !a.FW.DropsSources(ctx) {
		return ""
	}
	return "the firewall drops some sources by geo_block, asn_block, block lists or web access; while a certificate is validated over HTTP-01, tcp/80 skips them for the order (10 minutes at most), or use a DNS credential with the domain's zone to validate over DNS"
}

func hostTotalMemory() int64 { return hostres.ReadMemory().Total }
