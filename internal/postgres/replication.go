package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobReplEndpoint   = "postgres.replication.endpoint"
	labelEndpoint     = "dev.ingrest.postgres.endpoint"
	tlsMount          = "/tls"
	replPortFirst     = 15432
	replPortLast      = 15531
	defaultSlotKeepMB = 4096
	minSlotKeepMB     = 256
)

var ErrEndpoint = errors.New("replication endpoint")

type PgReplEndpoint struct {
	Advertise  string    `json:"advertise" doc:"IPv4 address replicas connect to; it is in the server certificate"`
	Port       int       `json:"port" doc:"Host port published on every IPv4 address; the firewall passes only replica addresses"`
	SlotKeepMB int       `json:"slot_keep_mb" doc:"WAL kept for a lagging replica (max_slot_wal_keep_size); past it the replica has to be rebuilt"`
	Applied    bool      `json:"applied" doc:"The container publishes the port with TLS on"`
	Removing   bool      `json:"removing,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type PgReplication struct {
	Endpoint  *PgReplEndpoint `json:"endpoint,omitempty"`
	Addresses []string        `json:"addresses" doc:"IPv4 addresses of this server's network interfaces, then its external address when one is set"`
	Blockers  []string        `json:"blockers" enum:"firewall,hba_open" doc:"What stops a new endpoint: firewall means the firewall or its container filtering is off; hba_open means the open access preset or a hand-edited pg_hba.conf"`
	Replicas  []PgReplica     `json:"replicas"`
}

type PgReplEndpointInput struct {
	Advertise  string `json:"advertise" minLength:"7" maxLength:"15" doc:"IPv4 address replicas connect to, usually the public one; it may be a NAT address not on this server"`
	SlotKeepMB int    `json:"slot_keep_mb,omitempty" minimum:"0" maximum:"1048576" doc:"Default 4096"`
}

type ReplPort struct {
	Instance string
	Port     int
	Sources  []netip.Addr
}

func (s *Service) tlsDir(id string) string {
	return filepath.Join(s.deps.Data, "postgres", id, "tls")
}

func (s *Service) endpointRow(ctx context.Context, id string) (*db.PgReplEndpoint, error) {
	ep, err := s.deps.Store.Q.GetPgReplEndpoint(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ep, nil
}

func (s *Service) activeEndpoint(ctx context.Context, id string) (*db.PgReplEndpoint, error) {
	ep, err := s.endpointRow(ctx, id)
	if err != nil || ep == nil || ep.Removing == 1 {
		return nil, err
	}
	return ep, nil
}

func endpointLabel(ep *db.PgReplEndpoint) string {
	if ep == nil {
		return ""
	}
	return strconv.Itoa(int(ep.Port))
}

func tlsFlags() []string {
	return []string{
		"-c", "ssl=on",
		"-c", "ssl_cert_file=" + tlsMount + "/server.crt",
		"-c", "ssl_key_file=" + tlsMount + "/server.key",
		"-c", "ssl_ca_file=" + tlsMount + "/ca.crt",
		"-c", "ssl_min_protocol_version=TLSv1.3",
	}
}

func (s *Service) writeTLS(r db.PgInstance, ep *db.PgReplEndpoint) error {
	key, err := s.deps.Box.Open(ep.ServerKey, "pg-tls:"+r.ID)
	if err != nil {
		return err
	}
	return s.writeTLSFiles(r.ID, map[string][]byte{"ca.crt": []byte(ep.CaCert), "server.crt": []byte(ep.ServerCert), "server.key": key})
}

func (s *Service) writeTLSFiles(id string, files map[string][]byte) error {
	dir := s.tlsDir(id)
	if err := s.ownedDir(dir, 0o750, 0, pgUID); err != nil {
		return err
	}
	for name, data := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".key") {
			mode = 0o600
		}
		if err := s.writeOwned(dir, name, bytes.NewReader(data), mode, pgUID, pgUID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Replication(ctx context.Context, id string) (*PgReplication, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &PgReplication{Addresses: []string{}, Blockers: s.endpointBlockers(ctx, r), Replicas: []PgReplica{}}
	for _, a := range s.hostAddrs() {
		out.Addresses = append(out.Addresses, a.String())
	}
	ep, err := s.endpointRow(ctx, id)
	if err != nil || ep == nil {
		return out, err
	}
	out.Endpoint = &PgReplEndpoint{Advertise: ep.Advertise, Port: int(ep.Port), SlotKeepMB: int(ep.SlotKeepMb), Removing: ep.Removing == 1, CreatedAt: ep.CreatedAt}
	if st, err := s.containerState(ctx, r); err == nil && st != nil {
		out.Endpoint.Applied = ep.Removing == 0 && st.Labels[labelEndpoint] == endpointLabel(ep)
	}
	out.Replicas, err = s.replicas(ctx, r)
	return out, err
}

func (s *Service) hostAddrs() []netip.Addr {
	if s.deps.HostAddrs == nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range s.deps.HostAddrs() {
		if a = a.Unmap(); a.Is4() && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

func (s *Service) endpointBlockers(ctx context.Context, r db.PgInstance) []string {
	out := []string{}
	if ok, err := s.firewallReady(ctx); err != nil || !ok {
		out = append(out, "firewall")
	}
	if h, err := s.hbaOf(ctx, r); err == nil && h.Preset != "private" && h.Preset != hbaPresetOwn {
		out = append(out, "hba_open")
	}
	return out
}

func (s *Service) firewallReady(ctx context.Context) (bool, error) {
	if s.deps.FirewallReady == nil {
		return false, nil
	}
	return s.deps.FirewallReady(ctx)
}

func (s *Service) firewallChanged(ctx context.Context) error {
	if s.deps.FirewallChanged == nil {
		return nil
	}
	return s.deps.FirewallChanged(ctx)
}

func advertiseAddr(v string) (netip.Addr, error) {
	return ipv4Field("advertise", v)
}

func ipv4Field(field, v string) (netip.Addr, error) {
	a, err := netip.ParseAddr(v)
	if err != nil || !a.Is4() {
		return netip.Addr{}, invalid(field, "IPv4 address expected")
	}
	if !a.IsGlobalUnicast() {
		return netip.Addr{}, invalid(field, "%s is not a unicast address other hosts can reach", a)
	}
	return a, nil
}

func portFreeAll(ctx context.Context, port int) bool {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

func (s *Service) SetEndpoint(ctx context.Context, id string, in PgReplEndpointInput) error {
	if err := s.writable(ctx, id); err != nil {
		return err
	}
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	ip, err := advertiseAddr(in.Advertise)
	if err != nil {
		return err
	}
	keep := in.SlotKeepMB
	if keep == 0 {
		keep = defaultSlotKeepMB
	}
	if keep < minSlotKeepMB {
		return invalid("slot_keep_mb", "at least %d MB", minSlotKeepMB)
	}
	if b := s.endpointBlockers(ctx, r); len(b) > 0 {
		if b[0] == "firewall" {
			return fmt.Errorf("%w: turn on the firewall with container filtering first; it keeps the port closed to everyone but the replicas", ErrEndpoint)
		}
		return fmt.Errorf("%w: pg_hba.conf lets any address log in (open preset or hand edits); switch to private or own first", ErrEndpoint)
	}
	if err := s.storeEndpoint(ctx, r, ip, keep); err != nil {
		return err
	}
	return s.firewallChanged(ctx)
}

func (s *Service) storeEndpoint(ctx context.Context, r db.PgInstance, ip netip.Addr, keep int) error {
	id := r.ID
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	ep, err := s.endpointRow(ctx, id)
	if err != nil {
		return err
	}
	var ca keyPair
	if ep != nil {
		key, err := s.deps.Box.Open(ep.CaKey, "pg-ca:"+id)
		if err != nil {
			return err
		}
		ca = keyPair{cert: []byte(ep.CaCert), key: key}
	} else if ca, err = newCA(r.Name, now); err != nil {
		return err
	}
	srv, err := serverCert(ca, ip, now)
	if err != nil {
		return err
	}
	srvKey, err := s.deps.Box.Seal(srv.key, "pg-tls:"+id)
	if err != nil {
		return err
	}
	if ep != nil {
		return s.deps.Store.Q.UpdatePgReplEndpoint(ctx, db.UpdatePgReplEndpointParams{Advertise: ip.String(), SlotKeepMb: int64(keep), ServerCert: string(srv.cert), ServerKey: srvKey, UpdatedAt: now, InstanceID: id})
	}
	return s.insertEndpoint(ctx, r, ip, keep, ca, srv, srvKey, now)
}

func (s *Service) insertEndpoint(ctx context.Context, r db.PgInstance, ip netip.Addr, keep int, ca, srv keyPair, srvKey []byte, now time.Time) error {
	caKey, err := s.deps.Box.Seal(ca.key, "pg-ca:"+r.ID)
	if err != nil {
		return err
	}
	rows, err := s.deps.Store.Q.ListPgReplEndpoints(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	used := map[int]bool{}
	for _, e := range rows {
		used[int(e.Port)] = true
	}
	port := 0
	for p := replPortFirst; p <= replPortLast; p++ {
		if !used[p] && portFreeAll(ctx, p) {
			port = p
			break
		}
	}
	if port == 0 {
		return fmt.Errorf("%w: no free port between %d and %d", ErrEndpoint, replPortFirst, replPortLast)
	}
	return s.deps.Store.Q.InsertPgReplEndpoint(ctx, db.InsertPgReplEndpointParams{
		InstanceID: r.ID, Advertise: ip.String(), Port: int64(port), SlotKeepMb: int64(keep), CaCert: string(ca.cert), CaKey: caKey,
		ServerCert: string(srv.cert), ServerKey: srvKey, CreatedAt: now, UpdatedAt: now,
	})
}

func (s *Service) RemoveEndpoint(ctx context.Context, id string) error {
	release, err := s.exclusive(id)
	if err != nil {
		return err
	}
	defer release()
	if _, err := s.managedRow(ctx, id); err != nil {
		return err
	}
	ep, err := s.endpointRow(ctx, id)
	if err != nil {
		return err
	}
	if ep == nil {
		return ErrNotFound
	}
	if err := s.noReplicas(ctx, id, "turning off the endpoint"); err != nil {
		return err
	}
	return s.deps.Store.Q.SetPgReplEndpointRemoving(ctx, db.SetPgReplEndpointRemovingParams{UpdatedAt: s.now().UTC(), InstanceID: id})
}

func (s *Service) RunEndpoint(ctx context.Context, log Logger, id string) error {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return err
	}
	ep, err := s.endpointRow(ctx, id)
	if err != nil {
		return err
	}
	if ep == nil {
		return s.startable(ctx, id)
	}
	if ep.Removing == 0 {
		if err := s.startable(ctx, id); err != nil {
			return err
		}
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if ep.Removing == 1 {
		return s.dropEndpoint(ctx, log, cli, r)
	}
	if err := s.firewallChanged(ctx); err != nil {
		return fmt.Errorf("firewall: %w", err)
	}
	if err := s.writeTLS(r, ep); err != nil {
		return fmt.Errorf("TLS files: %w", err)
	}
	st, err := s.containerState(ctx, r)
	if err != nil {
		return err
	}
	if st == nil || st.Labels[labelEndpoint] != endpointLabel(ep) {
		log.Logf("Recreating %s to publish port %d with TLS", ContainerName(r.Name), ep.Port)
		if err := s.recreate(ctx, cli, r, log); err != nil {
			return err
		}
	}
	log.Logf("Setting wal_compression and max_slot_wal_keep_size")
	return s.replConf(ctx, r, []string{
		"ALTER SYSTEM SET wal_compression = 'zstd'",
		fmt.Sprintf("ALTER SYSTEM SET max_slot_wal_keep_size = '%dMB'", ep.SlotKeepMb),
	})
}

func (s *Service) replSettings(ctx context.Context, r db.PgInstance, stmts []string) error {
	defer s.confLock(r.ID)()
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return err
	}
	defer closeConn(conn)
	for _, q := range append(stmts, "SELECT pg_reload_conf()") {
		if _, err := conn.Exec(ctx, q); err != nil {
			return sqlErr(err)
		}
	}
	return nil
}

func (s *Service) dropEndpoint(ctx context.Context, log Logger, cli *client.Client, r db.PgInstance) error {
	st, err := s.containerState(ctx, r)
	if err != nil {
		return err
	}
	f, err := s.fenced(ctx, r.ID)
	if err != nil {
		return err
	}
	fenced := f != nil
	if fenced {
		log.Logf("%s is fenced: the container keeps the port until it is recreated, the firewall closes it now", ContainerName(r.Name))
		st = nil
	}
	if st != nil && st.Labels[labelEndpoint] != "" {
		log.Logf("Recreating %s without the replication port", ContainerName(r.Name))
		if err := s.recreate(ctx, cli, r, log); err != nil {
			return err
		}
	}
	if st != nil {
		if err := s.replConf(ctx, r, []string{"ALTER SYSTEM RESET max_slot_wal_keep_size"}); err != nil {
			log.Logf("Resetting max_slot_wal_keep_size: %v", err)
		}
	}
	if err := s.deps.Store.Q.DeletePgReplEndpoint(ctx, r.ID); err != nil {
		return err
	}
	if !fenced {
		if err := os.RemoveAll(s.tlsDir(r.ID)); err != nil {
			return err
		}
	}
	return s.firewallChanged(ctx)
}

func (s *Service) ReplPorts(ctx context.Context) []ReplPort {
	rows, err := s.deps.Store.Q.ListPgReplEndpoints(ctx, store.LocalNode)
	if err != nil {
		slog.Warn("replication ports", "err", err)
		if last, ok := s.replPorts.Load().([]ReplPort); ok {
			return last
		}
		return nil
	}
	srcs, err := s.replicaSourcesByInstance(ctx)
	if err != nil {
		slog.Warn("replication sources", "err", err)
		if last, ok := s.replPorts.Load().([]ReplPort); ok {
			return last
		}
	}
	out := make([]ReplPort, 0, len(rows))
	for _, e := range rows {
		out = append(out, ReplPort{Instance: e.InstanceName, Port: int(e.Port), Sources: srcs[e.InstanceID]})
	}
	s.replPorts.Store(out)
	return out
}
