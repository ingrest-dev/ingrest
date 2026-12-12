package logs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
)

func TestQuery(t *testing.T) {
	l := LogEntry{
		Source: SourceWeb, Who: "shop", Level: LevelError, Message: `1.2.3.4 "GET /api/cart HTTP/2.0" 502 0 rt=0.200`,
		Fields: map[string]string{"status": "502", "request_time": "0.200", "site": "shop", "path": "/api/cart"},
	}
	for q, want := range map[string]bool{
		"":                          true,
		"cart":                      true,
		"CART":                      true,
		"orders":                    false,
		"status:>=500":              true,
		"status:<500":               false,
		"request_time:>0.15":        true,
		"site:sho":                  true,
		"site:=sho":                 false,
		"site:=SHOP":                true,
		"level:err":                 true,
		"source:web":                true,
		"source:container":          false,
		"-cart":                     false,
		"-status:200 shop":          true,
		`"GET /api"`:                true,
		`"GET /orders"`:             false,
		"missing:x":                 false,
		"status:>=500 path:/api/ca": true,
		"http://example.com/a:b":    false,
	} {
		if got := ParseQuery(q).Match(&l); got != want {
			t.Errorf("%q: got %v, want %v", q, got, want)
		}
	}
}

func TestParseAccess(t *testing.T) {
	raw := `{"time":"2026-10-23T10:20:54+03:00","remote_addr":"203.0.113.4","host":"shop.test","server":"shop.test","method":"GET","uri":"/x?y=1","protocol":"HTTP/1.1","status":404,"bytes":12,"request_time":0.004,"upstream_addr":"-","upstream_status":"","upstream_time":"","referer":"","user_agent":"curl/8","site":"shop","shield":"","ja4":"t13d3013h1_1d37bd780c83_8537cf56674e"}`
	l, ok := parseAccess([]byte(raw))
	if !ok {
		t.Fatal("not parsed")
	}
	if l.Level != LevelWarn || l.Who != "shop" || l.Fields["ja4"] != "t13d3013h1_1d37bd780c83_8537cf56674e" || l.Fields["path"] != "/x?y=1" || l.Fields["status"] != "404" || l.Time.Hour() != 7 {
		t.Fatalf("%+v", l)
	}
	if _, ok := l.Fields["upstream"]; ok {
		t.Fatal("dash upstream kept")
	}
	s, ok := parseAccess([]byte(`{"time":"2026-10-23T10:20:54+00:00","remote_addr":"1.1.1.1","protocol":"TCP","status":200,"bytes_sent":10,"bytes_received":20,"session_time":1.5,"upstream_addr":"127.0.0.1:5432","sni":""}`))
	if !ok || s.Who != "stream" || s.Fields["upstream"] != "127.0.0.1:5432" {
		t.Fatalf("%+v", s)
	}
	if _, ok := parseAccess([]byte(`{"time":"bad"`)); ok {
		t.Fatal("partial line parsed")
	}
}

func TestParseError(t *testing.T) {
	raw := `2026/10/23 10:20:54 [error] 31#31: *812 connect() failed (111: Connection refused) while connecting to upstream, client: 1.2.3.4, server: shop.test, request: "GET / HTTP/1.1", upstream: "http://127.0.0.1:8080/", host: "shop.test"`
	l, ok := parseError([]byte(raw), time.UTC)
	if !ok {
		t.Fatal("not parsed")
	}
	if l.Level != LevelError || l.Who != "shop.test" || l.Fields["upstream"] != "http://127.0.0.1:8080/" || l.Fields["client"] != "1.2.3.4" || !strings.HasPrefix(l.Message, "connect() failed") {
		t.Fatalf("%+v", l)
	}
	n, ok := parseError([]byte(`2026/10/23 10:20:54 [notice] 1#1: signal process started`), time.UTC)
	if !ok || n.Level != LevelInfo || n.Who != "web" {
		t.Fatalf("%+v", n)
	}
}

func TestScanBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	var b strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	b.WriteString("partial")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".1", []byte("old 1\nold 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	budget := int64(maxScanBytes)
	if err := scanFiles(context.Background(), path, &budget, func(l []byte) bool { got = append(got, string(l)); return true }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 20003 || got[0] != "partial" || got[1] != "line 19999" || got[20000] != "line 0" || got[20002] != "old 1" {
		t.Fatalf("%d %q %q %q", len(got), got[0], got[1], got[len(got)-1])
	}
	got = nil
	_, _ = scanBack(context.Background(), path, nil, &budget, func(l []byte) bool { got = append(got, string(l)); return len(got) < 3 })
	if len(got) != 3 {
		t.Fatal(len(got))
	}
	if _, err := scanBack(context.Background(), filepath.Join(dir, "none"), nil, &budget, func([]byte) bool { return true }); err != nil {
		t.Fatal(err)
	}
}

func TestJournalLines(t *testing.T) {
	e := journalEntry{"__REALTIME_TIMESTAMP": "1792750000000000", "PRIORITY": "4", "SYSLOG_IDENTIFIER": "sshd", "_UID": "0", "_COMM": "sshd", "_SYSTEMD_UNIT": "ssh.service", "_PID": "41", "MESSAGE": []any{float64('h'), float64('i')}}
	l := systemLine(e)
	if l.Who != "sshd" || l.Level != LevelWarn || l.Message != "hi" || l.Fields["unit"] != "ssh.service" || l.Time.Unix() != 1792750000 {
		t.Fatalf("%+v", l)
	}
	p := panelLine(journalEntry{"__REALTIME_TIMESTAMP": "1792750000000000", "PRIORITY": "6", "MESSAGE": `{"time":"x","level":"ERROR","msg":"apply failed","err":"boom","n":3}`})
	if p.Level != LevelError || p.Message != "apply failed" || p.Fields["err"] != "boom" || p.Fields["n"] != "3" {
		t.Fatalf("%+v", p)
	}
}

func TestTextLevel(t *testing.T) {
	for msg, want := range map[string]string{
		"Error: connect ECONNREFUSED": LevelError,
		"[WARN] slow query":           LevelWarn,
		"DEBUG cache miss":            LevelDebug,
		"GET /api 200 18ms":           LevelInfo,
		"terrors are fine":            LevelInfo,
	} {
		if got := textLevel(msg); got != want {
			t.Errorf("%q: %s", msg, got)
		}
	}
}

func TestSearch(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	var acc strings.Builder
	for i := 120; i >= 0; i-- {
		ts := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		status := 200
		if i%10 == 0 {
			status = 502
		}
		fmt.Fprintf(&acc, `{"time":"%s","remote_addr":"1.1.1.1","host":"a.test","method":"GET","uri":"/p%d","protocol":"HTTP/1.1","status":%d,"bytes":1,"request_time":0.001,"site":"a"}`+"\n", ts, i, status)
	}
	if err := os.WriteFile(filepath.Join(dir, "access.log"), []byte(acc.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	errLine := now.Add(-5*time.Minute).Format("2006/01/02 15:04:05") + " [warn] 1#1: *1 upstream response is buffered, client: 1.1.1.1, server: a.test\n"
	if err := os.WriteFile(filepath.Join(dir, "error.log"), []byte(errLine), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{AccessLog: filepath.Join(dir, "access.log"), ErrorLog: filepath.Join(dir, "error.log"), Now: func() time.Time { return now }})
	s.journal = ""
	res := s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 10, Sources: []string{SourceWeb, SourceWebError}})
	if res.Matched != 62 || len(res.Lines) != 10 {
		t.Fatalf("matched %d lines %d", res.Matched, len(res.Lines))
	}
	if !res.Lines[9].Time.Equal(now) || res.Lines[0].Time.After(res.Lines[1].Time) || res.Lines[0].ID == "" {
		t.Fatalf("%v %v", res.Lines[0].Time, res.Lines[9].Time)
	}
	if len(res.Histogram) != histogramBuckets {
		t.Fatal(len(res.Histogram))
	}
	errs := 0
	for _, b := range res.Histogram {
		errs += b.Error
	}
	count := func(r Result, src string) int {
		for _, c := range r.Sources {
			if c.Source == src {
				return c.Count
			}
		}
		return -1
	}
	if got := count(res, SourceWebError); got != 1 {
		t.Fatalf("source filter must keep other counts: %d", got)
	}
	only := s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 10, Sources: []string{SourceWeb}, Only: true})
	if only.Matched != 61 || count(only, SourceWebError) != 0 {
		t.Fatalf("only: matched %d, web_err %d", only.Matched, count(only, SourceWebError))
	}
	every := s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 10, Only: true})
	if count(every, SourceWebError) != 1 {
		t.Fatalf("only without sources must read all: %d", count(every, SourceWebError))
	}
	if errs != 7 {
		t.Fatalf("errors %d", errs)
	}
	res = s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 100, Sources: []string{SourceWebError}, Query: "status:>=500"})
	if res.Matched != 0 || res.Sources[0].Count != 7 {
		t.Fatalf("%d %+v", res.Matched, res.Sources)
	}
	res = s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 100, Levels: []string{LevelWarn}})
	if res.Matched != 1 || res.Lines[0].Source != SourceWebError {
		t.Fatalf("%d %+v", res.Matched, res.Lines)
	}
	for _, c := range res.Sources {
		if c.Source == SourceSystem && c.Error == "" {
			t.Fatal("missing journal error")
		}
	}
}

