package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	confKey      = "edge.conf"
	LuaHashFile  = "lua.hash"
	ConfBaseFile = "edge.conf.base"

	tagLocked    = "locked"
	tagRequired  = "required"
	tagConf      = "conf"
	tagLogBuffer = "tuning.log_buffer"
)

type mainFile struct {
	Conf string `json:"conf"`
	Base string `json:"base"`
}

type confEdit struct {
	text   string
	strict bool
	force  bool
}

type pendingEdit struct{}

func editFrom(ctx context.Context) confEdit {
	e, _ := ctx.Value(pendingEdit{}).(confEdit)
	return e
}

func strictEdit(ctx context.Context) context.Context {
	if _, ok := ctx.Value(pendingEdit{}).(confEdit); ok {
		return ctx
	}
	return context.WithValue(ctx, pendingEdit{}, confEdit{strict: true})
}

type ConflictError struct {
	Fields []string
}

func (e *ConflictError) Error() string {
	return "the configuration file was edited where these settings live: " + strings.Join(e.Fields, ", ")
}

var ErrStale = errors.New("the configuration file changed since it was loaded")

type EdgeConf struct {
	Content string           `json:"content"`
	Base    string           `json:"base" doc:"Hash of the content; send it back to refuse saving over a newer file"`
	Drift   []string         `json:"drift" doc:"Settings the file sets in a way the forms cannot show; the forms leave them alone"`
	Extra   []nginxconf.Item `json:"extra" doc:"Directives added by hand that no form describes"`
}

