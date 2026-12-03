package edge

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var (
	imageMimeInclude = regexp.MustCompile(`(?m)^([ \t]*)include[ \t]+/usr/local/[^\s;]+/conf/mime\.types;`)
	streamGeoIPLoad  = regexp.MustCompile(`(?m)^load_module[ \t]+modules/ngx_stream_geoip2_module\.so;\n`)
)

var legacyPatterns = []string{"%include /usr/local/%mime.types;%", "%ngx_stream_geoip2_module.so;%"}

func (m *Manager) upgradeText(s string) string {
	s = imageMimeInclude.ReplaceAllString(s, "${1}include "+m.paths.MimeTypes()+";")
	return streamGeoIPLoad.ReplaceAllString(s, "")
}

func (m *Manager) UpgradeStored(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.upgradeMain(ctx); err != nil {
		return err
	}
	if err := m.upgradeVersions(ctx); err != nil {
		return err
	}
	return m.upgradeVersionDirs()
}

func (m *Manager) upgradeMain(ctx context.Context) error {
	var cur mainFile
	if err := m.load(ctx, confKey, &cur); err != nil {
		return err
	}
	next := mainFile{Conf: m.upgradeText(cur.Conf), Base: m.upgradeText(cur.Base)}
	next.Conf = restoreCatchAllListens(next.Conf, next.Base)
	if next == cur {
		return nil
	}
	return m.save(ctx, confKey, next)
}

func (m *Manager) upgradeVersions(ctx context.Context) error {
	seen := map[string]bool{}
	var rows []db.ListLegacyConfigVersionsRow
	for _, pattern := range legacyPatterns {
		found, err := m.st.Q.ListLegacyConfigVersions(ctx, db.ListLegacyConfigVersionsParams{NodeID: store.LocalNode, Pattern: pattern})
		if err != nil {
			return err
		}
		for _, row := range found {
			if !seen[row.ID] {
				seen[row.ID] = true
				rows = append(rows, row)
			}
		}
	}
	for _, row := range rows {
		files, err := decodeFiles(row.Files)
		if err != nil {
			return err
		}
		conf, ok := files[ConfFile]
		if !ok {
			continue
		}
		next := m.upgradeText(string(conf))
		if next == string(conf) {
			continue
		}
		files[ConfFile] = []byte(next)
		fj, err := encodeFiles(files)
		if err != nil {
			return err
		}
		if err := m.st.Q.SetConfigVersionFiles(ctx, db.SetConfigVersionFilesParams{ID: row.ID, Files: fj, Hash: hashFiles(files)}); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) upgradeVersionDirs() error {
	paths, err := filepath.Glob(filepath.Join(m.paths.Conf, versionsDir, "*", ConfFile))
	if err != nil || len(paths) == 0 {
		return err
	}
	if err := writeIfChanged(m.paths.MimeTypes(), mimeTypes); err != nil {
		return err
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if next := m.upgradeText(string(data)); next != string(data) {
			if err := writeIfChanged(p, next); err != nil {
				return err
			}
		}
	}
	return nil
}

func restoreCatchAllListens(text, ref string) string {
	rf, err := nginxconf.ParseString(ref)
	if err != nil {
		return text
	}
	want := httpsCatchAll(rf, false)
	if len(want) != 1 {
		return text
	}
	var lines []string
	for _, l := range tcpListens(want[0]) {
		lines = append(lines, rf.NodeText(l))
	}
	unix := sniListen(tcpListens(want[0])[0])
	for range 16 {
		cf, err := nginxconf.ParseString(text)
		if err != nil {
			return text
		}
		lost := httpsCatchAll(cf, true)
		if len(lost) != 1 {
			return text
		}
		tcp := tcpListens(lost[0])
		wrong := slices.IndexFunc(tcp, func(l *nginxconf.Node) bool { return sniListen(l) != unix })
		var out *nginxconf.File
		switch {
		case len(tcp) == 0:
			out, err = cf.Insert(lost[0], nil, strings.Join(lines, "\n"))
		case wrong < 0:
			return text
		default:
			out, err = cf.Delete(tcp[wrong])
		}
		if err != nil {
			return text
		}
		text = out.String()
	}
	return text
}

func httpsCatchAll(f *nginxconf.File, bare bool) []*nginxconf.Node {
	var out []*nginxconf.Node
	for _, srv := range nginxconf.FindAll(httpBlock(f), "server") {
		if nginxconf.Find(srv.Block, "server_name", "_") == nil {
			continue
		}
		tcp := tcpListens(srv)
		if len(tcp) == 0 && bare || len(tcp) > 0 && !slices.ContainsFunc(tcp, func(l *nginxconf.Node) bool { return !httpsListen(l) }) {
			out = append(out, srv)
		}
	}
	return out
}

func tcpListens(srv *nginxconf.Node) []*nginxconf.Node {
	return slices.DeleteFunc(nginxconf.FindAll(srv.Block, "listen"), func(l *nginxconf.Node) bool { return slices.Contains(l.Values(), "quic") })
}

func httpsListen(l *nginxconf.Node) bool {
	v := l.Values()
	return len(v) > 0 && (v[0] == "443" || strings.HasSuffix(v[0], ":443") || sniListen(l))
}

func sniListen(l *nginxconf.Node) bool {
	v := l.Values()
	return len(v) > 0 && strings.HasPrefix(v[0], "unix:") && strings.HasSuffix(v[0], "/https.sock")
}
