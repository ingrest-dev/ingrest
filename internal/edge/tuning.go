package edge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	DefaultReject = "reject"
	DefaultClose  = "close"
	DefaultStub   = "stub"

	defaultCertDir = "_default"
)

type EdgeTuning struct {
	Workers          int             `json:"workers" minimum:"0" maximum:"256" doc:"worker_processes; 0 is auto (one per CPU core)"`
	Connections      int             `json:"connections" minimum:"256" maximum:"1048576" doc:"worker_connections"`
	RlimitNofile     int             `json:"rlimit_nofile" minimum:"1024" maximum:"1048576" doc:"worker_rlimit_nofile; at least worker_connections"`
	KeepaliveTimeout int             `json:"keepalive_timeout" minimum:"0" maximum:"3600" doc:"Client keep-alive timeout in seconds; 0 disables keep-alive"`
	SSLSessionCache  int             `json:"ssl_session_cache" minimum:"1" maximum:"1024" doc:"Shared TLS session cache in MiB (about 4000 sessions per MiB)"`
	MultiAccept      bool            `json:"multi_accept" doc:"Accept all new connections at once"`
	Reuseport        bool            `json:"reuseport" doc:"A listening socket per worker on ports 80 and 443; the kernel spreads connections"`
	Sendfile         bool            `json:"sendfile" doc:"sendfile and tcp_nopush for static files"`
	ServerTokens     bool            `json:"server_tokens" doc:"Show the web server version in the Server header and error pages"`
	OpenFileCache    int             `json:"open_file_cache" minimum:"0" maximum:"1000000" doc:"Cached file descriptors and metadata for static files; 0 turns the cache off"`
	DefaultServer    string          `json:"default_server" enum:"reject,close,stub" doc:"Requests to an IP or an unknown domain: reject (444 on HTTP, TLS handshake rejected), close (444 on both, self-signed certificate on 443), stub (421 stub page)"`
	IPv6             string          `json:"ipv6,omitempty" enum:"auto,on,off" doc:"Listen on [::] and resolve AAAA records; auto (default) turns IPv6 on when the host has a global address and a default route"`
	QUIC             bool            `json:"quic" doc:"Allow HTTP/3 (QUIC on UDP 443) for sites. Off: no site can turn HTTP/3 on and nothing listens on 443/udp; it cannot be turned off while sites use HTTP/3. On: 443/udp opens only while some site uses HTTP/3"`
	LogBuffer        string          `json:"log_buffer,omitempty" enum:"off,1s,5s,60s" doc:"Buffer of the shared access and stream logs: off writes every line at once; 1s (default) and 5s collect up to 32 KiB, 60s up to 256 KiB, and write at least that often. Analytics, Shield autoban and the logs page see a line at most that much later"`
	QUICBPF          bool            `json:"quic_bpf,omitempty" doc:"quic_bpf: route HTTP/3 packets to their worker with eBPF, so connections survive reloads. Gives the web server container BPF, PERFMON and NET_ADMIN on the host network; changing it restarts the container"`
	Compression      EdgeCompression `json:"compression" doc:"Compression defaults of sites with compression on; a site can override each value. Empty values use the built-in defaults"`
}

const (
	IPv6Auto = "auto"
	IPv6On   = "on"
	IPv6Off  = "off"
)

func DefaultTuning() EdgeTuning {
	return EdgeTuning{Connections: 16384, RlimitNofile: 65536, KeepaliveTimeout: 65, SSLSessionCache: 10, Reuseport: true, Sendfile: true, DefaultServer: DefaultReject, LogBuffer: LogBuffer1s, Compression: DefaultCompression()}
}

func zeroTuning(t EdgeTuning) bool {
	t.Compression, t.LogBuffer = EdgeCompression{}, ""
	return reflect.DeepEqual(t, EdgeTuning{})
}

func (s Settings) tuning() EdgeTuning {
	t := s.Tuning
	c := t.Compression.Over(DefaultCompression())
	lb := t.LogBuffer
	if zeroTuning(t) {
		t = DefaultTuning()
	}
	t.Compression = c
	if t.LogBuffer = lb; lb == "" {
		t.LogBuffer = LogBuffer1s
	}
	return t
}