func (m *Manager) ensureKeys(s Settings, b Bundle) error {
	t := s.tuning()
	if t.DefaultServer != DefaultReject || b.JA4 {
		if _, _, err := m.defaultCert(); err != nil {
			return err
		}
	}
	if len(b.QUIC) > 0 && t.QUIC {
		if _, err := m.quicKey(); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) renderConf(s Settings, b Bundle) (string, error) {
	var mods []string
	for _, name := range slices.Sorted(slices.Values(s.Modules)) {
		mods = append(mods, Modules[name]...)
	}
	t := s.tuning()
	var defCert, defKey string
	if t.DefaultServer != DefaultReject {
		defCert, defKey = m.defaultCertPaths()
	}
	var fbCert, fbKey string
	if b.JA4 {
		fbCert, fbKey = m.defaultCertPaths()
	}
	quic := len(b.QUIC) > 0 && t.QUIC
	var quicKey string
	if quic {
		quicKey = m.quicKeyPath()
	}
	var conf bytes.Buffer
	err := confTmpl.Execute(&conf, map[string]any{
		"T":            t,
		"DefaultCert":  defCert,
		"DefaultKey":   defKey,
		"Paths":        m.paths,
		"Dir":          m.paths.VersionDir(),
		"LoadModules":  mods,
		"IPv6":         m.IPv6(s),
		"SNI":          b.SNI,
		"QUIC":         quic,
		"QUICKey":      quicKey,
		"QUICBPF":      quic && t.QUICBPF,
		"Resolver":     m.resolverDirective(s),
		"Balancer":     b.Balancer,
		"Discovery":    b.Discovery,
		"JA4":          b.JA4,
		"FallbackCert": fbCert,
		"FallbackKey":  fbKey,
		"CacheZones":   m.cacheZoneLines(s),
	})
	return conf.String(), err
}

func (m *Manager) mergeConf(ctx context.Context, rendered string) (mainFile, []string, error) {
	var cur mainFile
	if err := m.load(ctx, confKey, &cur); err != nil {
		return cur, nil, err
	}
	e := editFrom(ctx)
	if cur.Base == "" {
		cur = mainFile{Conf: cmpText(e.text, nginxconf.StripMarkers(rendered)), Base: rendered}
		return cur, nil, nil
	}
	if e.text != "" {
		cur.Conf = e.text
	}
	if cur.Base == rendered {
		return cur, nil, nil
	}
	cf, err := nginxconf.ParseString(cur.Conf)
	if err != nil {
		return cur, nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	bf, err := nginxconf.ParseString(cur.Base)
	if err != nil {
		slog.Warn("rebuild stored web server configuration base", "err", err)
		return mainFile{Conf: cur.Conf, Base: rendered}, nil, nil
	}
	nf, err := nginxconf.ParseString(rendered)
	if err != nil {
		return cur, nil, err
	}
	res, err := nginxconf.Patch(cf, bf, nf, e.force)
	if err != nil {
		return cur, nil, err
	}
	return mainFile{Conf: restoreCatchAllListens(res.File.String(), rendered), Base: restoreCatchAllListens(res.Base.String(), rendered)}, res.Conflicts, nil
}

func cmpText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (m *Manager) saveConf(f mainFile) Commit {
	return func(ctx context.Context, q *db.Queries) error { return saveTo(ctx, q, confKey, f) }
}

func cloneSettings(s Settings) Settings {
	var out Settings
	raw, err := json.Marshal(s)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		return s
	}
	return out
}

func (m *Manager) adopt(text string, s Settings, b Bundle) Settings {
	out, _ := nginxconf.Adopt(text, s, m.confReaders(), cloneSettings, func(c Settings) (string, error) {
		if err := c.Validate(); err != nil {
			return "", err
		}
		return m.renderConf(c, b)
	})
	return out
}

func guardConf(text, rendered string) error {
	cf, err := nginxconf.ParseString(text)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	bf, err := nginxconf.ParseString(rendered)
	if err != nil {
		return err
	}
	var bad []string
	for _, c := range nginxconf.Changes(cf, bf) {
		off := len(c.Now) > 0 && c.Now[0] == "off"
		if c.Tag == tagLocked || ((c.Tag == tagRequired || c.Tag == tagLogBuffer) && (c.Missing || off)) || c.Tag == tagLogBuffer && !sameLogTarget(c.Now, c.Was) {
			bad = append(bad, c.Text)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("%w: the panel needs these directives unchanged: %s", ErrInvalid, strings.Join(bad, "; "))
}

func sameLogTarget(now, was []string) bool {
	return len(now) >= 2 && len(was) >= 2 && now[0] == was[0] && now[1] == was[1]
}

func confHash(text string) string { return textx.SHA256Hex([]byte(text)) }

func (m *Manager) currentConf(ctx context.Context, s Settings, b Bundle) (mainFile, error) {
	rendered, err := m.renderConf(s, b)
	if err != nil {
		return mainFile{}, err
	}
	f, _, err := m.mergeConf(ctx, rendered)
	return f, err
}

func (m *Manager) Conf(ctx context.Context) (*EdgeConf, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	b, _, err := m.bundle(ctx)
	if err != nil {
		return nil, err
	}
	f, err := m.currentConf(ctx, s, b)
	if err != nil {
		return nil, err
	}
	out := &EdgeConf{Content: f.Conf, Base: confHash(f.Conf), Drift: []string{}, Extra: []nginxconf.Item{}}
	cf, err := nginxconf.ParseString(f.Conf)
	if err != nil {
		return nil, err
	}
	bf, err := nginxconf.ParseString(f.Base)
	if err != nil {
		return nil, err
	}
	for _, tag := range nginxconf.Drift(cf, bf) {
		if tag != tagRequired && tag != tagLocked {
			out.Drift = append(out.Drift, tag)
		}
	}
	if extra := nginxconf.Extra(cf, bf); extra != nil {
		out.Extra = extra
	}
	return out, nil
}

type Restored struct {
	Diff  string
	Notes []string
}

func rebaseConf(text, rendered string) (string, error) {
	cf, err := nginxconf.ParseString(text)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	nf, err := nginxconf.ParseString(rendered)
	if err != nil {
		return "", err
	}
	out, err := nginxconf.Rebase(cf, nf, func(tag string) bool { return tag == tagLocked || tag == tagRequired })
	if err != nil {
		return "", err
	}
	return out.String(), nil
}

func followTemplate(text, base, rendered string) string {
	if base == "" {
		return text
	}
	cf, err := nginxconf.ParseString(text)
	if err != nil {
		return text
	}
	bf, err := nginxconf.ParseString(base)
	if err != nil {
		return text
	}
	nf, err := nginxconf.ParseString(rendered)
	if err != nil {
		return text
	}
	res, err := nginxconf.Patch(cf, bf, nf, false)
	if err != nil {
		return text
	}
	return res.File.String()
}

func versionStubs(files map[string][]byte) (map[string]map[string]EdgeStub, bool) {
	raw, ok := files[StubsStateFile]
	if !ok {
		return nil, false
	}
	var st stubState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, false
	}
	return st.StubPages, true
}

type restorePlan struct {
	text  string
	next  Settings
	notes []string
}

func (m *Manager) planRestore(files map[string][]byte, s Settings, b Bundle, cur mainFile) (restorePlan, error) {
	var p restorePlan
	stubs, known := versionStubs(files)
	if !known {
		stubs = s.StubPages
		p.notes = append(p.notes, "this version is older than stored stub pages, so the current stub pages stay")
	}
	p.text = restoreCatchAllListens(strings.TrimRight(withoutFit(string(files[ConfFile])), "\n")+"\n", cur.Base)
	p.next = m.adopt(p.text, s, b)
	p.next.StubPages = stubs
	rendered, err := m.renderConf(p.next, b)
	if err != nil {
		return p, err
	}
	p.text = followTemplate(p.text, string(files[ConfBaseFile]), rendered)
	if guardConf(p.text, rendered) != nil {
		if p.text, err = rebaseConf(p.text, rendered); err != nil {
			return p, err
		}
		p.notes = append(p.notes, "the main configuration of this version predates the current template; lines the panel needs were taken from the template")
	}
	return p, guardConf(p.text, rendered)
}

func (m *Manager) RestoreConf(ctx context.Context, version string, meta Meta, dryRun bool) (Restored, error) {
	var out Restored
	files, err := m.versionFiles(ctx, version)
	if err != nil || len(files[ConfFile]) == 0 {
		return out, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil {
		return out, err
	}
	b, _, err := m.bundle(ctx)
	if err != nil {
		return out, err
	}
	cur, err := m.currentConf(ctx, s, b)
	if err != nil {
		return out, err
	}
	p, err := m.planRestore(files, s, b, cur)
	if err != nil {
		return out, err
	}
	if cur.Conf == p.text && reflect.DeepEqual(s.StubPages, p.next.StubPages) {
		return Restored{Notes: p.notes}, nil
	}
	ctx = context.WithValue(ctx, pendingEdit{}, confEdit{text: p.text, force: true})
	if out.Diff, err = m.changeLocked(ctx, func(s *Settings) { *s = p.next }, meta, dryRun); err != nil {
		return Restored{}, err
	}
	out.Notes = p.notes
	return out, nil
}

type adoptedSettings struct{}

func (m *Manager) AdoptVersion(ctx context.Context, version string) (context.Context, []string, error) {
	files, err := m.versionFiles(ctx, version)
	if err != nil {
		return ctx, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil || len(files[ConfFile]) == 0 {
		return ctx, nil, err
	}
	p, err := m.planAdopt(ctx, files, s)
	if errors.Is(err, ErrInvalid) {
		return ctx, nil, nil
	}
	if err != nil {
		return ctx, nil, err
	}
	v := overlayAdopted(s, p.next)
	if err := v.Validate(); err != nil {
		return ctx, []string{"the web server settings of this version are not valid (" + err.Error() + "), so sites are checked against the current ones"}, nil
	}
	return context.WithValue(ctx, adoptedSettings{}, p.next), nil, nil
}

func (m *Manager) planAdopt(ctx context.Context, files map[string][]byte, s Settings) (restorePlan, error) {
	b, _, err := m.bundle(ctx)
	if err != nil {
		return restorePlan{}, err
	}
	cur, err := m.currentConf(ctx, s, b)
	if err != nil {
		return restorePlan{}, err
	}
	return m.planRestore(files, s, b, cur)
}

func overlayAdopted(cur, a Settings) Settings {
	out := cur
	out.Modules = slices.Clone(a.Modules)
	out.Resolver = slices.Clone(a.Resolver)
	t := a.Tuning
	t.QUIC, t.QUICBPF, t.Compression = cur.Tuning.QUIC, cur.Tuning.QUICBPF, cur.Tuning.Compression
	out.Tuning = t
	return out
}

func (m *Manager) SaveAdopted(ctx context.Context, q *db.Queries) error {
	if _, ok := ctx.Value(adoptedSettings{}).(Settings); !ok {
		return nil
	}
	s, err := m.Settings(ctx)
	if err != nil {
		return err
	}
	return saveSettings(ctx, q, s)
}

func (m *Manager) SetConf(ctx context.Context, text, base string, meta Meta, dryRun, force bool) (string, error) {
	text = strings.TrimRight(text, "\n") + "\n"
	for _, issue := range CheckConfig(text, nginxconf.CtxMain) {
		if issue.Severity == "" {
			return "", fmt.Errorf("%w: line %d: %s", ErrInvalid, issue.Line, issue.Message)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil {
		return "", err
	}
	b, _, err := m.bundle(ctx)
	if err != nil {
		return "", err
	}
	cur, err := m.currentConf(ctx, s, b)
	if err != nil {
		return "", err
	}
	if base != "" && base != confHash(cur.Conf) {
		return "", ErrStale
	}
	if cur.Conf == text {
		return "", nil
	}
	next := m.adopt(text, s, b)
	rendered, err := m.renderConf(next, b)
	if err != nil {
		return "", err
	}
	if err := guardConf(text, rendered); err != nil {
		return "", err
	}
	ctx = context.WithValue(ctx, pendingEdit{}, confEdit{text: text, force: force})
	return m.changeLocked(ctx, func(s *Settings) { *s = next }, meta, dryRun)
}

func onOff(n *nginxconf.Node) (bool, bool) {
	if n == nil {
		return false, true
	}
	switch v := n.Values(); {
	case len(v) == 1 && v[0] == "on":
		return true, true
	case len(v) == 1 && v[0] == "off":
		return false, true
	}
	return false, false
}

func seconds(v string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSuffix(v, "s"))
	return n, err == nil
}

func intArg(n *nginxconf.Node) (int, bool) {
	if n == nil || len(n.Args) != 1 {
		return 0, false
	}
	v, err := strconv.Atoi(n.Args[0].Value)
	return v, err == nil
}

func httpBlock(f *nginxconf.File) []*nginxconf.Node {
	if n := nginxconf.Find(f.Nodes, "http"); n != nil {
		return n.Block
	}
	return nil
}

func eventsBlock(f *nginxconf.File) []*nginxconf.Node {
	if n := nginxconf.Find(f.Nodes, "events"); n != nil {
		return n.Block
	}
	return nil
}

func defaultServer(f *nginxconf.File, port string) *nginxconf.Node {
	for _, srv := range nginxconf.FindAll(httpBlock(f), "server") {
		for _, l := range nginxconf.FindAll(srv.Block, "listen") {
			v := l.Values()
			if len(v) > 0 && v[0] == port && slices.Contains(v, "default_server") {
				return srv
			}
		}
	}
	return nil
}

func httpsDefaultServer(f *nginxconf.File) *nginxconf.Node {
	if srv := defaultServer(f, "443"); srv != nil {
		return srv
	}
	for _, srv := range nginxconf.FindAll(httpBlock(f), "server") {
		for _, l := range nginxconf.FindAll(srv.Block, "listen") {
			if sniListen(l) && slices.Contains(l.Values(), "default_server") {
				return srv
			}
		}
	}
	return nil
}

func tuningField(tag string, read func(f *nginxconf.File, t *EdgeTuning) bool) nginxconf.Reader[Settings] {
	return nginxconf.Reader[Settings]{Tag: "tuning." + tag, Read: func(f *nginxconf.File, s *Settings) bool {
		t := s.tuning()
		if !read(f, &t) {
			return false
		}
		s.setTuning(t)
		return true
	}}
}

func (m *Manager) confReaders() []nginxconf.Reader[Settings] {
	return []nginxconf.Reader[Settings]{
		tuningField("workers", func(f *nginxconf.File, t *EdgeTuning) bool {
			n := nginxconf.Find(f.Nodes, "worker_processes")
			if n != nil && len(n.Args) == 1 && n.Args[0].Value == "auto" {
				t.Workers = 0
				return true
			}
			v, ok := intArg(n)
			t.Workers = v
			return ok
		}),
		tuningField("rlimit_nofile", func(f *nginxconf.File, t *EdgeTuning) bool {
			v, ok := intArg(nginxconf.Find(f.Nodes, "worker_rlimit_nofile"))
			t.RlimitNofile = v
			return ok
		}),
		tuningField("connections", func(f *nginxconf.File, t *EdgeTuning) bool {
			v, ok := intArg(nginxconf.Find(eventsBlock(f), "worker_connections"))
			t.Connections = v
			return ok
		}),
		tuningField("multi_accept", func(f *nginxconf.File, t *EdgeTuning) bool {
			v, ok := onOff(nginxconf.Find(eventsBlock(f), "multi_accept"))
			t.MultiAccept = v
			return ok
		}),
		tuningField("server_tokens", func(f *nginxconf.File, t *EdgeTuning) bool {
			v, ok := onOff(nginxconf.Find(httpBlock(f), "server_tokens"))
			t.ServerTokens = v
			return ok
		}),
		tuningField("log_buffer", func(f *nginxconf.File, t *EdgeTuning) bool {
			for _, n := range nginxconf.FindAll(httpBlock(f), "access_log") {
				v := n.Values()
				if len(v) == 0 || !strings.HasSuffix(v[0], "/access.log") {
					continue
				}
				switch strings.Join(v[1:], " ") {
				case "ingrest":
					t.LogBuffer = LogBufferOff
				case "ingrest buffer=32k flush=1s":
					t.LogBuffer = LogBuffer1s
				case "ingrest buffer=32k flush=5s":
					t.LogBuffer = LogBuffer5s
				case "ingrest buffer=256k flush=60s":
					t.LogBuffer = LogBuffer60s
				default:
					return false
				}
				return true
			}
			return false
		}),
		tuningField("sendfile", func(f *nginxconf.File, t *EdgeTuning) bool {
			v, ok := onOff(nginxconf.Find(httpBlock(f), "sendfile"))
			t.Sendfile = v
			return ok
		}),
		tuningField("keepalive_timeout", func(f *nginxconf.File, t *EdgeTuning) bool {
			n := nginxconf.Find(httpBlock(f), "keepalive_timeout")
			if n == nil || len(n.Args) != 1 {
				return false
			}
			v, ok := seconds(n.Args[0].Value)
			t.KeepaliveTimeout = v
			return ok
		}),
		tuningField("open_file_cache", func(f *nginxconf.File, t *EdgeTuning) bool {
			n := nginxconf.Find(httpBlock(f), "open_file_cache")
			if n == nil {
				t.OpenFileCache = 0
				return true
			}
			v := n.Values()
			if len(v) == 1 && v[0] == "off" {
				t.OpenFileCache = 0
				return true
			}
			if len(v) == 0 {
				return false
			}
			num, ok := strings.CutPrefix(v[0], "max=")
			if !ok {
				return false
			}
			c, err := strconv.Atoi(num)
			t.OpenFileCache = c
			return err == nil
		}),
		tuningField("ssl_session_cache", func(f *nginxconf.File, t *EdgeTuning) bool {
			n := nginxconf.Find(httpBlock(f), "ssl_session_cache")
			if n == nil || len(n.Args) != 1 {
				return false
			}
			num, ok := strings.CutPrefix(n.Args[0].Value, "shared:ingrest_ssl:")
			if !ok {
				return false
			}
			c, err := strconv.Atoi(strings.TrimSuffix(num, "m"))
			t.SSLSessionCache = c
			return err == nil
		}),
		tuningField("reuseport", func(f *nginxconf.File, t *EdgeTuning) bool {
			srv := defaultServer(f, "80")
			if srv == nil {
				return false
			}
			l := nginxconf.Find(srv.Block, "listen", "80")
			t.Reuseport = l != nil && slices.Contains(l.Values(), "reuseport")
			return l != nil
		}),
		tuningField("default_server", func(f *nginxconf.File, t *EdgeTuning) bool {
			plain, secure := defaultServer(f, "80"), httpsDefaultServer(f)
			if plain == nil {
				return false
			}
			loc := nginxconf.Find(plain.Block, "location", "/")
			if loc == nil {
				return false
			}
			if nginxconf.Find(loc.Block, "rewrite_by_lua_block") != nil {
				t.DefaultServer = DefaultStub
				return true
			}
			ret := nginxconf.Find(loc.Block, "return")
			if ret == nil || len(ret.Args) == 0 {
				return false
			}
			switch ret.Args[0].Value {
			case "421":
				t.DefaultServer = DefaultStub
			case "444":
				t.DefaultServer = DefaultClose
				if secure != nil && nginxconf.Find(secure.Block, "ssl_reject_handshake") != nil {
					t.DefaultServer = DefaultReject
				}
			default:
				return false
			}
			return true
		}),
		{Tag: "tuning.ipv6", Read: func(f *nginxconf.File, s *Settings) bool {
			srv := defaultServer(f, "80")
			if srv == nil {
				return false
			}
			on := nginxconf.Find(srv.Block, "listen", "[::]:80") != nil
			if on == m.IPv6(*s) {
				return true
			}
			t := s.tuning()
			t.IPv6 = IPv6Off
			if on {
				t.IPv6 = IPv6On
			}
			s.setTuning(t)
			return true
		}},
		{Tag: "modules", Read: func(f *nginxconf.File, s *Settings) bool {
			var files []string
			for _, n := range nginxconf.FindAll(f.Nodes, "load_module") {
				if v := n.Values(); len(v) == 1 {
					files = append(files, strings.TrimPrefix(v[0], "modules/"))
				}
			}
			var names []string
			for name, list := range Modules {
				if !slices.ContainsFunc(list, func(l string) bool { return !slices.Contains(files, l) }) {
					names = append(names, name)
				}
			}
			slices.Sort(names)
			if names == nil {
				names = []string{}
			}
			cur := slices.Sorted(slices.Values(s.Modules))
			if slices.Equal(cur, names) {
				return false
			}
			s.Modules = names
			return true
		}},
		{Tag: "resolver", Read: func(f *nginxconf.File, s *Settings) bool {
			n := nginxconf.Find(httpBlock(f), "resolver")
			if n == nil && len(m.resolvers(Settings{Tuning: s.Tuning}).Servers) == 0 {
				s.Resolver = nil
				return true
			}
			if n == nil {
				return false
			}
			var list []string
			for _, v := range n.Values() {
				if strings.Contains(v, "=") {
					continue
				}
				srv, err := normalizeResolver(strings.Trim(v, "[]"))
				if err != nil {
					return false
				}
				list = append(list, srv)
			}
			if slices.Equal(list, m.resolvers(Settings{Tuning: s.Tuning}).Servers) {
				list = nil
			}
			s.Resolver = list
			return true
		}},
	}
}
