package app

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/distribution/reference"

	"github.com/ingrest-dev/ingrest/internal/alerts"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/logs"
	"github.com/ingrest-dev/ingrest/internal/procs"
	"github.com/ingrest-dev/ingrest/internal/server"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systemd"
	"github.com/ingrest-dev/ingrest/internal/version"
)

func (a *App) onLogin(ip, userAgent string, newIP bool) {
	if a.Monitor != nil {
		a.async.Go(a.Monitor.RefreshProtected)
	}
	if a.Alerts == nil || !newIP {
		return
	}
	a.async.Go(func(ctx context.Context) { a.Alerts.Login(ctx, ip, userAgent, newIP) })
}

func (a *App) onTokenSeen(u server.TokenUse) {
	if a.Alerts == nil {
		return
	}
	cred := u.TokenID
	if u.Grant != "" {
		cred = u.Grant
	}
	a.async.Go(func(ctx context.Context) {
		if err := a.Alerts.TokenSeen(ctx, alerts.TokenUse{Cred: cred, Name: u.Name, Grant: u.Grant != "", MCP: u.MCP, Refused: u.Refused, IP: u.IP}); err != nil {
			slog.Warn("token address", "token", u.Name, "err", err)
		}
	})
}

func (a *App) geoLookup(ip netip.Addr) (string, uint32) {
	info := a.GeoIP.Lookup(ip)
	return info.Country, info.ASN
}

