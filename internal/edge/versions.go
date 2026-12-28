package edge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	versionsDir    = "versions"
	currentLink    = "current"
	versionToken   = "@version@"
	keepVersions   = 10
	keepRecords    = 200
	StatusApplied  = "applied"
	StatusRollback = "rolled_back"
)

var (
	ErrActivation = errors.New("new configuration failed after reload and was rolled back")
	ErrQUICOff    = fmt.Errorf("%w: HTTP/3 is off in the web server settings; turn QUIC on there first", ErrInvalid)

	errLocation = regexp.MustCompile(`in (\S+):(\d+)`)
)

type Bundle struct {
	Files     map[string][]byte
	SNI       bool
	QUIC      []string
	HTTP3     []string
	Balancer  bool
	Discovery bool
	JA4       bool
	Hosts     []string
	Reads     []SiteRead
	Commit    Commit `json:"-"`
}

type Commit func(ctx context.Context, q *db.Queries) error

const (
	UpstreamsLua = "lua/ingrest/upstreams.lua"
	KnownLua     = "lua/ingrest/known.lua"
)

type Source func(ctx context.Context) (Bundle, []byte, error)

type Meta struct {
	Actor    string
	Message  string
	Snapshot []byte
	Force    bool
}

type Applied struct {
	ID      string
	Changed bool
	Diff    string
}

type TestError struct {
	Output string
	File   string
	Line   int
}

func (e *TestError) Error() string { return "configuration test failed: " + e.Output }

func (m *Manager) SetSource(src Source) { m.source = src }

type previewSource struct{}

func WithPreview(ctx context.Context, src Source) context.Context {
	return context.WithValue(ctx, previewSource{}, src)
}

func inPreview(ctx context.Context) bool {
	_, ok := ctx.Value(previewSource{}).(Source)
	return ok
}

func (m *Manager) bundle(ctx context.Context) (Bundle, []byte, error) {
	if src, ok := ctx.Value(previewSource{}).(Source); ok {
		return src(ctx)
	}
	if m.source == nil {
		return Bundle{}, []byte("[]"), nil
	}
	return m.source(ctx)
}

func (p Paths) VersionDir() string { return filepath.Join(p.Conf, versionsDir, versionToken) }

func (m *Manager) versionPath(id string) string {
	return filepath.Join(m.paths.Conf, versionsDir, id)
}

func (m *Manager) currentVersion() string {
	target, err := os.Readlink(filepath.Join(m.paths.Conf, currentLink))
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

func (m *Manager) render(ctx context.Context, s Settings, b Bundle) (map[string][]byte, mainFile, error) {
	rendered, err := m.renderConf(s, b)
	if err != nil {
		return nil, mainFile{}, err
	}
	main, conflicts, err := m.mergeConf(ctx, rendered)
	if err != nil {
		return nil, main, err
	}
	if e := editFrom(ctx); e.strict && !e.force && len(conflicts) > 0 {
		return nil, main, &ConflictError{Fields: conflicts}
	}
	stubs, err := renderStubs(s)
	if err != nil {
		return nil, main, err
	}
	files := map[string][]byte{ConfFile: []byte(main.Conf), ConfBaseFile: []byte(main.Base), LuaHashFile: []byte(luaHash)}
	for name, data := range stubs {
		files[name] = data
	}
	for name, data := range b.Files {
		clean := filepath.Clean(name)
		if _, ok := files[clean]; ok || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
			return nil, main, fmt.Errorf("invalid bundle file %q", name)
		}
		files[clean] = data
	}
	if _, ok := files["sni.map"]; b.SNI && !ok {
		files["sni.map"] = []byte{}
	}
	if _, ok := files[UpstreamsLua]; !ok {
		files[UpstreamsLua] = []byte("return {}\n")
	}
	if _, ok := files[KnownLua]; !ok {
		files[KnownLua] = []byte("return { http = {}, stream = {}, sites = {} }\n")
	}
	m.fitNames(files)
	return files, main, nil
}

