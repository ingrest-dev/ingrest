package shield

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	previewMaxSamples = 8
	previewTop        = 5
)

var (
	previewMaxLines int64 = 3_000_000
	previewMaxRead  int64 = 12_000_000
)

type previewCount struct{ window, read int64 }

func (c *previewCount) full() bool { return c.window >= previewMaxLines || c.read >= previewMaxRead }

type PreviewRequest struct {
	Rule        ShieldRule
	Sites       []string
	Bots        map[string][]netip.Prefix
	Trusted     []netip.Prefix
	TrustedBots []netip.Prefix
	Hours       int
}

type PreviewTop struct {
	Key     string `json:"key"`
	Count   int64  `json:"count"`
	Country string `json:"country,omitempty"`
}

type PreviewSample struct {
	At        time.Time `json:"at"`
	IP        string    `json:"ip"`
	Country   string    `json:"country,omitempty"`
	Site      string    `json:"site"`
	Method    string    `json:"method"`
	URI       string    `json:"uri"`
	UserAgent string    `json:"user_agent,omitempty"`
	Status    int       `json:"status"`
	Bot       string    `json:"bot,omitempty"`
	JA4       string    `json:"ja4,omitempty"`
}

type RulePreview struct {
	Hours       int             `json:"hours"`
	From        *time.Time      `json:"from,omitempty" doc:"Oldest log entry that was read"`
	Scanned     int64           `json:"scanned" doc:"Requests in the window, panel probes and scanner traffic excluded"`
	Matched     int64           `json:"matched"`
	IPs         int             `json:"ips" doc:"Distinct addresses among matched requests"`
	Success     int64           `json:"success" doc:"Matched requests that got a 2xx or 3xx answer; likely legitimate traffic the rule would also hit"`
	Truncated   bool            `json:"truncated,omitempty"`
	Approximate []string        `json:"approximate,omitempty" doc:"Conditions the log cannot evaluate; they were treated as matching"`
	TopIPs      []PreviewTop    `json:"top_ips"`
	TopPaths    []PreviewTop    `json:"top_paths"`
	TopSites    []PreviewTop    `json:"top_sites"`
	Samples     []PreviewSample `json:"samples"`
}

type compiledCond struct {
	c        ShieldCondition
	prefixes []netip.Prefix
	re       *regexp.Regexp
}

