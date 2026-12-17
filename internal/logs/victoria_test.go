package logs

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestLogsQL(t *testing.T) {
	for q, want := range map[string]string{
		"":             "*",
		"cart":         `(_msg:~"(?i)cart" OR who:~"(?i)cart")`,
		"status:>=500": `"status":>=500`,
		"site:=Shop":   `"site":~"(?i)^shop$"`,
		"path:/a.b":    `"path":~"(?i)/a\\.b"`,
		"level:err":    `level:"err"*`,
		"-who:nginx":   `!(who:~"(?i)nginx")`,
		"msg:timeout":  `_msg:~"(?i)timeout"`,
		"node:x":       `"f_node":~"(?i)x"`,
		`"GET /api" x`: `(_msg:~"(?i)get /api" OR who:~"(?i)get /api") AND (_msg:~"(?i)x" OR who:~"(?i)x")`,
	} {
		if got := LogsQL(ParseQuery(q), nil, nil); got != want {
			t.Errorf("%q: got %s, want %s", q, got, want)
		}
	}
	if got := LogsQL(ParseQuery(""), []string{"web", "container"}, []string{"error"}); got != `source:in("web","container") AND level:in("error")` {
		t.Error(got)
	}
}

func TestVictoriaRecord(t *testing.T) {
	l := LogEntry{Time: time.Date(2026, 10, 23, 10, 0, 0, 123, time.UTC), Source: SourceWeb, Who: "shop", Level: LevelWarn, Message: "GET /", Fields: map[string]string{"status": "404", "level": "x", "f_a": "b"}}
	var rec map[string]string
	if err := json.Unmarshal(appendVL(nil, &l, "local"), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["_msg"] != "GET /" || rec["source"] != "web" || rec["node"] != "local" || rec["f_level"] != "x" || rec["f_f_a"] != "b" || rec["status"] != "404" || rec["_time"] != "2026-10-23T10:00:00.000000123Z" {
		t.Fatalf("%v", rec)
	}
	rec["_stream"] = `{node="local"}`
	back, ok := vlEntry(rec)
	if !ok || !back.Time.Equal(l.Time) || back.Who != "shop" || back.Fields["level"] != "x" || back.Fields["f_a"] != "b" || back.Fields["status"] != "404" || len(back.Fields) != 3 {
		t.Fatalf("%+v", back)
	}
	if _, ok := vlEntry(map[string]string{"_time": "2026-10-23T10:00:00Z", "source": "other"}); ok {
		t.Error("unknown source accepted")
	}
}

type fakeVL struct {
	mu       sync.Mutex
	records  []map[string]string
	queries  []string
	fail     bool
	inserts  int
	reject   string
	code     int
	downAt   int
	downAs   int
	maxLines int
	onHealth func()
	refuse   int
	steps    []string
}

func (f *fakeVL) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && f.onHealth != nil {
			f.onHealth()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.fail {
			http.Error(w, "down", cmp.Or(f.downAs, http.StatusServiceUnavailable))
			return
		}
		switch r.URL.Path {
		case "/health":
			fmt.Fprint(w, "OK")
		case "/insert/jsonline":
			f.inserts++
			if f.refuse != 0 {
				http.Error(w, "refused", f.refuse)
				return
			}
			if f.downAt > 0 && f.inserts >= f.downAt {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			if r.URL.Query().Get("_stream_fields") != streamFields || r.Header.Get("Content-Encoding") != "gzip" {
				t.Errorf("insert %s %v", r.URL, r.Header)
			}
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			sc := bufio.NewScanner(gz)
			var recs []map[string]string
			for sc.Scan() {
				var rec map[string]string
				if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
					t.Error(err)
				}
				if f.reject != "" && strings.Contains(rec["_msg"], f.reject) {
					http.Error(w, "bad line", cmp.Or(f.code, http.StatusBadRequest))
					return
				}
				recs = append(recs, rec)
			}
			if f.maxLines > 0 && len(recs) > f.maxLines {
				http.Error(w, "too large", http.StatusRequestEntityTooLarge)
				return
			}
			f.records = append(f.records, recs...)
		case "/select/logsql/query":
			_ = r.ParseForm()
			f.queries = append(f.queries, r.Form.Get("query"))
			enc := json.NewEncoder(w)
			_ = enc.Encode(map[string]string{"_time": "2026-10-23T10:00:02Z", "_msg": "second", "source": "container", "level": "info", "who": "web", "node": "local", "stream": "stdout"})
			_ = enc.Encode(map[string]string{"_time": "2026-10-23T10:00:01Z", "_msg": "first", "source": "web", "level": "error", "who": "shop", "node": "local"})
		case "/select/logsql/hits":
			_ = r.ParseForm()
			f.queries = append(f.queries, r.Form.Get("field")+"|"+r.Form.Get("query"))
			f.steps = append(f.steps, r.Form.Get("step"))
			if r.Form.Get("field") == "level" {
				fmt.Fprint(w, `{"hits":[{"fields":{"level":"error"},"timestamps":["2026-10-23T10:00:00Z","2026-10-23T10:30:00Z"],"values":[2,1],"total":3},{"fields":{"level":"info"},"timestamps":["2026-10-23T10:59:00Z"],"values":[4],"total":4}]}`)
				return
			}
			fmt.Fprint(w, `{"hits":[{"fields":{"source":"web"},"timestamps":["2026-10-23T10:00:00Z"],"values":[5],"total":5},{"fields":{"source":"container"},"timestamps":["2026-10-23T10:00:00Z"],"values":[9],"total":9}]}`)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestSearchVictoria(t *testing.T) {
	f := &fakeVL{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	s := NewService(Deps{})
	c := &vlClient{base: srv.URL, http: srv.Client()}
	from := time.Date(2026, 10, 23, 10, 0, 0, 0, time.UTC)
	res, err := s.searchVictoria(context.Background(), c, Params{From: from, To: from.Add(time.Hour), Sources: []string{"web", "container"}, Query: "status:>=500", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Lines) != 2 || res.Lines[0].Message != "first" || res.Lines[1].Fields["stream"] != "stdout" || res.Lines[0].ID == "" {
		t.Fatalf("lines %+v", res.Lines)
	}
	if res.Matched != 7 || res.Histogram[0].Error != 2 || res.Histogram[30].Error != 1 || res.Histogram[59].Info != 4 {
		t.Fatalf("hist %d %+v", res.Matched, res.Histogram)
	}
	counts := map[string]int{}
	for _, c := range res.Sources {
		counts[c.Source] = c.Count
	}
	if counts["web"] != 5 || counts["container"] != 9 || len(res.Sources) != len(Sources) {
		t.Fatalf("sources %+v", res.Sources)
	}
	if len(f.steps) != 2 || f.steps[0] != f.steps[1] {
		t.Errorf("source counts and histogram use different buckets: %q", f.steps)
	}
	if all := strings.Join(f.queries, "\n"); !strings.Contains(all, `node:in("local") AND (source:in("web","container") AND "status":>=500)`) || !strings.Contains(all, `source|node:in("local") AND ("status":>=500)`) {
		t.Errorf("queries %q", f.queries)
	}
}

func newShipTest(t *testing.T) (*Service, *fakeVL, string) {
	t.Helper()
	f := &fakeVL{}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	st := storetest.Open(t)
	dir := t.TempDir()
	s := NewService(Deps{Store: st, AccessLog: filepath.Join(dir, "access.log")})
	return s, f, srv.URL
}

func access(t time.Time, uri string) string {
	return fmt.Sprintf(`{"time":"%s","remote_addr":"1.2.3.4","host":"shop.test","method":"GET","uri":"%s","protocol":"HTTP/1.1","status":200,"bytes":1,"request_time":0.001,"site":"shop"}`+"\n", t.Format(time.RFC3339), uri)
}

func TestShipFileRotation(t *testing.T) {
	s, f, base := newShipTest(t)
	now := time.Now().UTC().Truncate(time.Second)
	path := s.d.AccessLog
	if err := os.WriteFile(path, []byte(access(now.Add(-48*time.Hour), "/old")+access(now, "/a")+access(now, "/b")+`{"partial`), 0o644); err != nil {
		t.Fatal(err)
	}
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}}, st: shipState{Since: now.Add(-backfill)}}
	ctx := context.Background()
	step := func() int {
		n, err := sh.fileStep(ctx, SourceWeb, path, parseAccess)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if step() == 0 || len(f.records) != 2 || f.records[0]["path"] != "/a" {
		t.Fatalf("first pass %v", f.records)
	}
	if n := step(); n != 0 {
		t.Fatalf("idle step shipped %d", n)
	}
	fh, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = fh.WriteString(`":1}` + "\n" + access(now, "/c"))
	_ = fh.Close()
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(access(now, "/d")), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		step()
	}
	var paths []string
	for _, r := range f.records {
		paths = append(paths, r["path"])
	}
	if strings.Join(paths, ",") != "/a,/b,/c,/d" {
		t.Fatalf("paths %v", paths)
	}
	if sh.stats[SourceWeb].Shipped != 4 {
		t.Errorf("stats %+v", sh.stats[SourceWeb])
	}
	f.fail = true
	if err := os.WriteFile(path, []byte(access(now, "/d")+access(now, "/e")), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.fileStep(ctx, SourceWeb, path, parseAccess); err == nil || sh.stats[SourceWeb].Error == "" {
		t.Fatal("failure not reported")
	}
	f.fail = false
	step()
	if last := f.records[len(f.records)-1]["path"]; last != "/e" {
		t.Fatalf("retry shipped %v", last)
	}
}

func TestStorageSettings(t *testing.T) {
	s, _, base := newShipTest(t)
	ctx := context.Background()
	if _, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: "ftp://x"}); err == nil {
		t.Error("bad url accepted")
	}
	if _, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: base, Auth: "basic", Username: "u"}); err == nil {
		t.Error("basic without password accepted")
	}
	st, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: base + "/", Sources: []string{SourceWeb}})
	if err != nil {
		t.Fatal(err)
	}
	if st.URL != base || !st.Healthy || st.Endpoint != base || len(st.Sources) != 1 {
		t.Fatalf("%+v", st)
	}
	if c, err := s.victoria(ctx); err != nil || c == nil || c.base != base {
		t.Fatalf("client %v %v", c, err)
	}
	if _, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeLibrary}); err == nil {
		t.Error("library without install accepted")
	}
	if st, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeOff}); err != nil || st.Mode != ModeOff {
		t.Fatal(st, err)
	}
}