func (a *App) alertSites(ctx context.Context) ([]alerts.SiteTarget, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	certs, err := a.Certs.List(ctx)
	if err != nil {
		return nil, err
	}
	valid := map[string]bool{}
	for _, c := range certs {
		valid[c.ID] = c.Status == "valid"
	}
	out := []alerts.SiteTarget{}
	for _, s := range list {
		if !s.Enabled || s.Type == sites.TypeStream || len(s.Spec.Domains) == 0 {
			continue
		}
		t := alerts.SiteTarget{ID: s.ID, Name: s.Name, Domains: s.Spec.Domains, TLS: s.Spec.TLS != nil && valid[s.Spec.TLS.Certificate], Maintenance: s.Spec.Maintenance}
		if s.Spec.Private != "" {
			addrs := a.Mesh.Addrs(s.Spec.Private)
			if len(addrs) == 0 {
				t.Skip = true
			} else {
				t.Addr = addrs[0].String()
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func (a *App) alertCerts(ctx context.Context) ([]alerts.CertTarget, error) {
	list, err := a.Certs.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.CertTarget, 0, len(list))
	for _, c := range list {
		if c.Status == "pending" {
			continue
		}
		out = append(out, alerts.CertTarget{ID: c.ID, Name: c.Name, NotAfter: c.NotAfter, Error: c.LastError})
	}
	return out, nil
}

func (a *App) alertContainers(ctx context.Context) ([]alerts.ContainerTarget, error) {
	list, err := a.Ctrs.Cached(ctx, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.ContainerTarget, 0, len(list))
	for _, c := range list {
		out = append(out, alerts.ContainerTarget{ID: c.ID, Name: c.Name, State: c.State, Health: c.Health, FailingStreak: c.FailingStreak, RecentDies: c.RecentDies, OOMKilled: c.OOMKilled, ExitCode: c.ExitCode})
	}
	return out, nil
}

func (a *App) autobans(ctx context.Context, since time.Time) (int64, error) {
	return a.Store.Q.CountShieldEventsSince(ctx, db.CountShieldEventsSinceParams{Action: "autoban", At: since})
}

func (a *App) alertProcesses(ctx context.Context) ([]alerts.ProcessTarget, error) {
	list, err := a.Procs.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.ProcessTarget, 0, len(list))
	for _, p := range list {
		st := p.Status
		failed := st.Active == "failed" || st.Sub == "auto-restart"
		detail := strings.Join(slices.DeleteFunc([]string{st.Active, st.Sub, st.Result}, func(v string) bool { return v == "" }), " · ")
		if st.ExitStatus != nil {
			detail += fmt.Sprintf(" · exit %d", *st.ExitStatus)
		}
		if st.Restarts > 0 {
			detail += fmt.Sprintf(" · %d restarts", st.Restarts)
		}
		out = append(out, alerts.ProcessTarget{ID: p.ID, Name: p.Name, Failed: failed, Detail: detail})
	}
	return out, nil
}

func (a *App) sshKeyName(user, fingerprint string) (string, bool) {
	keys, err := a.SSH.Keys(user)
	if err != nil {
		return "", false
	}
	for _, k := range keys {
		if k.Fingerprint == fingerprint {
			return k.Comment, true
		}
	}
	return "", false
}

func (a *App) sshLoginAlert(ctx context.Context, l logs.Login) error {
	return a.Alerts.SSHLogin(ctx, alerts.SSHLogin{At: l.At, User: l.User, IP: l.IP, Method: l.Method, KeyType: l.KeyType, Fingerprint: l.Fingerprint, TTY: l.TTY, Prime: l.Prime})
}

func alertFailedUnits(ctx context.Context) ([]alerts.UnitTarget, error) {
	units, err := systemd.Failed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.UnitTarget, 0, len(units))
	for _, u := range units {
		if !strings.HasPrefix(u.Name, procs.UnitPrefix) {
			out = append(out, alerts.UnitTarget{Name: u.Name, Description: u.Description})
		}
	}
	return out, nil
}

func (a *App) alertMeshPeers(ctx context.Context) ([]alerts.MeshPeerTarget, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, site := range list {
		if !site.Enabled {
			continue
		}
		for _, u := range site.Spec.Upstreams {
			for _, srv := range u.Servers {
				if host, _, err := net.SplitHostPort(srv.Address); err == nil {
					used[strings.ToLower(host)] = true
				}
			}
		}
	}
	peers := a.Mesh.Peers(ctx)
	out := make([]alerts.MeshPeerTarget, 0, len(peers))
	for _, p := range peers {
		t := alerts.MeshPeerTarget{Name: p.Name, Addrs: p.Addresses, Online: p.Online}
		for _, h := range append([]string{p.Name, strings.TrimSuffix(p.DNSName, ".")}, p.Addresses...) {
			if h != "" && used[strings.ToLower(h)] {
				t.Used = true
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func (a *App) alertNodes(ctx context.Context) ([]alerts.NodeTarget, error) {
	rows, err := a.Store.Q.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := []alerts.NodeTarget{}
	for _, row := range rows {
		st, ok := a.Controller.Status(row.ID)
		if !ok {
			continue
		}
		out = append(out, alerts.NodeTarget{ID: row.ID, Name: row.Name, Online: st.Online, Unknown: st.Checked.IsZero(), Error: st.Error})
	}
	return out, nil
}

func (a *App) alertControllers(ctx context.Context) ([]alerts.ControllerTarget, error) {
	list, err := a.Agent.Outdated(ctx)
	if err != nil {
		return nil, err
	}
	out := []alerts.ControllerTarget{}
	for _, c := range list {
		out = append(out, alerts.ControllerTarget{ID: c.ID, Name: c.Name, Version: c.Version, Node: version.Version})
	}
	return out, nil
}

func (a *App) alertVulns(ctx context.Context) ([]alerts.VulnResponseTarget, error) {
	list, err := a.Vulns.Responses(ctx, true)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.VulnResponseTarget, 0, len(list))
	for _, v := range list {
		out = append(out, alerts.VulnResponseTarget{ID: v.ID, Kind: v.Kind, State: v.State, Subject: v.SubjectName, Vulns: v.Vulns, DueAt: v.DueAt, Note: v.Note})
	}
	return out, nil
}

func (a *App) alertOSUpdates(ctx context.Context) (alerts.OSUpdatesTarget, error) {
	st, err := a.OS.Status(ctx)
	if err != nil {
		return alerts.OSUpdatesTarget{}, err
	}
	return alerts.OSUpdatesTarget{Checked: st.CheckedAt != nil, Total: st.Total, Security: st.Security, Reboot: st.RebootRequired}, nil
}

const (
	libraryReuse = 5 * time.Minute
	failedReuse  = 30 * time.Second
)

func (a *App) alertLibraryUpdates(ctx context.Context) ([]alerts.LibraryUpdate, error) {
	return a.libUpdates.get(ctx, libraryReuse, func(ctx context.Context) ([]alerts.LibraryUpdate, error) {
		list, err := a.Library.Updates(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]alerts.LibraryUpdate, 0, len(list))
		for _, i := range list {
			out = append(out, alerts.LibraryUpdate{Name: i.Name, Version: i.Version, Latest: i.Latest})
		}
		return out, nil
	})
}

const failedUpdateAlert = 3 * 24 * time.Hour

func (a *App) alertContainerUpdates(ctx context.Context) ([]alerts.ContainerUpdate, error) {
	return a.ctrUpdates.get(ctx, libraryReuse, func(ctx context.Context) ([]alerts.ContainerUpdate, error) {
		ov, err := a.Ctrs.Updates(ctx)
		if err != nil {
			return nil, err
		}
		failed, err := a.Ctrs.FailedUpdates(ctx, time.Now().Add(-failedUpdateAlert))
		if err != nil {
			return nil, err
		}
		return containerUpdateAlerts(ov.Items, failed), nil
	})
}

func containerUpdateAlerts(items []containers.ContainerUpdateItem, failed []containers.FailedUpdate) []alerts.ContainerUpdate {
	out := []alerts.ContainerUpdate{}
	for _, it := range items {
		if it.When != "notify" || !it.Updatable || it.Status != "update" && it.Status != "pulled" {
			continue
		}
		target := it.TargetTag
		if it.Kind == "digest" {
			d := strings.TrimPrefix(it.RemoteDigest, "sha256:")
			target = d[:min(7, len(d))]
		}
		out = append(out, alerts.ContainerUpdate{Name: it.Name, Runtime: it.Runtime, Target: target})
	}
	for _, f := range failed {
		fail := alerts.ContainerUpdate{Runtime: f.Runtime, Repo: f.Repo, Target: f.Target, Failed: true, Reason: f.Reason}
		named, err := reference.ParseNormalizedNamed(f.Repo)
		found := false
		for _, it := range items {
			if it.Runtime != f.Runtime || !containers.FailureConcerns(it.Tag, f.Target) {
				continue
			}
			if ref, err := reference.ParseNormalizedNamed(it.Image); err == nil && ref.Name() == f.Repo {
				fail.Name, found = it.Name, true
				out = append(out, fail)
			}
		}
		if !found {
			fail.Name = f.Repo
			if err == nil {
				fail.Name = reference.FamiliarName(named)
			}
			out = append(out, fail)
		}
	}
	return out
}

func (a *App) resetContainerUpdates(events <-chan events.Event) {
	for e := range events {
		ev, _ := e.Data.(containers.ContainerEvent)
		if e.Type == "image" || ev.Type == "container" && (ev.Action == "create" || ev.Action == "destroy" || ev.Action == "rename") {
			a.ctrUpdates.reset()
		}
	}
}

type reuse[T any] struct {
	mu    sync.Mutex
	gen   atomic.Uint64
	clock func() time.Time
	at    time.Time
	v     T
	err   error
	ok    bool
	of    uint64
}

func (r *reuse[T]) get(ctx context.Context, ttl time.Duration, fn func(context.Context) (T, error)) (T, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.clock != nil {
		now = r.clock()
	}
	if r.ok && r.of == r.gen.Load() {
		keep := ttl
		if r.err != nil {
			keep = min(ttl, failedReuse)
		}
		if age := now.Sub(r.at); age < keep && age > -keep {
			return r.v, r.err
		}
	}
	gen := r.gen.Load()
	r.ok = false
	v, err := fn(ctx)
	if err != nil && ctx.Err() != nil {
		return v, err
	}
	r.v, r.err, r.at, r.of, r.ok = v, err, now, gen, true
	return v, err
}

func (r *reuse[T]) reset() { r.gen.Add(1) }

func (a *App) upgradable(ctx context.Context) map[string]string {
	st, err := a.OS.Status(ctx)
	if err != nil {
		return nil
	}
	out := make(map[string]string, len(st.Packages))
	for _, p := range st.Packages {
		out[p.Name] = p.Version
	}
	return out
}

func (a *App) victoriaURL(ctx context.Context, id string) (string, error) {
	in, err := a.Library.Installed(ctx, id)
	if err != nil {
		return "", err
	}
	if in.Slug != "victorialogs" {
		return "", fmt.Errorf("%s is not a VictoriaLogs install", in.Name)
	}
	if in.Port == 0 {
		return "", fmt.Errorf("%s has no published port", in.Name)
	}
	return fmt.Sprintf("http://127.0.0.1:%d", in.Port), nil
}

func (a *App) libraryParam(ctx context.Context, id, key string) (string, error) {
	in, err := a.Library.Installed(ctx, id)
	if err != nil {
		return "", err
	}
	return in.Params[key], nil
}

func (a *App) alertNewCountries(ctx context.Context, minRequests int64) ([]alerts.CountryTarget, error) {
	found, err := a.Analytics.NewCountries(ctx, minRequests)
	if err != nil {
		return nil, err
	}
	out := []alerts.CountryTarget{}
	for site, list := range found {
		for _, c := range list {
			out = append(out, alerts.CountryTarget{Site: site, Country: c.Country, Requests: c.Requests})
		}
	}
	return out, nil
}

func (a *App) alertUpstreams(ctx context.Context) ([]alerts.UpstreamTarget, error) {
	list, err := a.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	stats := map[bool]*edge.Stats{}
	var out []alerts.UpstreamTarget
	for _, site := range list {
		if !site.Enabled {
			continue
		}
		stream := site.Type == sites.TypeStream
		for _, u := range site.Spec.Upstreams {
			if u.Health == nil {
				continue
			}
			st, ok := stats[stream]
			if !ok {
				if st, err = a.Edge.Stats(ctx, stream); err != nil {
					return nil, err
				}
				stats[stream] = st
			}
			name := sites.UpstreamName(site.Name, u.Name)
			for _, addr := range slices.Sorted(maps.Keys(st.Peers[name])) {
				out = append(out, alerts.UpstreamTarget{SiteID: site.ID, Site: site.Name, Upstream: u.Name, Server: addr, Healthy: st.Peers[name][addr]["unhealthy"] == 0})
			}
		}
	}
	return out, nil
}

func (a *App) alertDeploys(ctx context.Context) ([]alerts.DeployFailure, error) {
	list, err := a.Apps.Failing(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.DeployFailure, 0, len(list))
	for _, f := range list {
		out = append(out, alerts.DeployFailure{AppID: f.AppID, Name: f.Name, Seq: f.Seq, Error: f.Error})
	}
	return out, nil
}

func (a *App) alertPgPools(ctx context.Context) ([]alerts.PgPoolTarget, error) {
	if a.PG == nil {
		return nil, nil
	}
	list, err := a.PG.PoolWaits(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.PgPoolTarget, 0, len(list))
	for _, w := range list {
		out = append(out, alerts.PgPoolTarget{InstanceID: w.InstanceID, Instance: w.Instance, Database: w.Database, User: w.User, Waiting: w.Waiting, MaxWait: w.MaxWait, Unknown: w.Unknown})
	}
	return out, nil
}

func (a *App) alertPgReplicas(ctx context.Context) ([]alerts.PgReplicaTarget, error) {
	if a.PG == nil {
		return nil, nil
	}
	list, err := a.PG.ReplicaLags(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.PgReplicaTarget, 0, len(list))
	for _, l := range list {
		out = append(out, alerts.PgReplicaTarget{InstanceID: l.InstanceID, Instance: l.Instance, ReplicaID: l.ReplicaID, Replica: l.Label, Lag: l.Lag, LagBytes: l.LagBytes, Unknown: l.Unknown})
	}
	return out, nil
}