func compileCond(c ShieldCondition) (compiledCond, error) {
	cc := compiledCond{c: c}
	switch c.Field {
	case "ip":
		for _, v := range c.Values {
			p, err := netip.ParsePrefix(v)
			if err != nil {
				return cc, err
			}
			cc.prefixes = append(cc.prefixes, p)
		}
		return cc, nil
	case "country", "asn", "bot", "header", "tls", "file":
		return cc, nil
	}
	pats := patterns(c)
	insensitive := strings.HasPrefix(pats[0], "~*")
	for i, p := range pats {
		pats[i] = "(?:" + strings.TrimPrefix(strings.TrimPrefix(p, "~*"), "~") + ")"
	}
	pat := strings.Join(pats, "|")
	if insensitive {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	cc.re = re
	return cc, err
}

type previewEntry struct {
	ip      netip.Addr
	country string
	asn     string
	host    string
	path    string
	method  string
	ua      string
	ja4     string
	bot     string
	hidden  bool
}

func (cc compiledCond) match(e *previewEntry) bool {
	c := cc.c
	var hit bool
	switch c.Field {
	case "ip":
		hit = slices.ContainsFunc(cc.prefixes, func(p netip.Prefix) bool { return p.Contains(e.ip) })
	case "country", "asn":
		v := e.country
		if c.Field == "asn" {
			v = e.asn
		}
		if v == "" {
			return false
		}
		hit = slices.Contains(c.Values, v)
	case "bot":
		hit = botMatches(e.bot, c.Values)
	case "tls":
		hit = slices.Contains(c.Values, cmp.Or(TLSFamily(e.ja4), TLSNone))
	case "file":
		hit = e.hidden
	case "header":
		return true
	default:
		v := map[string]string{"host": e.host, "path": e.path, "method": e.method, "user_agent": e.ua, "ja4": e.ja4}[c.Field]
		hit = cc.re.MatchString(v)
	}
	if c.negated() {
		return !hit
	}
	return hit
}

func requestPath(uri string) string {
	p, _, _ := strings.Cut(uri, "?")
	if d, err := url.PathUnescape(p); err == nil {
		p = d
	}
	clean := path.Clean("/" + p)
	if strings.HasSuffix(p, "/") && clean != "/" {
		clean += "/"
	}
	return clean
}

func (m *Monitor) Preview(ctx context.Context, req PreviewRequest) (*RulePreview, error) {
	if m.deps.AccessLog == "" {
		return nil, errors.New("the access log is not configured")
	}
	conds := make([]compiledCond, 0, len(req.Rule.Conditions))
	out := emptyPreview(req.Hours)
	for _, c := range req.Rule.Conditions {
		cc, err := compileCond(c)
		if err != nil {
			return nil, err
		}
		if c.Field == "header" {
			out.Approximate = append(out.Approximate, "header "+c.Header)
		}
		conds = append(conds, cc)
	}
	since := m.now().Add(-time.Duration(req.Hours) * time.Hour)
	ips := map[string]int64{}
	paths := map[string]int64{}
	sitesHit := map[string]int64{}
	geo := map[netip.Addr][2]string{}
	var lines previewCount
	for _, file := range []string{m.deps.AccessLog, m.deps.AccessLog + ".1"} {
		err := m.scanFile(ctx, file, since, &lines, func(l AccessEntry, at time.Time, ip netip.Addr) {
			if at.Before(since) {
				return
			}
			lines.window++
			if req.skips(l.Site, ip) {
				return
			}
			if out.From == nil || at.Before(*out.From) {
				t := at
				out.From = &t
			}
			out.Scanned++
			e := previewEntry{ip: ip, host: strings.ToLower(l.Host), path: requestPath(l.URI), method: l.Method, ua: l.UserAgent, ja4: l.JA4, hidden: l.Hidden == "1"}
			if m.deps.Geo != nil {
				g, ok := geo[ip]
				if !ok {
					c, asn, _ := m.deps.Geo(ip)
					g = [2]string{c, ""}
					if asn > 0 {
						g[1] = strconv.FormatUint(uint64(asn), 10)
					}
					geo[ip] = g
				}
				e.country, e.asn = g[0], g[1]
			}
			if slices.ContainsFunc(req.TrustedBots, func(p netip.Prefix) bool { return p.Contains(ip) }) {
				e.country, e.asn = "", ""
			}
			e.bot = ClassifyBot(l.UserAgent, l.JA4, ip, req.Bots)
			for _, c := range conds {
				if !c.match(&e) {
					return
				}
			}
			out.Matched++
			if l.Status >= 200 && l.Status < 400 {
				out.Success++
			}
			ips[ip.String()]++
			paths[e.path]++
			sitesHit[l.Site]++
			if len(out.Samples) < previewMaxSamples {
				out.Samples = append(out.Samples, PreviewSample{
					At: at, IP: ip.String(), Country: e.country, Site: l.Site, Method: l.Method, URI: textx.Cut(l.URI, 300),
					UserAgent: textx.Cut(l.UserAgent, 200), Status: l.Status, Bot: e.bot, JA4: l.JA4,
				})
			}
		})
		if err != nil {
			return nil, err
		}
		if lines.full() {
			out.Truncated = true
			break
		}
	}
	out.IPs = len(ips)
	out.TopIPs = topOf(ips, func(k string) string {
		if a, err := netip.ParseAddr(k); err == nil {
			return geo[a][0]
		}
		return ""
	})
	out.TopPaths = topOf(paths, nil)
	out.TopSites = topOf(sitesHit, nil)
	return out, nil
}

func (m *Monitor) scanFile(ctx context.Context, file string, since time.Time, lines *previewCount, fn func(AccessEntry, time.Time, netip.Addr)) error {
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r, err := fromWindow(f, since)
	if err != nil {
		return err
	}
	return m.scanPreview(ctx, r, fn, lines)
}

func (m *Monitor) scanPreview(ctx context.Context, r io.Reader, fn func(AccessEntry, time.Time, netip.Addr), lines *previewCount) error {
	return eachLine(r, func(raw []byte) error {
		if lines.full() {
			return errStop
		}
		if lines.read++; lines.read%100000 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if l, at, ip, ok := previewLine(raw); ok {
			fn(l, at, ip)
		}
		return nil
	})
}

func previewLine(raw []byte) (AccessEntry, time.Time, netip.Addr, bool) {
	l, ok := ParseAccess(raw)
	if !ok || l.Site == "" {
		return l, time.Time{}, netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(l.Remote)
	if err != nil || ip.IsLoopback() {
		return l, time.Time{}, netip.Addr{}, false
	}
	at, err := time.Parse(time.RFC3339, l.Time)
	if err != nil {
		return l, time.Time{}, netip.Addr{}, false
	}
	return l, at.UTC(), ip.Unmap(), true
}

const (
	seekSlack = 64 << 10
	seekSkew  = 2 * time.Minute
)

func fromWindow(f *os.File, since time.Time) (io.Reader, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	lo := seekWindow(f, fi.Size(), since)
	br := bufio.NewReaderSize(io.NewSectionReader(f, lo, fi.Size()-lo), 64<<10)
	if lo > 0 {
		if err := skipLine(br); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
	}
	return br, nil
}

type probe struct {
	off int64
	at  time.Time
}

func seekWindow(f *os.File, size int64, since time.Time) int64 {
	lo, hi := int64(0), size
	var probes []probe
	if at, ok := timeAt(f, 0, size); ok {
		probes = append(probes, probe{0, at})
	}
	for hi-lo > seekSlack {
		mid := lo + (hi-lo)/2
		at, ok := timeAt(f, mid, hi)
		if !ok {
			break
		}
		probes = append(probes, probe{mid, at})
		if at.Before(since.Add(-seekSkew)) {
			lo = mid
		} else {
			hi = mid
		}
	}
	slices.SortFunc(probes, func(a, b probe) int { return cmp.Compare(a.off, b.off) })
	for i := 1; i < len(probes); i++ {
		if probes[i].at.Add(seekSkew).Before(probes[i-1].at) {
			return 0
		}
	}
	return lo
}

func skipLine(br *bufio.Reader) error {
	for {
		_, err := br.ReadSlice('\n')
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

func timeAt(f *os.File, off, end int64) (time.Time, bool) {
	br := bufio.NewReaderSize(io.NewSectionReader(f, off, end-off), 64<<10)
	if off > 0 && skipLine(br) != nil {
		return time.Time{}, false
	}
	var at time.Time
	tries := 0
	_ = eachLine(br, func(raw []byte) error {
		if l, ok := ParseAccess(raw); ok {
			if t, err := time.Parse(time.RFC3339, l.Time); err == nil {
				at = t
				return errStop
			}
		}
		if tries++; tries >= 16 {
			return errStop
		}
		return nil
	})
	return at, !at.IsZero()
}

var errStop = errors.New("stop")

func eachLine(r io.Reader, fn func([]byte) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	long := false
	for {
		chunk, err := br.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if !full {
			chunk = bytes.TrimSuffix(chunk, []byte("\n"))
		}
		if long = long || len(buf)+len(chunk) > maxLine; full {
			if !long {
				buf = append(buf, chunk...)
			}
			continue
		}
		line := chunk
		if len(buf) > 0 {
			buf = append(buf, chunk...)
			line = buf
		}
		if !long && len(line) > 0 {
			if ferr := fn(line); ferr != nil {
				if errors.Is(ferr, errStop) {
					return nil
				}
				return ferr
			}
		}
		buf, long = buf[:0], false
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func topOf(counts map[string]int64, country func(string) string) []PreviewTop {
	out := make([]PreviewTop, 0, len(counts))
	for k, n := range counts {
		out = append(out, PreviewTop{Key: k, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > previewTop {
		out = out[:previewTop]
	}
	if country != nil {
		for i := range out {
			out[i].Country = country(out[i].Key)
		}
	}
	return out
}

func (s *Service) PreviewRule(ctx context.Context, r ShieldRule, hours int) (*RulePreview, error) {
	if s.deps.Preview == nil {
		return nil, errors.New("rule preview is not available")
	}
	list, err := s.deps.Sites.List(ctx)
	if err != nil {
		return nil, err
	}
	known := knownIDs(list)
	if r.Name == "" {
		r.Name = "preview"
	}
	if r.Action == "" {
		r.Action = ActionBlock
	}
	if err := validateRule("rule", &r, known); err != nil {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			return nil, &fielderr.Error{Field: strings.TrimPrefix(fe.Field, "rule."), Msg: fe.Msg, Err: ErrInvalid}
		}
		return nil, err
	}
	bots := LoadBots(s.deps.BotsFile)
	req := PreviewRequest{Rule: r, Hours: hours, Bots: bots.prefixes()}
	if s.trustedBots(ctx) {
		req.TrustedBots = prefixesOf(bots.Trusted)
	}
	if s.deps.Allowlist != nil {
		trusted, err := s.deps.Allowlist(ctx)
		if err != nil {
			return nil, err
		}
		req.Trusted = prefixesOf(trusted)
	}
	cfg, err := s.Config(ctx)
	if err != nil {
		return nil, err
	}
	g := NewGuard(cfg, Env{Now: s.deps.Now()})
	for _, site := range list {
		if g.active(site) && (len(r.Sites) == 0 || slices.Contains(r.Sites, site.ID)) {
			req.Sites = append(req.Sites, site.Name)
		}
	}
	if len(req.Sites) == 0 {
		return emptyPreview(hours), nil
	}
	return s.deps.Preview(ctx, req)
}

func (req PreviewRequest) skips(site string, ip netip.Addr) bool {
	return len(req.Sites) > 0 && !slices.Contains(req.Sites, site) || slices.ContainsFunc(req.Trusted, func(p netip.Prefix) bool { return p.Contains(ip) })
}

func emptyPreview(hours int) *RulePreview {
	return &RulePreview{Hours: hours, TopIPs: []PreviewTop{}, TopPaths: []PreviewTop{}, TopSites: []PreviewTop{}, Samples: []PreviewSample{}}
}

func prefixesOf(list []string) []netip.Prefix {
	var out []netip.Prefix
	for _, v := range list {
		if p, err := netip.ParsePrefix(v); err == nil {
			p = p.Masked()
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			out = append(out, p)
		} else if a, err := netip.ParseAddr(v); err == nil {
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
		}
	}
	return out
}
