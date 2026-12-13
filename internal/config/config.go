package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/randutil"
)

const (
	Root        = "/opt/ingrest"
	DefaultPath = Root + "/etc/config.yaml"
)

var entryPathRe = regexp.MustCompile(`^/[A-Za-z0-9_-]{8,64}$`)

func ValidEntryPath(p string) bool { return entryPathRe.MatchString(p) }

func PageLike(p string) bool {
	return len(p) < 2 || !strings.ContainsFunc(p[1:], func(r rune) bool { return (r < 'a' || r > 'z') && r != '-' })
}

func NewSecretPath() string {
	for {
		if p := "/" + randutil.String(16); !PageLike(p) {
			return p
		}
	}
}

type TLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

type Paths struct {
	Data   string `yaml:"data"`
	Edge   string `yaml:"edge"`
	Run    string `yaml:"run"`
	Sites  string `yaml:"sites"`
	Stacks string `yaml:"stacks"`
	Apps   string `yaml:"apps"`
}

type Session struct {
	IdleTimeout     time.Duration `yaml:"idle_timeout"`
	AbsoluteTimeout time.Duration `yaml:"absolute_timeout"`
	SudoTimeout     time.Duration `yaml:"sudo_timeout"`
}

type Update struct {
	URL           string `yaml:"url,omitempty"`
	PublicKey     string `yaml:"public_key,omitempty"`
	EdgeURL       string `yaml:"edge_url,omitempty"`
	EdgePublicKey string `yaml:"edge_public_key,omitempty"`
}

type Dev struct {
	InsecureSkip2FA  bool          `yaml:"insecure_skip_2fa,omitempty"`
	FirewallConfirm  time.Duration `yaml:"firewall_confirm,omitempty"`
	OutboundFlush    time.Duration `yaml:"outbound_flush,omitempty"`
	RateLimitExempt  []string      `yaml:"rate_limit_exempt,omitempty"`
	AlertsEval       time.Duration `yaml:"alerts_eval,omitempty"`
	DriftEvery       time.Duration `yaml:"drift_every,omitempty"`
	ReplicaDownWait  time.Duration `yaml:"replica_down_wait,omitempty"`
	RebootReturn     time.Duration `yaml:"reboot_return,omitempty"`
	RebootLeadUnit   time.Duration `yaml:"reboot_lead_unit,omitempty"`
	StorageTimeout   time.Duration `yaml:"storage_timeout,omitempty"`
	BackupRetry      time.Duration `yaml:"backup_retry,omitempty"`
	ACMETimeout      time.Duration `yaml:"acme_timeout,omitempty"`
	UpdateGuard      time.Duration `yaml:"update_guard,omitempty"`
	DockerRemoveWait time.Duration `yaml:"docker_remove_wait,omitempty"`
	RecoverEvery     time.Duration `yaml:"recover_every,omitempty"`
	GitTimeout       time.Duration `yaml:"git_timeout,omitempty"`
	FirewallTick     time.Duration `yaml:"firewall_tick,omitempty"`
	WalSettle        time.Duration `yaml:"wal_settle,omitempty"`
	RestoreFastFail  bool          `yaml:"restore_fast_fail,omitempty"`
	VulnsDBKeep      bool          `yaml:"vulns_db_keep,omitempty"`
}

func (d Dev) Timers() []string {
	var set []string
	v, t := reflect.ValueOf(d), reflect.TypeFor[Dev]()
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		switch f := v.Field(i); {
		case name == "insecure_skip_2fa", name == "rate_limit_exempt":
		case f.Type() == reflect.TypeFor[time.Duration]() && f.Int() > 0, f.Kind() == reflect.Bool && f.Bool():
			set = append(set, name)
		}
	}
	return set
}

func (d Dev) Set() []string {
	var on []string
	if d.InsecureSkip2FA {
		on = append(on, "insecure_skip_2fa")
	}
	if len(d.RateLimitExempt) > 0 {
		on = append(on, "rate_limit_exempt")
	}
	return append(on, d.Timers()...)
}

func (d Dev) RateExempt(a netip.Addr) bool {
	if len(d.RateLimitExempt) == 0 || !a.IsValid() {
		return false
	}
	a = a.Unmap()
	for _, s := range d.RateLimitExempt {
		if e, err := netip.ParseAddr(s); err == nil && e.Unmap() == a {
			return true
		}
	}
	return false
}

func (c *Config) trustedProxy(a netip.Addr) bool {
	for _, s := range c.TrustedProxies {
		if p, err := ParsePrefix(s); err == nil && p.Contains(a) {
			return true
		}
	}
	return false
}