func hashFiles(files map[string][]byte) string {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(files[name]))
		h.Write(files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func decodeFiles(raw string) (map[string][]byte, error) {
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(m))
	for k, v := range m {
		files[k] = []byte(v)
	}
	return files, nil
}

func encodeFiles(files map[string][]byte) (string, error) {
	m := make(map[string]string, len(files))
	for k, v := range files {
		m[k] = string(v)
	}
	b, err := json.Marshal(m)
	return string(b), err
}

func DiffFiles(prev, next map[string][]byte) string {
	names := map[string]bool{}
	for n := range prev {
		names[n] = true
	}
	for n := range next {
		names[n] = true
	}
	var out strings.Builder
	for _, n := range slices.Sorted(func(yield func(string) bool) {
		for k := range names {
			if !yield(k) {
				return
			}
		}
	}) {
		a, b := Redact(n, prev[n]), Redact(n, next[n])
		if bytes.Equal(prev[n], next[n]) || n == StubsStateFile || n == ConfBaseFile {
			continue
		}
		from, to := "a/"+n, "b/"+n
		if prev[n] == nil {
			from = "/dev/null"
		}
		if next[n] == nil {
			to = "/dev/null"
		}
		text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
			A: difflib.SplitLines(string(a)), B: difflib.SplitLines(string(b)), FromFile: from, ToFile: to, Context: 3,
		})
		out.WriteString(text)
	}
	return out.String()
}

func (m *Manager) materialize(id string, files map[string][]byte) error {
	root := filepath.Join(m.paths.Conf, versionsDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return err
	}
	dirs := map[string]bool{tmp: true}
	for name, data := range files {
		path := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			os.RemoveAll(tmp)
			return err
		}
		for d := filepath.Dir(path); d != tmp && !dirs[d]; d = filepath.Dir(d) {
			dirs[d] = true
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err == nil {
			err = fsutil.WriteSynced(f, diskFile(id, name, data), 0o600)
		}
		if err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	if err := shareAuth(tmp, files, m.worker().gid); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	for d := range dirs {
		if err := fsutil.SyncDir(d); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, m.versionPath(id)); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return fsutil.SyncDir(root)
}

func (m *Manager) activate(id string) error {
	link := filepath.Join(m.paths.Conf, currentLink)
	tmp := link + ".tmp"
	os.Remove(tmp)
	if err := os.Symlink(filepath.Join(versionsDir, id), tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		return err
	}
	return fsutil.SyncDir(m.paths.Conf)
}

func (m *Manager) prune(ctx context.Context, keep string) {
	if err := m.st.Q.PruneConfigVersions(context.WithoutCancel(ctx), db.PruneConfigVersionsParams{NodeID: store.LocalNode, Current: keep, Keep: keepRecords}); err != nil {
		slog.Warn("prune config history", "err", err)
	}
	entries, err := os.ReadDir(filepath.Join(m.paths.Conf, versionsDir))
	if err != nil {
		return
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
		if strings.HasPrefix(e.Name(), ".staging-") {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > stagingStale {
				os.RemoveAll(filepath.Join(m.paths.Conf, versionsDir, e.Name()))
			}
		}
	}
	slices.Sort(ids)
	for i := 0; i < len(ids)-keepVersions; i++ {
		if ids[i] != keep {
			os.RemoveAll(m.versionPath(ids[i]))
		}
	}
}

func (m *Manager) versionFiles(ctx context.Context, id string) (map[string][]byte, error) {
	if id == "" {
		return nil, nil
	}
	row, err := m.st.Q.GetConfigVersion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeFiles(row.Files)
}

func (m *Manager) record(ctx context.Context, q *db.Queries, id, status string, meta Meta, files map[string][]byte, diff string) error {
	fj, err := encodeFiles(files)
	if err != nil {
		return err
	}
	snapshot := meta.Snapshot
	if snapshot == nil {
		snapshot = []byte("null")
	}
	return q.InsertConfigVersion(ctx, db.InsertConfigVersionParams{
		ID: id, NodeID: store.LocalNode, CreatedAt: store.Now(), Actor: meta.Actor, Message: meta.Message,
		Status: status, Hash: hashFiles(files), Diff: diff, Files: fj, Snapshot: string(snapshot),
	})
}

func (m *Manager) testVersion(ctx context.Context, rt engine.Runtime, image, id string) error {
	cmd := []string{"nginx", "-t", "-q", "-e", "stderr", "-c", filepath.Join(m.versionPath(id), ConfFile)}
	code, out, err := m.execTest(ctx, rt, image, cmd)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("config test: %w", err)
	}
	if err != nil {
		spec := m.testSpec(image)
		spec.HostNetwork = true
		spec.Cmd = cmd
		rctx, cancel := context.WithTimeout(ctx, runTestWait)
		defer cancel()
		if code, out, err = rt.RunOnce(rctx, spec); err != nil {
			return fmt.Errorf("config test: %w", err)
		}
	}
	if code == 0 {
		return nil
	}
	return m.testError(id, string(bytes.TrimSpace(out)))
}