func (t EdgeTuning) Validate() error {
	switch {
	case t.Workers < 0 || t.Workers > 256:
		return fmt.Errorf("%w: workers must be 0 (auto) to 256", ErrInvalid)
	case t.Connections < 256 || t.Connections > 1<<20:
		return fmt.Errorf("%w: connections must be 256 to 1048576", ErrInvalid)
	case t.RlimitNofile < 1024 || t.RlimitNofile > 1<<20:
		return fmt.Errorf("%w: rlimit_nofile must be 1024 to 1048576", ErrInvalid)
	case t.RlimitNofile < t.Connections:
		return fmt.Errorf("%w: rlimit_nofile must be at least connections", ErrInvalid)
	case t.KeepaliveTimeout < 0 || t.KeepaliveTimeout > 3600:
		return fmt.Errorf("%w: keepalive_timeout must be 0 to 3600 seconds", ErrInvalid)
	case t.OpenFileCache < 0 || t.OpenFileCache > 1_000_000:
		return fmt.Errorf("%w: open_file_cache must be 0 to 1000000", ErrInvalid)
	case t.SSLSessionCache < 1 || t.SSLSessionCache > 1024:
		return fmt.Errorf("%w: ssl_session_cache must be 1 to 1024 MiB", ErrInvalid)
	}
	switch t.IPv6 {
	case "", IPv6Auto, IPv6On, IPv6Off:
	default:
		return fmt.Errorf("%w: ipv6 must be auto, on or off", ErrInvalid)
	}
	switch t.LogBuffer {
	case "", LogBufferOff, LogBuffer1s, LogBuffer5s, LogBuffer60s:
	default:
		return fmt.Errorf("%w: log_buffer must be off, 1s, 5s or 60s", ErrInvalid)
	}
	switch t.DefaultServer {
	case DefaultReject, DefaultClose, DefaultStub:
	default:
		return fmt.Errorf("%w: default_server must be reject, close or stub", ErrInvalid)
	}
	return t.Compression.Validate()
}

func (m *Manager) Tuning(ctx context.Context) (EdgeTuning, error) {
	s, err := m.Settings(ctx)
	return s.tuning(), err
}

func (m *Manager) SetTuning(ctx context.Context, t EdgeTuning, meta Meta, dryRun, force bool) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, pendingEdit{}, confEdit{strict: true, force: force})
	return m.change(ctx, func(s *Settings) { s.setTuning(t) }, meta, dryRun)
}

func (m *Manager) change(ctx context.Context, mutate func(*Settings), meta Meta, dryRun bool) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changeLocked(strictEdit(ctx), mutate, meta, dryRun)
}

func (m *Manager) changeLocked(ctx context.Context, mutate func(*Settings), meta Meta, dryRun bool) (string, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return "", err
	}
	was := s.tuning()
	mutate(&s)
	if err := s.Validate(); err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, pendingSettings{}, s)
	b, snapshot, err := m.bundle(ctx)
	if err != nil {
		return "", err
	}
	if was.QUIC && !s.tuning().QUIC && len(b.HTTP3) > 0 {
		return "", fmt.Errorf("%w: HTTP/3 is on for sites %s; turn it off there first", ErrInvalid, strings.Join(b.HTTP3, ", "))
	}
	if dryRun {
		return m.dryRun(ctx, s, b)
	}
	if inPreview(ctx) {
		return "", errors.New("a preview source applies only to dry runs")
	}
	save := func(ctx context.Context, q *db.Queries) error { return saveSettings(ctx, q, s) }
	if _, _, _, err := m.current(ctx); errors.Is(err, ErrNotDeployed) {
		_, main, err := m.render(ctx, s, b)
		if err != nil {
			return "", err
		}
		commit := chainCommit(save, m.saveConf(main))
		return "", m.st.Tx(ctx, func(q *db.Queries) error { return commit(ctx, q) })
	} else if err != nil {
		return "", err
	}
	meta.Snapshot = snapshot
	if s.tuning().QUICBPF != was.QUICBPF {
		return m.recreate(ctx, s, b, meta, save)
	}
	applied, err := m.applySettings(ctx, s, b, meta, save)
	if err != nil {
		return "", err
	}
	return applied.Diff, nil
}

func (m *Manager) defaultCertPaths() (string, string) {
	dir := filepath.Join(m.paths.Certs, defaultCertDir)
	return filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
}

func (m *Manager) defaultCert() (string, string, error) {
	dir := filepath.Join(m.paths.Certs, defaultCertDir)
	crt, key := m.defaultCertPaths()
	if _, err := os.Stat(crt); err == nil {
		if _, err := os.Stat(key); err == nil {
			return crt, key, nil
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	pk, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &pk.PublicKey, pk)
	if err != nil {
		return "", "", err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(pk)
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return "", "", err
	}
	return crt, key, nil
}

func (s Settings) QUIC() bool { return s.tuning().QUIC }

const (
	LogBufferOff = "off"
	LogBuffer1s  = "1s"
	LogBuffer5s  = "5s"
	LogBuffer60s = "60s"
)

func (t EdgeTuning) LogBufferArgs() string {
	switch t.LogBuffer {
	case LogBufferOff:
		return ""
	case LogBuffer5s:
		return " buffer=32k flush=5s"
	case LogBuffer60s:
		return " buffer=256k flush=60s"
	}
	return " buffer=32k flush=1s"
}

func (s Settings) LogBufferArgs() string { return s.tuning().LogBufferArgs() }

func (m *Manager) AllowQUIC(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil || s.Tuning.QUIC {
		return err
	}
	s.Tuning = s.tuning()
	s.Tuning.QUIC = true
	return saveSettings(ctx, m.st.Q, s)
}