type Config struct {
	Listen           string   `yaml:"listen"`
	ListenFamily     string   `yaml:"listen_family,omitempty"`
	ListenInterfaces []string `yaml:"listen_interfaces,omitempty"`
	ListenEdgeOnly   bool     `yaml:"listen_edge_only,omitempty"`
	PublicListen     string   `yaml:"public_listen,omitempty"`
	PublicEdgeOnly   bool     `yaml:"public_edge_only,omitempty"`
	PublicInterfaces []string `yaml:"public_interfaces,omitempty"`
	PublicPath       string   `yaml:"public_path,omitempty"`
	PublicTLS        TLS      `yaml:"public_tls,omitempty"`
	EntryPath        string   `yaml:"entry_path"`
	AllowIPs         []string `yaml:"allow_ips,omitempty"`
	TrustedProxies   []string `yaml:"trusted_proxies"`
	Origins          []string `yaml:"origins"`
	TLS              TLS      `yaml:"tls"`
	Paths            Paths    `yaml:"paths"`
	Session          Session  `yaml:"session"`
	RuntimeSockets   []string `yaml:"runtime_sockets,omitempty"`
	Update           Update   `yaml:"update,omitempty"`
	Dev              Dev      `yaml:"dev,omitempty"`

	path string
}

func Default() *Config {
	return &Config{
		Listen: ":24817",
		Paths: Paths{
			Data:   Root + "/data",
			Edge:   Root + "/edge",
			Run:    "/run/ingrest",
			Sites:  "/srv/sites",
			Stacks: "/srv/stacks",
			Apps:   "/srv/apps",
		},
		Session: Session{
			IdleTimeout:     30 * time.Minute,
			AbsoluteTimeout: 12 * time.Hour,
			SudoTimeout:     15 * time.Minute,
		},
	}
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := Default()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.path = path
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

func (c *Config) Path() string { return c.path }

func (c *Config) Dir() string { return filepath.Dir(c.path) }

func (c *Config) MasterKeyPath() string { return filepath.Join(c.Dir(), "master.key") }

func PublicTLSPaths(dir string) TLS {
	return TLS{Cert: filepath.Join(dir, "tls", "public-cert.pem"), Key: filepath.Join(dir, "tls", "public-key.pem")}
}

func (c *Config) DatabasePath() string { return filepath.Join(c.Paths.Data, "ingrest.db") }

func (c *Config) Validate() error {
	var errs []error
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen: %w", err))
	}
	if err := c.validListenScope(); err != nil {
		errs = append(errs, err)
	}
	if c.PublicListen != "" {
		_, port, err := net.SplitHostPort(c.PublicListen)
		_, main, _ := net.SplitHostPort(c.Listen)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("public_listen: %w", err))
		case !validPort(port):
			errs = append(errs, errors.New("public_listen: the port must be a number from 1 to 65535"))
		case port == "80" || port == "443":
			errs = append(errs, errors.New("public_listen: 80 and 443 belong to the web server"))
		case port == main:
			errs = append(errs, errors.New("public_listen: must differ from the panel port"))
		case c.PublicTLS.Cert == "" || c.PublicTLS.Key == "":
			errs = append(errs, errors.New("public_tls: cert and key are required with public_listen"))
		}
	}
	if c.PublicEdgeOnly && c.PublicListen == "" {
		errs = append(errs, errors.New("public_edge_only: needs public_listen"))
	}
	if !entryPathRe.MatchString(c.EntryPath) {
		errs = append(errs, errors.New("entry_path: must match /[A-Za-z0-9_-]{8,64}"))
	}
	if c.PublicPath != "" && (!entryPathRe.MatchString(c.PublicPath) || c.PublicPath == c.EntryPath) {
		errs = append(errs, errors.New("public_path: must match /[A-Za-z0-9_-]{8,64} and differ from entry_path"))
	}
	if c.TLS.Cert == "" || c.TLS.Key == "" {
		errs = append(errs, errors.New("tls: cert and key are required"))
	}
	for _, s := range append(append([]string{}, c.AllowIPs...), c.TrustedProxies...) {
		if _, err := ParsePrefix(s); err != nil {
			errs = append(errs, err)
		}
	}
	for _, s := range c.Dev.RateLimitExempt {
		a, err := netip.ParseAddr(s)
		a = a.Unmap()
		switch {
		case err != nil || a.Zone() != "" || !a.IsPrivate():
			errs = append(errs, fmt.Errorf("dev.rate_limit_exempt: %q must be a single private address", s))
		case c.trustedProxy(a):
			errs = append(errs, fmt.Errorf("dev.rate_limit_exempt: %q is a trusted proxy: every client behind it would skip the limits", s))
		}
	}
	for _, o := range c.Origins {
		if !strings.HasPrefix(o, "https://") {
			errs = append(errs, fmt.Errorf("origins: %q must start with https://", o))
		}
	}
	for name, p := range map[string]string{"data": c.Paths.Data, "edge": c.Paths.Edge, "run": c.Paths.Run, "sites": c.Paths.Sites, "stacks": c.Paths.Stacks, "apps": c.Paths.Apps} {
		if !filepath.IsAbs(p) {
			errs = append(errs, fmt.Errorf("paths.%s: must be absolute", name))
		}
	}
	for name, u := range map[string]string{"url": c.Update.URL, "edge_url": c.Update.EdgeURL} {
		if u != "" && !strings.HasPrefix(u, "https://") && !loopbackHTTP(u) {
			errs = append(errs, fmt.Errorf("update.%s: must be https (plain http only on localhost)", name))
		}
	}
	if c.Session.IdleTimeout <= 0 || c.Session.AbsoluteTimeout < c.Session.IdleTimeout || c.Session.SudoTimeout <= 0 {
		errs = append(errs, errors.New("session: invalid timeouts"))
	}
	return errors.Join(errs...)
}

