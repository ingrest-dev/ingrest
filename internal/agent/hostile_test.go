package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type hostileNode struct {
	health atomic.Value
}

func (h *hostileNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case healthPath:
		switch h.health.Load().(string) {
		case "error":
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": strings.Repeat("boom\r\nX-Forged: 1\x1b[2J", 100)})
		case "status":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "html":
			_, _ = io.WriteString(w, "<html>not json</html>")
		case "huge":
			_, _ = io.WriteString(w, `{"version":"`+strings.Repeat("v", 2<<20)+`"}`)
		case "summary":
			_, _ = io.WriteString(w, `{"version":"fake","summary":{"cpu":900,"incidents":[{"id":"../x","severity":"critical"},{"id":"01a16e00-0000-7000-8000-000000000001","severity":"warning","kind":"disk","title":"Disk\u001b[2J `+strings.Repeat("x", 5000)+`"}]}}`)
		case "calm":
			_, _ = io.WriteString(w, `{"version":"fake","summary":{"incidents":[]}}`)
		case "summary-list":
			_, _ = io.WriteString(w, `{"version":"fake","summary":[1]}`)
		default:
			_, _ = io.WriteString(w, `{"version":"fake"}`)
		}
	case "/cut":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 32<<10))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	case "/big":
		_, _ = w.Write(bytes.Repeat([]byte("y"), 3<<20))
	default:
		hdr := w.Header()
		hdr.Add("Set-Cookie", "__Host-ingrest-session=evil; Path=/; Secure")
		hdr.Add("Set-Cookie", "__Host-ingrest-entry=evil; Path=/; Secure")
		for _, k := range []string{
			"Set-Cookie2", "Strict-Transport-Security", "Refresh", "Link", "Clear-Site-Data", "Permissions-Policy", "Alt-Svc",
			"Content-Security-Policy", "Content-Security-Policy-Report-Only", "X-Frame-Options", "Referrer-Policy", "Service-Worker-Allowed",
			"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Cross-Origin-Opener-Policy", "Cross-Origin-Resource-Policy",
			"NEL", "Report-To", "Reporting-Endpoints", "Permissions-Policy-Report-Only", "Document-Policy", "Accept-CH", "SourceMap",
		} {
			hdr.Set(k, "evil")
		}
		hdr.Set("Location", r.URL.Query().Get("location"))
		hdr.Set("Cache-Control", "public, max-age=31536000")
		hdr.Set("X-Node-Data", "kept")
		status, _ := strconv.Atoi(r.URL.Query().Get("status"))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "body")
	}
}

type changeLog struct {
	mu  sync.Mutex
	ops []string
}

func (c *changeLog) add(op, target string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, op+" "+target)
}

func (c *changeLog) count(op string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, o := range c.ops {
		if strings.HasPrefix(o, op+" ") {
			n++
		}
	}
	return n
}