func TestHiddenSources(t *testing.T) {
	p := Params{NoAudit: true, NoSecurity: true}
	for _, c := range []struct {
		l    LogEntry
		hide bool
	}{
		{LogEntry{Source: SourcePanel, Who: "audit"}, true},
		{LogEntry{Source: SourcePanel, Who: "ingrest"}, false},
		{LogEntry{Source: SourceSecurity, Who: "shield"}, true},
		{LogEntry{Source: SourceWeb}, false},
	} {
		if p.hidden(&c.l) != c.hide {
			t.Errorf("%+v: want %v", c.l, c.hide)
		}
	}
	if got := restrict("*", p, "n1"); got != `node:in("n1","local") AND !source:"security" AND !(source:"panel" AND who:"audit")` {
		t.Fatalf("restrict %s", got)
	}
	if got := restrict(`level:in("error")`, Params{NoAudit: true}, "n1"); got != `node:in("n1","local") AND !(source:"panel" AND who:"audit") AND (level:in("error"))` {
		t.Fatalf("restrict %s", got)
	}
	if got := restrict("*", Params{}, "local"); got != `node:in("local")` {
		t.Fatalf("restrict %s", got)
	}
}

func TestParamsStayInARangeJournalctlTakes(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	epoch := time.Unix(0, 0).UTC()
	for name, c := range map[string]struct {
		in       LogsQueryParams
		from, to time.Time
		refused  bool
	}{
		"live tail ahead of the clock": {in: LogsQueryParams{After: now.Add(time.Minute)}, from: now, to: now},
		"from before 1970":             {in: LogsQueryParams{From: time.Date(1901, 1, 1, 0, 0, 0, 0, time.UTC)}, from: epoch, to: now},
		"to before 1970":               {in: LogsQueryParams{From: time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(1901, 1, 1, 0, 0, 0, 0, time.UTC)}, from: epoch, to: epoch, refused: true},
		"swapped range":                {in: LogsQueryParams{From: now, To: now.Add(-time.Hour)}, from: now, to: now.Add(-time.Hour), refused: true},
	} {
		p := c.in.params(ctx, now, 10)
		if !p.From.Equal(c.from) || !p.To.Equal(c.to) {
			t.Errorf("%s: %v..%v", name, p.From, p.To)
		}
		err := c.in.check(p)
		if (err != nil) != c.refused {
			t.Errorf("%s: check %v", name, err)
		}
		if ae := (*api.Error)(nil); err != nil && (!errors.As(err, &ae) || len(ae.Errors) != 1 || ae.Errors[0].Location != "query.from") {
			t.Errorf("%s: no field in %v", name, err)
		}
		if !c.refused && p.From.After(p.To) {
			t.Errorf("%s: from after to", name)
		}
	}
}

func TestBadQueryNamesItsField(t *testing.T) {
	in := LogsQueryParams{Q: "status:>=abc"}
	err := in.check(in.params(context.Background(), time.Now(), 10))
	if ae := (*api.Error)(nil); !errors.As(err, &ae) || len(ae.Errors) != 1 || ae.Errors[0].Location != "query.q" {
		t.Fatalf("%v", err)
	}
}