func TestStorageRefusesRedirects(t *testing.T) {
	s, _, _ := newShipTest(t)
	login := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		fmt.Fprint(w, "sign in")
	}))
	t.Cleanup(login.Close)
	if _, err := s.SetStorage(context.Background(), LogStorageInput{Mode: ModeExternal, URL: login.URL}); err == nil {
		t.Fatal("a redirect to a login page passed the health check")
	}
	c, err := s.newClient(context.Background(), storedStorage{Mode: ModeExternal, URL: login.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.insert(context.Background(), linesOf(SourceWeb, "x", 1), "local"); err == nil {
		t.Fatal("an insert answered with a redirect counted as shipped")
	}
}

func TestNodesSharingVictoriaStayApart(t *testing.T) {
	f := &fakeVL{}
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	ctx := context.Background()
	for _, node := range []string{"aaaa", "bbbb"} {
		s := NewService(Deps{Node: func() string { return node }})
		sh := &shipper{s: s, c: &vlClient{base: srv.URL, http: srv.Client()}, sources: set(Sources), stats: map[string]*LogShipper{SourceWeb: {Source: SourceWeb}}}
		if err := sh.send(ctx, linesOf(SourceWeb, node, 1), func(*shipState) {}); err != nil {
			t.Fatal(err)
		}
		f.queries = nil
		from := time.Now().Add(-time.Hour)
		if _, err := s.searchVictoria(ctx, &vlClient{base: srv.URL, http: srv.Client()}, Params{From: from, To: from.Add(time.Hour), Limit: 10}); err != nil {
			t.Fatal(err)
		}
		for _, q := range f.queries {
			if !strings.Contains(q, `node:in("`+node+`","local")`) {
				t.Errorf("%s searched without its node: %s", node, q)
			}
		}
	}
	if len(f.records) != 2 || f.records[0]["node"] != "aaaa" || f.records[1]["node"] != "bbbb" {
		t.Fatalf("records %v", f.records)
	}
}

func TestVictoriaErrorTextIsCleaned(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "bad\x1b[31m\nline "+strings.Repeat("é", 1200))
	}))
	t.Cleanup(srv.Close)
	c := &vlClient{base: srv.URL, http: srv.Client()}
	err := c.insert(context.Background(), linesOf(SourceWeb, "x", 1), "local")
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	if strings.ContainsAny(msg, "\x1b\n") || !utf8.ValidString(msg) || len(msg) > 700 {
		t.Fatalf("error text %q", msg)
	}
}