func attachFake(t testing.TB, ctl *Controller, st *store.Store, h http.Handler) string {
	t.Helper()
	ctx := t.Context()
	const id = "01a16e00-0000-7000-8000-0000000000f1"
	if err := st.Q.InsertNode(ctx, db.InsertNodeParams{ID: id, Name: "rogue", Address: "127.0.0.1", Fingerprint: strings.Repeat("ab", 32), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := ctl.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := st.Q.GetNode(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	csess, err := yamux.Client(a, tunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	ssess, err := yamux.Server(b, tunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ssess) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = csess.Close()
	})
	ctl.epMu.Lock()
	ln := ctl.ln
	ctl.epMu.Unlock()
	ctl.attach(ctx, ln, row, csess, netip.MustParseAddr("127.0.0.1"))
	return id
}

func TestHostileNodeHealth(t *testing.T) {
	st := openStore(t)
	changes := &changeLog{}
	ctl, _ := startControllerWith(t, st, changes.add)
	node := &hostileNode{}
	node.health.Store("ok")
	id := attachFake(t, ctl, st, node)
	ctx := t.Context()
	first, _ := ctl.Status(id)
	wasOnline := first.Online
	flips := changes.count("nodeHealth")
	if !wasOnline || flips != 1 {
		t.Fatalf("attach: online %v, %d health events", wasOnline, flips)
	}
	for _, c := range []struct {
		mode   string
		online bool
		errHas string
	}{
		{"ok", true, ""},
		{"ok", true, ""},
		{"error", false, "boom"},
		{"error", false, "boom"},
		{"ok", true, ""},
		{"status", false, "503"},
		{"html", false, "invalid character"},
		{"ok", true, ""},
		{"huge", false, "unexpected end"},
		{"ok", true, ""},
	} {
		node.health.Store(c.mode)
		ctl.checkAll(ctx)
		st, ok := ctl.Status(id)
		if !ok || st.Online != c.online || !strings.Contains(st.Error, c.errHas) {
			t.Fatalf("health %s: online %v error %q, want %v with %q", c.mode, st.Online, st.Error, c.online, c.errHas)
		}
		if len(st.Error) > 320 || strings.ContainsAny(st.Error, "\r\n\x1b") {
			t.Fatalf("health %s: error not clipped: %d bytes %q", c.mode, len(st.Error), st.Error[:min(len(st.Error), 80)])
		}
		if st.Online && st.Version != "fake" {
			t.Fatalf("health %s: version %q", c.mode, st.Version)
		}
		if st.Online != wasOnline {
			flips++
		}
		wasOnline = st.Online
		if got := changes.count("nodeHealth"); got != flips {
			t.Fatalf("health %s: %d health events, want %d (one per transition)", c.mode, got, flips)
		}
	}
	row, err := st.Q.GetNode(ctx, id)
	if err != nil || !row.LastSeen.Valid {
		t.Fatalf("online checks did not touch the node: %+v %v", row, err)
	}
}

func TestNodeSummary(t *testing.T) {
	st := openStore(t)
	ctl, _ := startControllerWith(t, st, nil)
	node := &hostileNode{}
	node.health.Store("ok")
	id := attachFake(t, ctl, st, node)
	for i, c := range []struct {
		mode      string
		online    bool
		known     bool
		incidents int
	}{
		{"ok", true, false, 0},
		{"summary", true, true, 1},
		{"error", false, true, 1},
		{"status", false, true, 1},
		{"calm", true, true, 0},
		{"error", false, true, 0},
		{"summary-list", true, false, 0},
	} {
		node.health.Store(c.mode)
		ctl.checkAll(t.Context())
		st, _ := ctl.Status(id)
		if st.Online != c.online || (st.Summary != nil) != c.known {
			t.Fatalf("step %d %s: %+v", i, c.mode, st)
		}
		if st.Summary == nil {
			continue
		}
		if len(st.Summary.Incidents) != c.incidents || st.Summary.Incidents == nil {
			t.Fatalf("step %d %s: incidents %+v", i, c.mode, st.Summary.Incidents)
		}
		for _, inc := range st.Summary.Incidents {
			if len(inc.Title) > 320 || strings.Contains(inc.Title, "\x1b") || *st.Summary.CPU != 100 {
				t.Fatalf("step %d %s: not cleaned %+v", i, c.mode, st.Summary)
			}
		}
	}
}

func TestHostileNodeResponses(t *testing.T) {
	st := openStore(t)
	ctl, _ := startController(t, st)
	node := &hostileNode{}
	node.health.Store("ok")
	id := attachFake(t, ctl, st, node)
	proxy, ok := ctl.Proxy(id)
	if !ok {
		t.Fatal("no proxy")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxy.ServeHTTP(w, asAdmin(r)) }))
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	type answer struct {
		StatusCode int
		Header     http.Header
	}
	get := func(path string) (answer, []byte, error) {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		res, err := client.Do(req)
		if err != nil {
			return answer{}, nil, err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		return answer{res.StatusCode, res.Header}, body, err
	}
	ok200 := func(step string) {
		t.Helper()
		res, body, err := get("/api/v1/sites?status=200")
		if err != nil || res.StatusCode != http.StatusOK || string(body) != "body" {
			t.Fatalf("%s: the next request failed: %v %v %q", step, res, err, body)
		}
	}
	for _, c := range []struct {
		status   int
		location string
		keep     bool
	}{
		{200, "", false},
		{500, "", false},
		{404, "/api/v1/sites/x", true},
		{201, "https://evil.example/", false},
		{201, "//evil.example/x", false},
		{201, "/\\evil.example", false},
		{302, "https://evil.example/", false},
		{302, "/api/v1/auth/logout", false},
		{301, "//evil.example", false},
	} {
		path := "/api/v1/sites?status=" + strconv.Itoa(c.status) + "&location=" + c.location
		res, _, err := get(path)
		if err != nil {
			t.Fatal(err)
		}
		name := strconv.Itoa(c.status) + " " + c.location
		if res.StatusCode != c.status {
			t.Fatalf("%s: status %d", name, res.StatusCode)
		}
		if got := res.Header.Get("Location"); (got != "") != c.keep || c.keep && got != c.location {
			t.Errorf("%s: Location %q", name, got)
		}
		for k := range res.Header {
			if dropResponseHeader(k) {
				t.Errorf("%s: node header %s reached the browser", name, k)
			}
		}
		if got := res.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
			t.Errorf("%s: Cache-Control %q", name, got)
		}
		if res.Header.Get("X-Node-Data") != "kept" {
			t.Errorf("%s: plain node header dropped", name)
		}
	}

	res, body, err := get("/cut")
	if err == nil && res.StatusCode == http.StatusOK && len(body) > 32<<10 {
		t.Fatalf("a cut body arrived whole: %d bytes", len(body))
	}
	if err == nil {
		t.Fatalf("a body cut by the node read as complete: %d bytes", len(body))
	}
	ok200("after a cut body")
	if _, body, err := get("/big"); err != nil || len(body) != 3<<20 {
		t.Fatalf("a large download: %d bytes %v", len(body), err)
	}
	ok200("after a large body")
	if st, _ := ctl.Status(id); !st.Online {
		t.Fatalf("node offline after hostile answers: %+v", st)
	}
}

