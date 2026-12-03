package hints

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/accesslog"
	"github.com/ingrest-dev/ingrest/internal/analytics"
	"github.com/ingrest-dev/ingrest/internal/shield"
)

const (
	Window      = 7 * 24 * time.Hour
	maxScanned  = 4 << 30
	maxScanTime = 20 * time.Second
	maxKeys     = 5000
	bigImage    = 100 << 10
	minText     = 1 << 10
)

var (
	hashedAsset = regexp.MustCompile(`(?i)[.-][0-9a-f]{8,}\.(m?js|css|woff2?)$`)
	rollupAsset = regexp.MustCompile(`-([A-Za-z0-9_-]{8})\.(m?js|css|woff2?)$`)
	assetFile   = regexp.MustCompile(`(?i)\.(m?js|css|woff2?)$`)
	maxAge      = regexp.MustCompile(`(?i)max-age=(\d+)`)
	sMaxAge     = regexp.MustCompile(`(?i)s-maxage=(\d+)`)
	rotated     = regexp.MustCompile(`^access\.log\.(\d+)(\.gz)?$`)
)

type counts map[string]int64

func (c counts) add(key string, n int64) {
	if _, ok := c[key]; !ok && len(c) >= maxKeys {
		return
	}
	c[key] += n
}

func (c counts) top(n int) []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if c[a] != c[b] {
			if c[a] > c[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	if len(keys) > n {
		keys = keys[:n]
	}
	return keys
}

type Traffic struct {
	From, To time.Time
	Partial  bool

	Requests int64
	Browser  int64
	Proto    counts

	PlainCount, PlainBytes int64
	DiskText               counts

	HashedDisk, HashedDiskShort   int64
	HashedProxy, HashedProxyShort int64
	HashedPaths                   counts
	UnhashedDisk                  int64
	UnhashedPaths                 counts

	ImageCount, ImageBytes int64
	ImagePaths             counts

	Probes      map[string]int64
	ProbePaths  map[string]counts
	ProbeServed map[string]int64

	Proxied       int64
	ProxyLatency  []int64
	CacheHits     int64
	CacheLookups  int64
	Cacheable     counts
	CacheableTime counts
}

func newTraffic() *Traffic {
	return &Traffic{
		Proto: counts{}, DiskText: counts{}, HashedPaths: counts{}, UnhashedPaths: counts{}, ImagePaths: counts{},
		Probes: map[string]int64{}, ProbePaths: map[string]counts{}, ProbeServed: map[string]int64{},
		ProxyLatency: make([]int64, len(latencyBounds)+1), Cacheable: counts{}, CacheableTime: counts{},
	}
}

var latencyBounds = []float64{50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 10000, 30000}

func (t *Traffic) P95() float64 {
	var total int64
	for _, n := range t.ProxyLatency {
		total += n
	}
	if total == 0 {
		return 0
	}
	want := total - total*95/100
	var seen int64
	for i := len(t.ProxyLatency) - 1; i >= 0; i-- {
		seen += t.ProxyLatency[i]
		if seen >= want {
			if i == 0 {
				return 0
			}
			return latencyBounds[i-1]
		}
	}
	return 0
}

type probe struct {
	preset string
	re     *regexp.Regexp
	hidden bool
}

func (p probe) match(e shield.AccessEntry, path string) bool {
	if p.hidden {
		return e.Hidden == "1"
	}
	return p.re.MatchString(path)
}

var probes = func() []probe {
	var out []probe
	for _, p := range shield.Presets {
		for _, r := range p.Rules {
			if r.Action != shield.ActionBlock {
				continue
			}
			for _, c := range r.Conditions {
				switch {
				case c.Field == "path" && c.Op == "matches" && len(c.Values) == 1:
					out = append(out, probe{preset: p.Key, re: regexp.MustCompile(c.Values[0])})
				case c.Field == "file" && c.Op == "in":
					out = append(out, probe{preset: p.Key, hidden: true})
				}
			}
		}
	}
	return out
}()

func textType(ct string) bool {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.ToLower(strings.TrimSpace(ct))
	switch {
	case strings.HasPrefix(ct, "text/"):
		return true
	case ct == "application/javascript", ct == "application/json", ct == "application/xml", ct == "image/svg+xml",
		ct == "application/manifest+json", ct == "application/ld+json", ct == "application/rss+xml", ct == "application/xhtml+xml":
		return true
	}
	return false
}

func hashed(p string) bool {
	if hashedAsset.MatchString(p) {
		return true
	}
	m := rollupAsset.FindStringSubmatch(p)
	if m == nil {
		return false
	}
	h := m[1]
	return strings.ContainsAny(h, "0123456789") || strings.IndexFunc(h[1:], func(r rune) bool { return r >= 'A' && r <= 'Z' }) >= 0
}

func shortCache(cc string) bool {
	m := maxAge.FindStringSubmatch(cc)
	if m == nil {
		return true
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	return err != nil || n < int64(7*24*time.Hour/time.Second)
}

func uncacheable(cc string) bool {
	lc := strings.ToLower(cc)
	if strings.Contains(lc, "private") || strings.Contains(lc, "no-store") || strings.Contains(lc, "no-cache") {
		return true
	}
	m := sMaxAge.FindStringSubmatch(lc)
	if m == nil {
		m = maxAge.FindStringSubmatch(lc)
	}
	if m == nil {
		return false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	return err == nil && n == 0
}

func cacheKey(uri string) string {
	if i := strings.IndexByte(uri, '#'); i >= 0 {
		uri = uri[:i]
	}
	if len(uri) > 200 {
		uri = uri[:200]
	}
	return strings.ToValidUTF8(cmp.Or(uri, "/"), "")
}

func redirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

func path(uri string) string {
	if i := strings.IndexAny(uri, "?#"); i >= 0 {
		uri = uri[:i]
	}
	if uri == "" {
		uri = "/"
	}
	if len(uri) > 200 {
		uri = uri[:200]
	}
	return strings.ToValidUTF8(uri, "")
}

func (t *Traffic) add(e shield.AccessEntry) {
	t.Requests++
	if t.From.IsZero() || e.At.Before(t.From) {
		t.From = e.At
	}
	if e.At.After(t.To) {
		t.To = e.At
	}
	p := path(e.URI)
	browser, bot := analytics.Classify(e.UserAgent)
	if bot == "" && browser != "" {
		t.Browser++
		if !redirect(e.Status) && e.Scheme != "http" {
			t.Proto.add(e.Protocol, 1)
		}
	}
	disk := e.Upstream == "" && e.Cache == ""
	get := e.Method == http.MethodGet || e.Method == http.MethodHead
	if e.Status == 200 && textType(e.ContentType) && e.Bytes >= minText {
		if e.Encoding == "" {
			t.PlainCount++
			t.PlainBytes += e.Bytes
		} else if disk {
			t.DiskText.add(p, e.Bytes)
		}
	}
	if e.Status == 200 && get && e.ContentType != "" && disk && assetFile.MatchString(p) && !hashed(p) {
		t.UnhashedDisk++
		t.UnhashedPaths.add(p, 1)
	}
	if e.Status == 200 && get && e.ContentType != "" && hashed(p) {
		short := shortCache(e.CacheControl)
		if disk {
			t.HashedDisk++
			if short {
				t.HashedDiskShort++
			}
		} else {
			t.HashedProxy++
			if short {
				t.HashedProxyShort++
			}
		}
		if short {
			t.HashedPaths.add(p, 1)
		}
	}
	if e.Status == 200 && e.Bytes > bigImage {
		ct := strings.ToLower(e.ContentType)
		if strings.HasPrefix(ct, "image/png") || strings.HasPrefix(ct, "image/jpeg") {
			t.ImageCount++
			t.ImageBytes += e.Bytes
			t.ImagePaths.add(p, e.Bytes)
		}
	}
	if served := e.Status >= 200 && e.Status < 300 || e.Status == 304; served || e.Status == 404 {
		for _, pr := range probes {
			if !pr.match(e, p) {
				continue
			}
			if served {
				t.ProbeServed[pr.preset]++
				continue
			}
			t.Probes[pr.preset]++
			if t.ProbePaths[pr.preset] == nil {
				t.ProbePaths[pr.preset] = counts{}
			}
			t.ProbePaths[pr.preset].add(p, 1)
			break
		}
	}
	if disk {
		return
	}
	t.Proxied++
	ms, timed := accesslog.UpstreamMS(e.UpstreamTime)
	if timed && !longLived(e) {
		i := len(latencyBounds)
		for j, b := range latencyBounds {
			if ms <= b {
				i = j
				break
			}
		}
		t.ProxyLatency[i]++
	}
	switch strings.ToUpper(e.Cache) {
	case "HIT", "STALE", "UPDATING", "REVALIDATED":
		t.CacheHits++
		t.CacheLookups++
	case "MISS", "EXPIRED", "BYPASS":
		t.CacheLookups++
	case "":
		if e.Status == 200 && get && timed && !uncacheable(e.CacheControl) {
			k := cacheKey(e.URI)
			t.Cacheable.add(k, 1)
			t.CacheableTime.add(k, int64(ms))
		}
	}
}

func longLived(e shield.AccessEntry) bool {
	ct := strings.ToLower(e.ContentType)
	return e.Status == http.StatusSwitchingProtocols || strings.HasPrefix(ct, "text/event-stream")
}

type logFile struct {
	path string
	gz   bool
	n    int
}

func logFiles(dir string) ([]logFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []logFile{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if e.Name() == "access.log" {
			out = append(out, logFile{path: filepath.Join(dir, e.Name())})
			continue
		}
		m := rotated.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if m[2] == "" && slices.ContainsFunc(entries, func(o os.DirEntry) bool { return o.Name() == e.Name()+".gz" }) {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		out = append(out, logFile{path: filepath.Join(dir, e.Name()), gz: m[2] != "", n: n})
	}
	slices.SortFunc(out, func(a, b logFile) int { return a.n - b.n })
	return out, nil
}

type scanner struct {
	dir   string
	now   func() time.Time
	limit int64
	took  time.Duration
}

func (s scanner) scan(parent context.Context, site string) (*Traffic, error) {
	files, err := logFiles(s.dir)
	if err != nil {
		return nil, err
	}
	now := s.now()
	since := now.Add(-Window)
	ctx, cancel := context.WithTimeout(parent, cmpDur(s.took, maxScanTime))
	defer cancel()
	t := newTraffic()
	needle := []byte(`"site":"` + site + `"`)
	budget := cmpInt(s.limit, maxScanned)
	for _, f := range files {
		st, err := os.Stat(f.path)
		if err != nil {
			continue
		}
		if st.ModTime().Before(since) {
			break
		}
		from, start := t.From, int64(0)
		if !f.gz && st.Size() > budget {
			start = st.Size() - budget
		}
		read, err := s.file(ctx, f, needle, since, t, budget, start)
		budget -= read
		if err != nil || budget <= 0 {
			t.Partial = true
			if start == 0 && !from.IsZero() {
				t.From = from
			}
			break
		}
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if t.To.IsZero() {
		t.To = now
	}
	if t.From.IsZero() {
		t.From = now
	}
	return t, nil
}

func cmpDur(a, b time.Duration) time.Duration {
	if a > 0 {
		return a
	}
	return b
}

func cmpInt(a, b int64) int64 {
	if a > 0 {
		return a
	}
	return b
}

func (s scanner) file(ctx context.Context, f logFile, needle []byte, since time.Time, t *Traffic, budget, start int64) (int64, error) {
	fh, err := os.Open(f.path)
	if err != nil {
		return 0, nil
	}
	defer fh.Close()
	if start > 0 {
		if _, err := fh.Seek(start, io.SeekStart); err != nil {
			return 0, nil
		}
	}
	var r io.Reader = fh
	if f.gz {
		zr, err := gzip.NewReader(fh)
		if err != nil {
			return 0, nil
		}
		defer func() { _ = zr.Close() }()
		r = zr
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var read int64
	lines := 0
	for sc.Scan() {
		line := sc.Bytes()
		read += int64(len(line)) + 1
		if read > budget {
			return read, nil
		}
		if start > 0 && read == int64(len(line))+1 {
			continue
		}
		lines++
		if lines%50000 == 0 && ctx.Err() != nil {
			return read, ctx.Err()
		}
		if !bytes.Contains(line, needle) {
			continue
		}
		e, ok := shield.ParseAccess(line)
		if !ok {
			continue
		}
		ip, err := netip.ParseAddr(e.Remote)
		if err != nil || ip.IsLoopback() {
			continue
		}
		at, err := time.Parse(time.RFC3339, e.Time)
		if err != nil || at.Before(since) {
			continue
		}
		e.At, e.IP = at, ip
		t.add(e)
	}
	return read, sc.Err()
}

func (c counts) keep(n int) counts {
	if len(c) <= n {
		return c
	}
	out := counts{}
	for _, k := range c.top(n) {
		out[k] = c[k]
	}
	return out
}

func (t *Traffic) compact() {
	t.DiskText = t.DiskText.keep(200)
	t.HashedPaths = t.HashedPaths.keep(20)
	t.UnhashedPaths = t.UnhashedPaths.keep(20)
	t.ImagePaths = t.ImagePaths.keep(20)
	for k, v := range t.ProbePaths {
		t.ProbePaths[k] = v.keep(20)
	}
	t.Cacheable = t.Cacheable.keep(200)
	time := counts{}
	for k := range t.Cacheable {
		time[k] = t.CacheableTime[k]
	}
	t.CacheableTime = time
}