func TestLevelCounts(t *testing.T) {
	f := &fakeVL{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	s := NewService(Deps{})
	c := &vlClient{base: srv.URL, http: srv.Client()}
	from := time.Date(2026, 10, 23, 10, 0, 0, 0, time.UTC)
	got, err := s.levelCounts(t.Context(), c, from, from.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []LevelCount{{Source: "web", Error: 5, Warn: 5}, {Source: "container", Error: 9, Warn: 9}}
	if !slices.Equal(got, want) {
		t.Fatalf("counts %+v", got)
	}
	all := strings.Join(f.queries, "\n")
	for _, q := range []string{`level:in("error")`, `level:in("warn")`, `!source:"security"`, `!(source:"panel" AND who:"audit")`} {
		if !strings.Contains(all, q) {
			t.Errorf("queries %q miss %s", f.queries, q)
		}
	}
	if len(f.steps) != 2 || f.steps[0] != "1440000ms" {
		t.Errorf("steps %q: histogram buckets, never one step wider than the window", f.steps)
	}
}

func TestLevelCountsNeedLocalStore(t *testing.T) {
	st := storetest.Open(t)
	s := NewService(Deps{Store: st})
	if _, _, err := s.LevelCounts(t.Context(), time.Now().Add(-time.Hour), time.Now()); !errors.Is(err, ErrNoCounts) {
		t.Fatalf("off: %v", err)
	}
	if err := store.SaveJSON(t.Context(), st.Q, storageKey, storedStorage{Mode: ModeExternal, URL: "https://logs.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LevelCounts(t.Context(), time.Now().Add(-time.Hour), time.Now()); !errors.Is(err, ErrNoCounts) {
		t.Fatalf("external: %v", err)
	}
}

func TestKeptFrom(t *testing.T) {
	st := storetest.Open(t)
	retain := "30d"
	s := NewService(Deps{Store: st, LibraryParam: func(_ context.Context, id, key string) (string, error) {
		if id != "vl1" || key != "RETENTION" {
			t.Errorf("param %s %s", id, key)
		}
		return retain, nil
	}})
	to := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lib := storedStorage{Mode: ModeLibrary, InstallID: "vl1"}
	started := to.Add(-48 * time.Hour)
	if err := store.SaveJSON(t.Context(), st.Q, shipKey, shipState{Target: lib.target(), Since: started}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		retain string
		want   time.Time
	}{
		{"30d", started},
		{"1d", to.Add(-24 * time.Hour)},
		{"12h", to.Add(-12 * time.Hour)},
		{"1w", started},
		{"junk", started},
		{"", started},
		{"300y", started},
		{"99999999999999h", started},
	} {
		retain = c.retain
		got, err := s.keptFrom(t.Context(), lib, to)
		if err != nil || !got.Equal(c.want) {
			t.Errorf("retention %q: %s %v, want %s", c.retain, got, err, c.want)
		}
	}
	retain = "30d"
	other := storedStorage{Mode: ModeLibrary, InstallID: "vl2"}
	s.d.LibraryParam = func(context.Context, string, string) (string, error) { return "30d", nil }
	if got, err := s.keptFrom(t.Context(), other, to); err != nil || !got.Equal(to.Add(-30*24*time.Hour)) {
		t.Errorf("no ship state for this store: %s %v, want the retention only", got, err)
	}
}
