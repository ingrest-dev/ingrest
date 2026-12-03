package sites

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

type LivePeer struct {
	Server       string           `json:"server"`
	State        string           `json:"state" doc:"up, down, unavailable, recovering, checking, busy or unhealthy"`
	Backup       bool             `json:"backup"`
	Weight       int              `json:"weight"`
	Requests     int64            `json:"requests"`
	Active       int64            `json:"active"`
	Responses    map[string]int64 `json:"responses"`
	Fails        int64            `json:"fails"`
	Unavailable  int64            `json:"unavailable"`
	Downtime     int64            `json:"downtime" doc:"Milliseconds"`
	ResponseTime int64            `json:"response_time,omitempty" doc:"Average response time in milliseconds"`
	Sent         int64            `json:"sent"`
	Received     int64            `json:"received"`
}

type LiveUpstream struct {
	Name  string     `json:"name"`
	Peers []LivePeer `json:"peers"`
}

type LiveCache struct {
	Zone     string `json:"zone,omitempty" doc:"Shared zone; size and limit then cover every site in it"`
	Size     int64  `json:"size" doc:"Bytes on disk"`
	MaxSize  int64  `json:"max_size,omitempty"`
	Hit      int64  `json:"hit"`
	Miss     int64  `json:"miss"`
	Expired  int64  `json:"expired"`
	Stale    int64  `json:"stale"`
	Updating int64  `json:"updating"`
	Bypass   int64  `json:"bypass"`
}

type SiteLive struct {
	Upstreams []LiveUpstream `json:"upstreams"`
	Cache     *LiveCache     `json:"cache,omitempty"`
	Error     string         `json:"error,omitempty"`
}

func (s *Service) Live(ctx context.Context, id string) (*SiteLive, error) {
	site, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &SiteLive{Upstreams: []LiveUpstream{}}
	if !site.Enabled {
		return out, nil
	}
	stream := site.Type == TypeStream
	st, err := s.edge.Stats(ctx, stream)
	if err != nil {
		out.Error = err.Error()
		st = &edge.Stats{}
	}
	disc, err := s.edge.Discovered()
	if err != nil && out.Error == "" {
		out.Error = err.Error()
	}
	found := disc.HTTP
	if stream {
		found = disc.Stream
	}
	for _, u := range site.Spec.Upstreams {
		name := UpstreamName(site.Name, u.Name)
		out.Upstreams = append(out.Upstreams, LiveUpstream{Name: u.Name, Peers: livePeers(u, found[name], st.Peers[name])})
	}
	if sc := site.Spec.Cache; sc != nil {
		c := st.Cache[site.Name]
		max := cmp.Or(sc.Size, "1g")
		if sc.Zone != "" {
			max = ""
			if settings, err := s.edge.Settings(ctx); err == nil {
				for _, z := range settings.CacheZones {
					if z.Name == sc.Zone {
						max = z.Defaults().MaxSize
					}
				}
			}
		}
		out.Cache = &LiveCache{
			Zone: sc.Zone, Size: fsutil.DirSize(Renderer{Paths: s.edge.Paths()}.siteCacheDir(*site)), MaxSize: parseSize(max),
			Hit: c["hit"], Miss: c["miss"], Expired: c["expired"], Stale: c["stale"], Updating: c["updating"], Bypass: c["bypass"],
		}
	}
	return out, nil
}

func livePeers(u Upstream, discovered []string, counters map[string]map[string]int64) []LivePeer {
	peers := map[string]*LivePeer{}
	add := func(addr string, weight int, backup bool) {
		if _, ok := peers[addr]; !ok {
			peers[addr] = &LivePeer{Server: addr, State: "up", Weight: max(weight, 1), Backup: backup, Responses: map[string]int64{}}
		}
	}
	var named []Server
	for _, srv := range u.Servers {
		if Dynamic(srv.Address) {
			named = append(named, srv)
			continue
		}
		add(luaAddr(srv.Address), srv.Weight, srv.Backup)
	}
	for _, addr := range discovered {
		add(addr, 1, false)
	}
	if !u.Discovery {
		for addr := range counters {
			add(addr, 1, false)
		}
	}
	if len(counters) == 0 {
		for _, srv := range named {
			add(srv.Address, srv.Weight, srv.Backup)
		}
	}
	out := make([]LivePeer, 0, len(peers))
	for addr, p := range peers {
		c := counters[addr]
		p.Requests, p.Active, p.Fails, p.Sent, p.Received = c["req"], max(c["active"], 0), c["fails"], c["sent"], c["recv"]
		if c["rtn"] > 0 {
			p.ResponseTime = c["rt"] / c["rtn"]
		}
		for _, k := range []string{"1xx", "2xx", "3xx", "4xx", "5xx"} {
			if c[k] > 0 {
				p.Responses[k] = c[k]
			}
		}
		switch {
		case c["unhealthy"] > 0:
			p.State = "unhealthy"
		case c["down"] > 0:
			p.State = "unavailable"
		}
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b LivePeer) int { return strings.Compare(a.Server, b.Server) })
	return out
}

func parseSize(s string) int64 {
	s = strings.ToLower(s)
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "k"):
		mult = 1 << 10
	case strings.HasSuffix(s, "m"):
		mult = 1 << 20
	case strings.HasSuffix(s, "g"):
		mult = 1 << 30
	}
	n, _ := strconv.ParseInt(strings.TrimRight(s, "kmg"), 10, 64)
	return n * mult
}

func cacheFile(key string) string {
	sum := md5.Sum([]byte(key))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(h[31:], h[29:31], h)
}

func (s *Service) PurgeCache(ctx context.Context, id string, urls []string) (int, error) {
	site, err := s.Get(ctx, id)
	if err != nil {
		return 0, err
	}
	r := Renderer{Paths: s.edge.Paths()}
	dirs := r.cacheDirs(*site)
	if len(dirs) == 0 {
		return 0, invalid("spec.cache", "the site has no cache")
	}
	var keys []string
	for i, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return 0, invalid(fmt.Sprintf("urls[%d]", i), "must be an absolute http(s) URL")
		}
		host := strings.ToLower(u.Hostname())
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		for _, scheme := range []string{"http", "https"} {
			keys = append(keys, scheme+host+u.RequestURI())
		}
	}
	if len(urls) == 0 {
		if c := site.Spec.Cache; c != nil && c.Zone != "" {
			return 0, invalid("urls", "the site uses the shared zone %s; purge it by URL so other sites keep their entries", c.Zone)
		}
		if !slices.Contains(dirs, r.CacheDir(site.Name)) {
			return 0, invalid("urls", "the site routes use shared zones; purge them by URL so other sites keep their entries")
		}
		return purgeDir(r.CacheDir(site.Name), nil)
	}
	n := 0
	for _, dir := range dirs {
		m, err := purgeDir(dir, keys)
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func purgeDir(dir string, keys []string) (int, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	if keys == nil {
		var files []string
		err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		n := 0
		for _, f := range files {
			if err := root.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return n, err
			}
			n++
		}
		return n, nil
	}
	n := 0
	for _, key := range keys {
		err := root.Remove(cacheFile(key))
		switch {
		case err == nil:
			n++
		case !errors.Is(err, fs.ErrNotExist):
			return n, err
		}
	}
	return n, nil
}