func (m *Manager) execTest(ctx context.Context, rt engine.Runtime, image string, cmd []string) (int, []byte, error) {
	ex, ok := rt.(engine.Execer)
	if !ok {
		return 0, nil, errors.ErrUnsupported
	}
	cur, err := rt.Container(ctx, ContainerName)
	if err != nil {
		return 0, nil, err
	}
	spec, err := m.liveSpec(ctx, image)
	if err != nil {
		return 0, nil, err
	}
	if cur == nil || !cur.Running || cur.Image != image || cur.Labels[LabelSpec] != spec.Labels[LabelSpec] {
		return 0, nil, errors.ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, execTestWait)
	defer cancel()
	return ex.Exec(ctx, cur.ID, cmd)
}

const (
	stagingStale = time.Hour
	execTestWait = time.Minute
	runTestWait  = 3 * time.Minute
)

func emergLines(output string) string {
	var lines []string
	for l := range strings.SplitSeq(output, "\n") {
		_, msg, ok := strings.Cut(l, "[emerg] ")
		if !ok {
			continue
		}
		if _, rest, ok := strings.Cut(msg, ": "); ok && strings.Contains(msg[:strings.Index(msg, ": ")], "#") {
			msg = rest
		}
		if !slices.Contains(lines, msg) {
			lines = append(lines, msg)
		}
	}
	if len(lines) == 0 {
		return output
	}
	return strings.Join(lines, "\n")
}

func (m *Manager) testError(id, output string) *TestError {
	output = errLocation.ReplaceAllStringFunc(output, func(s string) string {
		match := errLocation.FindStringSubmatch(s)
		if !strings.HasPrefix(match[1], m.versionPath(id)+"/") {
			return s
		}
		n, _ := strconv.Atoi(match[2])
		return "in " + match[1] + ":" + strconv.Itoa(sourceLine(match[1], n))
	})
	te := &TestError{Output: emergLines(strings.ReplaceAll(output, m.versionPath(id)+"/", ""))}
	for _, match := range errLocation.FindAllStringSubmatch(output, -1) {
		rel, err := filepath.Rel(m.versionPath(id), match[1])
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		te.File = rel
		te.Line, _ = strconv.Atoi(match[2])
		break
	}
	return te
}

func (m *Manager) probe(ctx context.Context, hosts []string) error {
	c := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, h := range hosts {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://127.0.0.1/", nil)
		if err != nil {
			return err
		}
		req.Host = h
		res, err := c.Do(req)
		if err != nil {
			return fmt.Errorf("probe %s: %w", h, err)
		}
		res.Body.Close()
	}
	return nil
}

