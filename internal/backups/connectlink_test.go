package backups

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func listenPort(ctx context.Context) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, "tcp", "127.0.0.1:"+callbackPort)
}

func portFree() bool {
	ln, err := listenPort(context.Background())
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func linkTestService(t *testing.T) (*Service, *fakeOAuth) {
	t.Helper()
	if os.Getenv("INGREST_TEST_RESTIC") == "" {
		t.Skip("set INGREST_TEST_RESTIC")
	}
	if !portFree() {
		t.Skip("port " + callbackPort + " is in use on this machine")
	}
	s, f, _ := statefulTestStorage(t, false)
	t.Cleanup(func() {
		s.connects.Range(func(_, v any) bool {
			c := v.(*connectSession)
			c.mu.Lock()
			s.closeConnect(c)
			c.mu.Unlock()
			return true
		})
	})
	if err := os.Symlink(os.Getenv("INGREST_TEST_RESTIC"), s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	saved := providers
	t.Cleanup(func() { providers = saved })
	providers = append(append([]provider{}, saved...), provider{
		id: "test-link", name: "Link test", group: GroupDrive, kind: KindRclone, backend: "hidrive", pathHint: "folder",
		connect: ConnectOAuth, redirect: redirectLoopback,
		fixed: map[string]string{"client_id": "cid", "client_secret": "csecret", "auth_url": f.srv.URL + "/authorize", "token_url": f.srv.URL + "/token", "endpoint": f.srv.URL + "/api"},
	})
	return s, f
}

func browse(t *testing.T, link string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := callbackClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "http://127.0.0.1:"+callbackPort+"/") {
		t.Fatalf("the provider sent the browser to %q", loc)
	}
	return loc
}

func withQuery(t *testing.T, raw string, change func(url.Values)) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	change(q)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestConnectByLink(t *testing.T) {
	s, f := linkTestService(t)
	ctx := asCaller(t.Context(), "a")
	in := BackupStorageInput{Name: "link", Kind: KindRclone, Provider: "test-link", Path: "folder"}
	session := func(id string) *connectSession {
		v, ok := s.connects.Load(id)
		if !ok {
			t.Fatalf("session %s is gone", id)
		}
		return v.(*connectSession)
	}
	invariants := func(step string, st *BackupStorageConnectStep, waiting bool) {
		t.Helper()
		c := session(st.Session)
		if (c.wait != nil) != waiting {
			t.Fatalf("%s: waiting %v", step, c.wait != nil)
		}
		if portFree() == waiting {
			t.Fatalf("%s: port free %v while waiting %v", step, portFree(), waiting)
		}
		if waiting && (st.Question == nil || !st.Question.Callback || !strings.HasPrefix(st.Question.Link, f.srv.URL+"/authorize?")) {
			t.Fatalf("%s: question %+v", step, st.Question)
		}
		if _, reused := f.state(); len(reused) > 0 {
			t.Fatalf("%s: refresh tokens used twice: %v", step, reused)
		}
	}

	step, err := s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: in})
	if err != nil {
		t.Fatal(err)
	}
	invariants("start", step, true)
	if step.Notice != "" || step.Error != "" {
		t.Fatalf("start: %+v", step)
	}
	callback := browse(t, step.Question.Link)

	for _, c := range []struct{ name, answer, want string }{
		{"garbage", "hello", "paste the whole address"},
		{"other host", strings.Replace(callback, "127.0.0.1", "example.com", 1), "paste the whole address"},
		{"other state", withQuery(t, callback, func(q url.Values) { q.Set("state", "x") }), "another sign-in attempt"},
		{"refused", withQuery(t, callback, func(q url.Values) { q.Del("code"); q.Set("error", "access_denied") }), "refused the sign-in: access_denied"},
		{"no code", withQuery(t, callback, func(q url.Values) { q.Del("code") }), "no sign-in code"},
	} {
		got, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: c.answer})
		if err != nil || !strings.Contains(got.Error, c.want) {
			t.Fatalf("%s: %+v %v", c.name, got, err)
		}
		invariants(c.name, got, true)
		if got.Question.Link != step.Question.Link {
			t.Fatalf("%s: the link changed without a new attempt", c.name)
		}
	}

	f.mu.Lock()
	f.code = "bad-code"
	f.mu.Unlock()
	bad, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: browse(t, step.Question.Link)})
	if err != nil || !strings.Contains(bad.Error, "sign-in failed") {
		t.Fatalf("bad code: %+v %v", bad, err)
	}
	invariants("bad code", bad, true)
	if bad.Question.Link == step.Question.Link {
		t.Fatal("a failed exchange kept the old link")
	}
	stale, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: callback})
	if err != nil || !strings.Contains(stale.Error, "another sign-in attempt") {
		t.Fatalf("stale address: %+v %v", stale, err)
	}
	invariants("stale address", stale, true)

	f.mu.Lock()
	f.code = ""
	f.mu.Unlock()
	done, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "  " + browse(t, bad.Question.Link) + "\n"})
	if err != nil || !done.Done {
		t.Fatalf("good code: %+v %v", done, err)
	}
	invariants("done", done, false)

	in.Connect = step.Session
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := f.state(); storedRefresh(t, s, st.ID) != cur {
		t.Fatalf("created storage holds %s, provider expects %s", storedRefresh(t, s, st.ID), cur)
	}
	if err := touch(t, s, st.ID); err != nil {
		t.Fatal(err)
	}
	if _, reused := f.state(); len(reused) > 0 {
		t.Fatalf("refresh tokens used twice: %v", reused)
	}
}