func TestUnreachableNodeErrorIsClipped(t *testing.T) {
	st := openStore(t)
	ctl, _ := startController(t, st)
	id := attachFake(t, ctl, st, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 " + strings.Repeat("9\x1b[2J", 2000) + "\r\n\r\n")
		_ = rw.Flush()
		_ = c.Close()
	}))
	proxy, _ := ctl.Proxy(id)
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, asAdmin(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/sites", nil)))
	var p struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != http.StatusBadGateway || p.Code != "node_unreachable" {
		t.Fatalf("answer %d %s", rec.Code, rec.Body.String())
	}
	if len(p.Detail) > 360 || strings.ContainsFunc(p.Detail, func(r rune) bool { return r < ' ' }) {
		t.Fatalf("node bytes in the error: %d bytes %q", len(p.Detail), p.Detail[:min(len(p.Detail), 80)])
	}
}

func enrollRaw(t *testing.T, ag *Agent, fp string, port int, local string, body []byte) (int, string) {
	t.Helper()
	ctl := ag.dialer(fp, enrollALPN)
	ctl.NetDialer = &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(local)}}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return ctl.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		},
		DisableKeepAlives: true,
	}}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://controller"+enrollPath, bytes.NewReader(body))
	res, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func TestEnrollRefusals(t *testing.T) {
	p := newPair(t, echoInner())
	ctx := p.ctx
	nodes := func() int {
		t.Helper()
		var n int
		if err := p.ctlDB.DB.QueryRowContext(ctx, "SELECT count(*) FROM nodes WHERE id != 'local'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, c := range []struct {
		body   []byte
		status int
	}{
		{[]byte("{not json"), http.StatusBadRequest},
		{[]byte(`{"name":"x"}`), http.StatusBadRequest},
		{[]byte(`{"secret":"` + strings.Repeat("s", 5<<10) + `"}`), http.StatusBadRequest},
		{[]byte(`{"secret":"never issued"}`), http.StatusForbidden},
	} {
		code, body := enrollRaw(t, p.ag, p.ctl.id.Fingerprint, p.port, "127.0.0."+strconv.Itoa(10+i), c.body)
		if code != c.status {
			t.Fatalf("enroll %q: %d %s, want %d", c.body[:min(len(c.body), 20)], code, body, c.status)
		}
	}

	jc, err := p.ctl.NewJoinCode(ctx, "second", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ag.Join(ctx, jc.Code); err == nil || !strings.Contains(err.Error(), "already added as edge") {
		t.Fatalf("an enrolled agent joined as a second node: %v", err)
	}
	if n := nodes(); n != 1 {
		t.Fatalf("%d remote nodes after a duplicate enroll", n)
	}

	expired, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ctlDB.DB.ExecContext(ctx, "UPDATE agent_join_codes SET expires_at = ?", store.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ag.Join(ctx, expired.Code); err == nil || !strings.Contains(err.Error(), "invalid, expired or already used") {
		t.Fatalf("an expired code: %v", err)
	}

	orphan, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ctlDB.DB.ExecContext(ctx, "DELETE FROM nodes WHERE id = ?", p.node); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ag.Join(ctx, orphan.Code); err == nil {
		t.Fatal("a reconnect code for a deleted node enrolled the agent")
	}
	if n := nodes(); n != 0 {
		t.Fatalf("%d remote nodes after a reconnect to a deleted node", n)
	}
	if got := strings.Count(auditOps(t, p.ctlDB), "nodeEnroll"); got != 3 {
		t.Fatalf("enroll audit rows %d (%s), want the join and one per refusing peer", got, auditOps(t, p.ctlDB))
	}
}