func (m *Manager) applyUnchanged(ctx context.Context, sg *staged, rt engine.Runtime, cur *engine.ContainerState, meta Meta, commit Commit, armorChanged bool, undoArmor func() error) (*Applied, error) {
	if meta.Snapshot != nil {
		commit = chainCommit(commit, func(ctx context.Context, q *db.Queries) error {
			return q.SetConfigVersionSnapshot(ctx, db.SetConfigVersionSnapshotParams{Snapshot: string(meta.Snapshot), ID: sg.id})
		})
	}
	if err := m.st.Tx(ctx, func(q *db.Queries) error { return commit(ctx, q) }); err != nil {
		return nil, errors.Join(err, undoArmor())
	}
	if cur != nil && (meta.Force || armorChanged || m.staleLoaded(ctx, sg.id)) {
		if err := m.reload(ctx, rt, cur.ID); err != nil {
			return nil, err
		}
	}
	return &Applied{ID: sg.id}, nil
}

func (m *Manager) running(ctx context.Context) (*State, engine.Runtime, *engine.ContainerState, error) {
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return st, nil, nil, err
	}
	rt, err := m.runtimes.Runtime(ctx, st.Runtime)
	if err != nil {
		return st, nil, nil, err
	}
	cur, err := rt.Container(ctx, ContainerName)
	if err != nil {
		return st, rt, nil, err
	}
	if cur != nil && !cur.Running {
		cur = nil
	}
	return st, rt, cur, nil
}

type staged struct {
	id        string
	prev      string
	files     map[string][]byte
	prevFiles map[string][]byte
	main      mainFile
	changed   bool
}

func (sg *staged) diff() string { return DiffFiles(sg.prevFiles, sg.files) }

func (sg *staged) undo(m *Manager) func() error {
	return func() error {
		if sg.changed && sg.prev != "" {
			return m.activate(sg.prev)
		}
		return nil
	}
}

func (m *Manager) discard(sg *staged) {
	if sg.changed {
		os.RemoveAll(m.versionPath(sg.id))
	}
}

