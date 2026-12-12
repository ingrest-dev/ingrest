package sites

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/version"
)

type ConflictError struct {
	Site   string
	Fields []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("site %s: the configuration file was edited where these settings live: %s", e.Site, strings.Join(e.Fields, ", "))
}

type FileConflict struct {
	SiteID string
	Site   string
	Fields []string
}

var guardZoneRe = regexp.MustCompile(`(?m)^\s*limit_req\s+zone=(sh_\w+)`)

func danglingGuard(b edge.Bundle) *ConflictError {
	declared := string(b.Files[GuardFile])
	for _, name := range slices.Sorted(maps.Keys(b.Files)) {
		site, ok := strings.CutPrefix(name, "http.d/")
		if !ok {
			continue
		}
		for _, m := range guardZoneRe.FindAllStringSubmatch(string(b.Files[name]), -1) {
			if !strings.Contains(declared, "zone="+m[1]+":") {
				return &ConflictError{Site: strings.TrimSuffix(site, ".conf"), Fields: []string{"limit_req zone=" + m[1]}}
			}
		}
	}
	return nil
}

type SiteFile struct {
	Conf    string `json:"conf"`
	Base    string `json:"base"`
	Gen     string `json:"gen"`
	GenFrom string `json:"gen_from,omitempty"`
}

type fileState struct {
	SiteFile
	changed bool
}

type fileSync struct {
	gen       string
	files     map[string]SiteFile
	edits     map[string]string
	force     map[string]bool
	update    map[string]bool
	out       map[string]fileState
	conflicts map[string][]string
	errs      map[string]error
}

func generator() string { return version.Version }

func newFileSync(files map[string]SiteFile) *fileSync {
	return &fileSync{
		gen: generator(), files: files, edits: map[string]string{}, force: map[string]bool{}, update: map[string]bool{},
		out: map[string]fileState{}, conflicts: map[string][]string{}, errs: map[string]error{},
	}
}