func (c *Config) Save(path string) error {
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(path, data, 0o600); err != nil {
		return err
	}
	c.path = path
	return nil
}

func ParsePrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("invalid CIDR %q", s)
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid IP %q", s)
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func ParsePrefixes(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, err := ParsePrefix(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == s
}

const (
	FamilyAny  = "any"
	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"
)

var familyAliases = map[string]string{"both": FamilyAny, "inet": FamilyIPv4, "inet6": FamilyIPv6}

func NormFamily(f string) string {
	if v, ok := familyAliases[f]; ok {
		return v
	}
	return f
}

var ifaceRe = regexp.MustCompile(`^[A-Za-z0-9_.:@-]{1,15}$`)

func ValidInterface(name string) bool {
	return ifaceRe.MatchString(name) && name != "." && name != ".."
}

func (c *Config) ListenHostFixed() bool { return HostFixed(c.Listen) }

func HostFixed(addr string) bool {
	host, _, _ := net.SplitHostPort(addr)
	return host != "" && host != "0.0.0.0" && host != "::"
}

func (c *Config) validListenScope() error {
	switch c.ListenFamily {
	case "", FamilyIPv4, FamilyIPv6:
	default:
		return errors.New("listen_family: must be ipv4, ipv6 or empty for both")
	}
	if err := validInterfaces("listen_interfaces", c.ListenInterfaces); err != nil {
		return err
	}
	if err := validInterfaces("public_interfaces", c.PublicInterfaces); err != nil {
		return err
	}
	if (c.ListenFamily != "" || len(c.ListenInterfaces) > 0) && c.ListenHostFixed() {
		return errors.New("listen_family and listen_interfaces need listen without a fixed address, like :24817")
	}
	if len(c.PublicInterfaces) > 0 && HostFixed(c.PublicListen) {
		return errors.New("public_interfaces need public_listen without a fixed address, like 0.0.0.0:41234")
	}
	return nil
}

func validInterfaces(key string, names []string) error {
	seen := map[string]bool{}
	for _, name := range names {
		if !ValidInterface(name) || seen[name] {
			return fmt.Errorf("%s: %q is not a valid interface name or is listed twice", key, name)
		}
		seen[name] = true
	}
	return nil
}

func (c *Config) Binds() []string {
	if c.ListenEdgeOnly {
		return []string{}
	}
	if c.ListenHostFixed() || c.ListenFamily == "" && len(c.ListenInterfaces) == 0 {
		return []string{c.Listen}
	}
	_, port, _ := net.SplitHostPort(c.Listen)
	host := ""
	switch c.ListenFamily {
	case FamilyIPv4:
		host = "0.0.0.0"
	case FamilyIPv6:
		host = "::"
	}
	return BindsOn(net.JoinHostPort(host, port), c.ListenInterfaces)
}

func (c *Config) PublicBinds() []string {
	if c.PublicListen == "" || c.PublicEdgeOnly {
		return []string{}
	}
	return BindsOn(c.PublicListen, c.PublicInterfaces)
}

func BindsOn(addr string, ifaces []string) []string {
	if len(ifaces) == 0 {
		return []string{addr}
	}
	out := make([]string, 0, len(ifaces))
	for _, name := range ifaces {
		out = append(out, addr+"@"+name)
	}
	return out
}

func loopbackHTTP(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || net.ParseIP(h).IsLoopback()
}