func (m *Manager) stage(ctx context.Context, s Settings, b Bundle, rt engine.Runtime, image string, testUnchanged bool) (*staged, error) {
	if err := m.prepare(); err != nil {
		return nil, err
	}
	if err := m.ensureKeys(s, b); err != nil {
		return nil, err
	}
	files, main, err := m.render(ctx, s, b)
	if err != nil {
		return nil, err
	}
	sg := &staged{prev: m.currentVersion(), files: files, main: main}
	if sg.prevFiles, err = m.versionFiles(ctx, sg.prev); err != nil {
		return nil, err
	}
	_, statErr := os.Stat(filepath.Join(m.versionPath(sg.prev), ConfFile))
	if sg.prevFiles != nil && statErr == nil && hashFiles(sg.prevFiles) == hashFiles(files) && m.intact(sg.prev, sg.prevFiles) {
		sg.id = sg.prev
		if testUnchanged && rt != nil {
			return sg, m.testVersion(ctx, rt, image, sg.id)
		}
		return sg, nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	sg.id, sg.changed = id.String(), true
	if err := m.materialize(sg.id, files); err != nil {
		return nil, err
	}
	if rt != nil {
		if err := m.testVersion(ctx, rt, image, sg.id); err != nil {
			m.discard(sg)
			return nil, err
		}
	}
	return sg, nil
}

func (m *Manager) Apply(ctx context.Context, b Bundle, meta Meta, commit Commit) (*Applied, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.apply(ctx, b, meta, commit)
}

func (m *Manager) apply(ctx context.Context, b Bundle, meta Meta, commit Commit) (*Applied, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return m.applySettings(ctx, s, b, meta, commit)
}

func (m *Manager) applySettings(ctx context.Context, s Settings, b Bundle, meta Meta, commit Commit) (*Applied, error) {
	if err := quicFits(s, b); err != nil {
		return nil, err
	}
	commit = chainCommit(commit, b.Commit)
	st, rt, cur, err := m.running(ctx)
	if err != nil {
		return nil, err
	}
	image := ""
	if st != nil {
		image = st.Image
	}
	sg, err := m.stage(ctx, s, b, rt, image, false)
	if err != nil {
		return nil, err
	}
	commit = chainCommit(commit, m.saveConf(sg.main))
	undoArmor := m.armorUndo(ctx)
	armorChanged := false
	if rt != nil {
		if armorChanged, err = m.syncArmor(ctx, s, b.Reads); err != nil {
			m.discard(sg)
			return nil, err
		}
	}
	if !sg.changed {
		return m.applyUnchanged(ctx, sg, rt, cur, meta, commit, armorChanged, undoArmor)
	}
	if err := m.activate(sg.id); err != nil {
		m.discard(sg)
		return nil, errors.Join(err, undoArmor())
	}
	diff := sg.diff()
	var failed error
	if cur != nil {
		failed = m.reload(ctx, rt, cur.ID)
		if failed == nil {
			failed = m.probe(ctx, b.Hosts)
		}
		if failed != nil {
			failed = fmt.Errorf("%w: %w", ErrActivation, failed)
		}
	}
	rctx := context.WithoutCancel(ctx)
	if failed == nil {
		failed = m.st.Tx(rctx, func(q *db.Queries) error {
			if err := commit(rctx, q); err != nil {
				return err
			}
			return m.record(rctx, q, sg.id, StatusApplied, meta, sg.files, diff)
		})
	}
	if failed != nil {
		rollback := []error{failed, undoArmor()}
		if sg.prev != "" {
			rollback = append(rollback, m.activate(sg.prev))
			if cur != nil {
				rollback = append(rollback, m.reload(rctx, rt, cur.ID))
			}
		}
		rollback = append(rollback, m.record(rctx, m.st.Q, sg.id, StatusRollback, meta, sg.files, diff))
		return nil, errors.Join(rollback...)
	}
	m.prune(ctx, sg.id)
	return &Applied{ID: sg.id, Changed: true, Diff: diff}, nil
}

func (m *Manager) staleLoaded(ctx context.Context, want string) bool {
	got, err := m.LoadedVersion(ctx)
	return err == nil && got != "" && got != want
}

func chainCommit(a, b Commit) Commit {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return func(ctx context.Context, q *db.Queries) error {
		if err := a(ctx, q); err != nil {
			return err
		}
		return b(ctx, q)
	}
}

func (m *Manager) DryRun(ctx context.Context, b Bundle) (string, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return "", err
	}
	return m.dryRun(ctx, s, b)
}

func quicFits(s Settings, b Bundle) error {
	if len(b.QUIC) > 0 && !s.QUIC() {
		return ErrQUICOff
	}
	return nil
}

func (m *Manager) dryRun(ctx context.Context, s Settings, b Bundle) (string, error) {
	if err := quicFits(s, b); err != nil {
		return "", err
	}
	files, _, err := m.render(ctx, s, b)
	if err != nil {
		return "", err
	}
	prev, err := m.versionFiles(ctx, m.currentVersion())
	if err != nil {
		return "", err
	}
	return DiffFiles(prev, files), nil
}

func (m *Manager) CurrentVersion() string { return m.currentVersion() }

func (m *Manager) Materialized(content string) string {
	return strings.ReplaceAll(content, versionToken, m.currentVersion())
}

func (m *Manager) Versions(ctx context.Context, before string, limit int) ([]db.ListConfigVersionsRow, error) {
	if before == "" {
		before = "~"
	}
	return m.st.Q.ListConfigVersions(ctx, db.ListConfigVersionsParams{NodeID: store.LocalNode, Before: before, MaxRows: int64(limit)})
}

func (m *Manager) Version(ctx context.Context, id string) (*db.ConfigVersion, error) {
	row, err := m.st.Q.GetConfigVersion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}