func TestConnectByLinkFallback(t *testing.T) {
	s, _ := linkTestService(t)
	in := BackupStorageInput{Name: "link", Kind: KindRclone, Provider: "test-link", Path: "folder"}
	start := func(owner string) *BackupStorageConnectStep {
		t.Helper()
		step, err := s.StartConnect(asCaller(t.Context(), owner), BackupStorageConnectInput{BackupStorageInput: in})
		if err != nil {
			t.Fatal(err)
		}
		return step
	}
	byLink := func(name string, st *BackupStorageConnectStep, want bool) {
		t.Helper()
		if st.Question == nil || st.Question.Callback != want || (st.Notice == "") != want {
			t.Fatalf("%s: link %v wanted, got %+v %+v", name, want, st, st.Question)
		}
	}

	a := start("a")
	byLink("first", a, true)
	b := start("b")
	byLink("second while the first waits", b, false)
	if !strings.Contains(b.Notice, "another connection") || b.Question.Name != "config_verification_code" {
		t.Fatalf("second: %+v %+v", b, b.Question)
	}
	a2 := start("a")
	byLink("first again", a2, true)
	if _, ok := s.connects.Load(a.Session); ok {
		t.Fatal("the restarted wizard kept the old session")
	}

	saved := s.now
	s.now = func() time.Time { return saved().Add(connectTTL + time.Minute) }
	s.sweepConnect()
	s.now = saved
	if _, ok := s.connects.Load(a2.Session); ok {
		t.Fatal("an expired session stays")
	}
	if !portFree() {
		t.Fatal("an expired session keeps the port")
	}

	ln, err := listenPort(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	busy := start("c")
	_ = ln.Close()
	byLink("port taken by another program", busy, false)
	if !strings.Contains(busy.Notice, "could not start") {
		t.Fatalf("taken port: %+v", busy)
	}
	again := start("c")
	byLink("port free again", again, true)

	s.CancelConnect(asCaller(t.Context(), "other"), again.Session)
	if _, ok := s.connects.Load(again.Session); !ok || portFree() {
		t.Fatal("another caller cancelled the session")
	}
	s.CancelConnect(asCaller(t.Context(), "c"), again.Session)
	if _, ok := s.connects.Load(again.Session); ok || !portFree() {
		t.Fatal("a cancelled session keeps the port")
	}
	s.CancelConnect(asCaller(t.Context(), "c"), again.Session)

	stored := in
	stored.Name = "stored"
	stored.Connect = fakeConnect(t, s, stored, "", map[string]string{"token": `{"access_token":"AT0","token_type":"Bearer","refresh_token":"RT0","expiry":"2099-01-01T00:00:00Z"}`})
	st, err := s.CreateStorage(t.Context(), stored)
	if err != nil {
		t.Fatal(err)
	}
	other := start("d")
	byLink("new storage", other, true)
	reconnect, err := s.StartConnect(asCaller(t.Context(), "d"), BackupStorageConnectInput{BackupStorageInput: stored, Storage: st.ID})
	if err != nil {
		t.Fatal(err)
	}
	byLink("same caller, another storage", reconnect, true)
	if _, ok := s.connects.Load(other.Session); ok {
		t.Fatal("the abandoned wizard of the same caller keeps its session")
	}
	foreign := start("e")
	byLink("another caller while the port is taken", foreign, false)
	if _, ok := s.connects.Load(reconnect.Session); !ok {
		t.Fatal("another caller dropped a waiting session")
	}
}

func TestCallbackOptions(t *testing.T) {
	c := &connectSession{
		provider: "pcloud",
		options:  map[string]string{"client_id": "cid", "hostname": "api.pcloud.com"},
		secrets:  map[string]string{"client_secret": "s3cret"},
	}
	for _, tc := range []struct {
		name string
		keys map[string]string
		want string
		hide string
	}{
		{"token only", map[string]string{"token": "{}"}, "", ""},
		{"same host", map[string]string{"token": "{}", "hostname": "api.pcloud.com"}, "", ""},
		{"other host", map[string]string{"token": "{}", "hostname": "eapi.pcloud.com"}, `hostname "eapi.pcloud.com"`, ""},
		{"same secret", map[string]string{"token": "{}", "client_secret": "s3cret"}, "", ""},
		{"other secret", map[string]string{"token": "{}", "client_secret": "leaked"}, "another client_secret", "leaked"},
	} {
		err := callbackOptions(c, tc.keys)
		switch {
		case tc.want == "" && err != nil:
			t.Fatalf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Fatalf("%s: %v", tc.name, err)
		case tc.hide != "" && strings.Contains(err.Error(), tc.hide):
			t.Fatalf("%s: the error shows the secret: %v", tc.name, err)
		}
	}
}