func (s *Service) loadFiles(ctx context.Context) (map[string]SiteFile, error) {
	rows, err := s.st.Q.ListSiteFiles(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make(map[string]SiteFile, len(rows))
	for _, r := range rows {
		out[r.SiteID] = SiteFile{Conf: r.Conf, Base: r.Base, Gen: r.Gen, GenFrom: r.GenFrom}
	}
	return out, nil
}

func (fs *fileSync) save(ctx context.Context, q *db.Queries, all bool) error {
	for id, f := range fs.out {
		if !f.changed && !all {
			continue
		}
		if err := q.UpsertSiteFile(ctx, db.UpsertSiteFileParams{SiteID: id, Conf: f.Conf, Base: f.Base, Gen: f.Gen, GenFrom: f.GenFrom}); err != nil {
			return err
		}
	}
	return nil
}

func managed(s Site) bool { return s.ID != "" && !IsPanelSite(s.Name) }

func (fs *fileSync) content(s Site, rendered string) string {
	if fs == nil || !managed(s) {
		return rendered
	}
	cur, ok := fs.files[s.ID]
	if conf, edited := fs.edits[s.ID]; edited {
		if !ok {
			cur = SiteFile{Base: rendered, Gen: fs.gen}
			ok = true
		}
		cur.Conf = conf
	}
	next, conflicts, err := reconcile(cur, ok, rendered, fs.gen, fs.force[s.ID])
	if err == nil && fs.update[s.ID] && next.GenFrom != "" {
		next, conflicts, err = applyGenerator(next, fs.force[s.ID])
	}
	if err == nil {
		next.Conf = syncProtected(next.Conf)
	}
	if err == nil {
		_, err = nginxconf.ParseString(next.Conf)
	}
	if err != nil {
		fs.errs[s.ID] = fmt.Errorf("site %s: %w", s.Name, err)
		if _, perr := nginxconf.ParseString(cur.Conf); cur.Conf == "" || perr != nil {
			return nginxconf.StripMarkers(rendered)
		}
		return cur.Conf
	}
	if next.GenFrom != "" && nginxconf.Same(next.GenFrom, next.Base) {
		next.GenFrom = ""
	}
	if len(conflicts) > 0 {
		fs.conflicts[s.ID] = conflicts
	}
	stored, had := fs.files[s.ID]
	fs.out[s.ID] = fileState{SiteFile: next, changed: !had || stored != next}
	return next.Conf
}

func (fs *fileSync) idleDiff(s *Site) string {
	if s == nil || s.Enabled || !managed(*s) {
		return ""
	}
	next, ok := fs.out[s.ID]
	if !ok {
		return ""
	}
	path := "http.d/" + s.Name + ".conf"
	if s.Type == TypeStream {
		path = "stream.d/" + s.Name + ".conf"
	}
	prev := map[string][]byte{}
	if f, ok := fs.files[s.ID]; ok {
		prev[path] = []byte(f.Conf)
	}
	return edge.DiffFiles(prev, map[string][]byte{path: []byte(next.Conf)})
}

func (fs *fileSync) failed(id string) error { return fs.errs[id] }

func (fs *fileSync) unsynced(list []Site) []FileConflict {
	out := []FileConflict{}
	for _, s := range list {
		fields := fs.conflicts[s.ID]
		if fs.errs[s.ID] != nil {
			fields = append(slices.Clone(fields), "conf")
		}
		if len(fields) > 0 {
			out = append(out, FileConflict{SiteID: s.ID, Site: s.Name, Fields: slices.Compact(slices.Sorted(slices.Values(fields)))})
		}
	}
	return out
}

func (fs *fileSync) logErrors(skip string) {
	for id, err := range fs.errs {
		if id != skip {
			slog.Warn("keep site configuration file", "err", err)
		}
	}
}

func (fs *fileSync) idle(r Renderer, s Site) {
	if fs == nil || !managed(s) {
		return
	}
	if s.Type == TypeStream {
		conf, _ := r.stream(s)
		fs.content(s, conf)
		return
	}
	fs.content(s, r.http(s))
}

func reconcile(cur SiteFile, ok bool, rendered, gen string, force bool) (SiteFile, []string, error) {
	switch {
	case !ok || cur.Base == "":
		conf := cur.Conf
		if !ok || conf == "" {
			conf = nginxconf.StripMarkers(rendered)
		}
		return SiteFile{Conf: conf, Base: rendered, Gen: gen}, nil, nil
	case cur.Gen != gen:
		if !nginxconf.Same(rendered, cur.Base) {
			cur.GenFrom = cmp.Or(cur.GenFrom, cur.Base)
		}
		cur.Base = rendered
		cur.Gen = gen
		return cur, nil, nil
	case rendered == cur.Base:
		return cur, nil, nil
	}
	res, err := patchText(cur.Conf, cur.Base, rendered, force)
	if err != nil {
		return cur, nil, err
	}
	cur.Conf, cur.Base = res.File.String(), res.Base.String()
	return cur, res.Conflicts, nil
}

func applyGenerator(cur SiteFile, force bool) (SiteFile, []string, error) {
	res, err := patchText(cur.Conf, cur.GenFrom, cur.Base, force)
	if err != nil {
		return cur, nil, err
	}
	cur.Conf, cur.GenFrom = res.File.String(), ""
	return cur, res.Conflicts, nil
}

func patchText(conf, base, next string, force bool) (nginxconf.PatchResult, error) {
	paths := shellPaths(next)
	flatNext := flatten(next)
	cf, err := nginxconf.ParseString(flatten(conf))
	if err != nil {
		return nginxconf.PatchResult{}, fmt.Errorf("configuration file: %w", err)
	}
	bf, err := nginxconf.ParseString(flatten(base))
	if err != nil {
		return nginxconf.PatchResult{}, fmt.Errorf("previous render: %w", err)
	}
	nf, err := nginxconf.ParseString(flatNext)
	if err != nil {
		return nginxconf.PatchResult{}, fmt.Errorf("render: %w", err)
	}
	res, err := nginxconf.PatchHold(cf, bf, nf, force)
	if err != nil {
		return res, err
	}
	if res.File, err = nginxconf.ParseString(guardAccessPaths(res.File.String(), paths)); err != nil {
		return res, err
	}
	nb := next
	if res.Base.String() != flatNext {
		nb = guardAccessPaths(res.Base.String(), paths)
	}
	res.Base, err = nginxconf.ParseString(nb)
	return res, err
}

func drift(f SiteFile) []string {
	cf, err := nginxconf.ParseString(f.Conf)
	if err != nil {
		return []string{"conf"}
	}
	bf, err := nginxconf.ParseString(f.Base)
	if err != nil {
		return nil
	}
	return nginxconf.Drift(cf, bf)
}

func stalledKeepConn(site Site, conf string) []SiteKeepConn {
	var out []SiteKeepConn
	f, err := nginxconf.ParseString(conf)
	if err != nil {
		return out
	}
	short := map[string]string{}
	for _, u := range site.Spec.Upstreams {
		if !u.fastcgiKeepalive() {
			short[UpstreamName(site.Name, u.Name)] = u.Name
		}
	}
	nginxconf.Walk(f.Nodes, func(n *nginxconf.Node) bool {
		if n.Name != "fastcgi_keep_conn" || n.Parent == nil || !slices.Equal(n.Values(), []string{"on"}) {
			return true
		}
		if p := nginxconf.Find(n.Parent.Block, "fastcgi_pass"); p != nil && len(p.Values()) == 1 {
			if name, ok := short[p.Values()[0]]; ok {
				out = append(out, SiteKeepConn{Line: n.Line, Upstream: name})
			}
		}
		return true
	})
	return out
}

func extra(f SiteFile) []nginxconf.Item {
	out := []nginxconf.Item{}
	cf, err := nginxconf.ParseString(f.Conf)
	if err != nil {
		return out
	}
	bf, err := nginxconf.ParseString(f.Base)
	if err != nil {
		return out
	}
	return append(out, nginxconf.Extra(cf, bf)...)
}

func fieldAt(f SiteFile, line int) string {
	cf, err := nginxconf.ParseString(f.Conf)
	if err != nil {
		return ""
	}
	bf, err := nginxconf.ParseString(f.Base)
	if err != nil {
		return ""
	}
	n := cf.NodeAt(line)
	if n == nil {
		return ""
	}
	if b := nginxconf.Locate(bf, cf.Path(n)); b != nil {
		return bf.Tag(b)
	}
	return "conf"
}

var versionDirRe = regexp.MustCompile(`/versions/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/`)

func dematerialize(conf string) string {
	return versionDirRe.ReplaceAllString(conf, "/versions/@version@/")
}

type snapSite struct {
	Site
	File *SiteFile `json:"file,omitempty"`
}

func snapshotOf(list []Site, fs *fileSync) []snapSite {
	out := make([]snapSite, len(list))
	for i, s := range list {
		out[i].Site = s
		if f, ok := fs.out[s.ID]; ok {
			file := f.SiteFile
			out[i].File = &file
		}
	}
	return out
}
