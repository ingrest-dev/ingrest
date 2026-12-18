package backups

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type fakeOAuth struct {
	mu      sync.Mutex
	current string
	issued  int
	reused  []string
	refuse  bool
	code    string
	srv     *httptest.Server
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	f := &fakeOAuth{current: "RT0"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/authorize":
			f.mu.Lock()
			code := f.code
			f.mu.Unlock()
			if code == "" {
				code = "good-code"
			}
			q := r.URL.Query()
			target, _ := url.Parse(q.Get("redirect_uri"))
			target.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
			http.Redirect(w, r, target.String(), http.StatusFound)
		case r.URL.Path == "/token":
			_ = r.ParseForm()
			rt := r.PostForm.Get("refresh_token")
			f.mu.Lock()
			defer f.mu.Unlock()
			if r.PostForm.Get("grant_type") == "authorization_code" {
				if r.PostForm.Get("code") != "good-code" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"bad code"}`))
					return
				}
				rt = f.current
			}
			if f.refuse || rt != f.current {
				if rt != f.current {
					f.reused = append(f.reused, rt)
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token was used or revoked"}`))
				return
			}
			f.issued++
			f.current = fmt.Sprintf("RT%d", f.issued)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("AT%d", f.issued), "token_type": "Bearer", "refresh_token": f.current, "expires_in": 1})
		case strings.HasPrefix(r.URL.Path, "/api/meta") && fakeDir(r):
			_, _ = w.Write([]byte(`{"name":"folder","path":"/folder","type":"dir","id":"b1"}`))
		case strings.HasPrefix(r.URL.Path, "/api/dir") && fakeDir(r):
			_, _ = w.Write([]byte(`{"name":"folder","path":"/folder","type":"dir","id":"b1","members":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"404","msg":"Not Found"}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func fakeDir(r *http.Request) bool {
	p := strings.Trim(r.URL.Query().Get("path"), "/")
	return p == "" || p == "folder"
}

func (f *fakeOAuth) state() (string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current, append([]string{}, f.reused...)
}

func statefulTestStorage(t *testing.T, serial bool) (*Service, *fakeOAuth, string) {
	t.Helper()
	bin := os.Getenv("INGREST_TEST_RCLONE")
	if bin == "" {
		t.Skip("set INGREST_TEST_RCLONE")
	}
	f := newFakeOAuth(t)
	saved := providers
	t.Cleanup(func() { providers = saved })
	providers = append(append([]provider{}, saved...), provider{
		id: "test-oauth", name: "OAuth test", group: GroupDrive, kind: KindRclone, backend: "hidrive", pathHint: "folder",
		connect: ConnectOAuth, serial: serial, noPitr: serial,
		fixed: map[string]string{"client_id": "cid", "client_secret": "csecret", "token_url": f.srv.URL + "/token", "endpoint": f.srv.URL + "/api"},
	})
	s := newTestService(t)
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.Symlink(bin, s.deps.Tools.Path(Rclone)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	in := BackupStorageInput{Name: "cloud", Kind: KindRclone, Provider: "test-oauth", Path: "folder"}
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": `{"access_token":"AT0","token_type":"Bearer","refresh_token":"RT0","expiry":"2020-01-01T00:00:00Z"}`})
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	return s, f, st.ID
}

func fakeConnect(t *testing.T, s *Service, in BackupStorageInput, storage string, keys map[string]string) string {
	t.Helper()
	v, err := s.connectView(t.Context(), BackupStorageConnectInput{BackupStorageInput: in, Storage: storage})
	if err != nil {
		t.Fatal(err)
	}
	c := &connectSession{
		id: randomID(), storage: storage, provider: v.cfg.Provider, options: v.cfg.Options, secrets: v.secret.Options,
		dir: t.TempDir(), done: true, keys: keys, expires: s.now().Add(connectTTL),
	}
	s.connects.Store(c.id, c)
	return c.id
}

func storedRefresh(t *testing.T, s *Service, id string) string {
	t.Helper()
	r, err := s.storageRow(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.openState(r)
	if err != nil {
		t.Fatal(err)
	}
	var tok struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal([]byte(st.Keys["token"]), &tok)
	return tok.RefreshToken
}

func touch(t *testing.T, s *Service, id string) error {
	t.Helper()
	r, err := s.storageRow(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.open(r)
	if err != nil {
		t.Fatal(err)
	}
	return s.touchStorage(t.Context(), v)
}

func TestStatefulTokenRotation(t *testing.T) {
	s, f, id := statefulTestStorage(t, true)
	ctx := t.Context()
	check := func(step string) {
		t.Helper()
		current, reused := f.state()
		if len(reused) > 0 {
			t.Fatalf("%s: refresh tokens used twice: %v", step, reused)
		}
		if got := storedRefresh(t, s, id); got != current {
			t.Fatalf("%s: database holds %s, provider expects %s", step, got, current)
		}
		r, _ := s.storageRow(ctx, id)
		if a := parseStatus(r).Auth; a != nil {
			t.Fatalf("%s: auth problem %+v", step, a)
		}
	}
	for i := range 3 {
		if err := touch(t, s, id); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		time.Sleep(1100 * time.Millisecond)
		check(fmt.Sprintf("sequential run %d", i))
	}

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Go(func() {
			r, _ := s.storageRow(ctx, id)
			v, _ := s.open(r)
			ctx, release, err := s.hold(ctx, v, 0, nil)
			if err != nil {
				errs <- err
				return
			}
			defer release()
			errs <- s.touchStorage(ctx, v)
			time.Sleep(1100 * time.Millisecond)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	check("parallel operations on a serial storage")

	if _, err := s.UpdateStorage(ctx, id, BackupStorageInput{Name: "cloud renamed", Kind: KindRclone, Provider: "test-oauth", Path: "folder"}); err != nil {
		t.Fatal(err)
	}
	if err := touch(t, s, id); err != nil {
		t.Fatal(err)
	}
	check("after an edit of the storage")

	removeState(s.stateFile(id))
	time.Sleep(1100 * time.Millisecond)
	if err := touch(t, s, id); err != nil {
		t.Fatal(err)
	}
	check("after the state file was lost")

	path := s.stateFile(id)
	stale, _ := os.ReadFile(path)
	time.Sleep(1100 * time.Millisecond)
	if err := touch(t, s, id); err != nil {
		t.Fatal(err)
	}
	check("before the crash")
	fresh, _ := os.ReadFile(path)
	_ = os.WriteFile(path+"123456789", fresh, 0o600)
	_ = os.WriteFile(path+".old987654321", stale, 0o600)
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(path+".old987654321", later, later)
	_ = os.WriteFile(path+"55555", []byte("[other]\ntoken = x\n"), 0o600)
	_ = os.Remove(path)
	time.Sleep(1100 * time.Millisecond)
	if err := touch(t, s, id); err != nil {
		t.Fatal(err)
	}
	check("after rclone died between moving the old config away and moving the new one in")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file %v %v", fi, err)
	}
	keys, _ := readSection(path, rclone.RemoteName(id))
	if len(keys) != 1 || keys["token"] == "" {
		t.Fatalf("the state file holds only state keys: %v", keys)
	}
}

func TestStatefulAuthFailure(t *testing.T) {
	s, f, id := statefulTestStorage(t, false)
	ctx := t.Context()
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: t.TempDir()}}, Storages: []string{id}, Notify: true, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	authFailures := func() []HealthFailure {
		t.Helper()
		hs, err := s.Health(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []HealthFailure
		for _, h := range hs {
			for _, fl := range h.Failures {
				if h.ID == set.ID && fl.Kind == "storage_auth" {
					out = append(out, fl)
				}
			}
		}
		return out
	}
	f.mu.Lock()
	f.refuse = true
	f.mu.Unlock()
	if err := touch(t, s, id); err == nil {
		t.Fatal("a refused token passed")
	}
	r, _ := s.storageRow(ctx, id)
	a := parseStatus(r).Auth
	if a == nil || !strings.Contains(a.Error, "invalid_grant") {
		t.Fatalf("auth status %+v", a)
	}
	if v := s.storageView(r, nil, nil); v.Auth == nil {
		t.Fatal("the API view hides the auth problem")
	}
	if fl := authFailures(); len(fl) != 1 || !strings.HasPrefix(fl[0].Error, "cloud: ") {
		t.Fatalf("health %+v", fl)
	}
	f.mu.Lock()
	f.refuse = false
	f.mu.Unlock()
	if err := touch(t, s, id); err != nil {
		t.Fatal(err)
	}
	r, _ = s.storageRow(ctx, id)
	if a := parseStatus(r).Auth; a != nil {
		t.Fatalf("auth stays after a good run: %+v", a)
	}
	if fl := authFailures(); len(fl) != 0 {
		t.Fatalf("health keeps %+v", fl)
	}
}

func TestRefreshTokensSkipsRecentlyUsed(t *testing.T) {
	s, f, id := statefulTestStorage(t, false)
	ctx := t.Context()
	if err := s.RefreshTokens(ctx, false); err != nil {
		t.Fatal(err)
	}
	first, _ := f.state()
	if first == "RT0" {
		t.Fatal("a storage never used was not refreshed")
	}
	if err := s.RefreshTokens(ctx, false); err != nil {
		t.Fatal(err)
	}
	if again, _ := f.state(); again != first {
		t.Fatal("a storage used just now was opened again")
	}
	now := time.Now().Add(8 * 24 * time.Hour)
	s.now = func() time.Time { return now }
	time.Sleep(1100 * time.Millisecond)
	if err := s.RefreshTokens(ctx, false); err != nil {
		t.Fatal(err)
	}
	if later, _ := f.state(); later == first {
		t.Fatal("a storage idle for 8 days was not refreshed")
	}
	if got := storedRefresh(t, s, id); got == first {
		t.Fatal("the refreshed token was not saved")
	}
}

func rotatingTestProviders(t *testing.T) {
	t.Helper()
	saved := providers
	t.Cleanup(func() { providers = saved })
	providers = append(append([]provider{}, saved...),
		provider{id: "test-rotating", name: "Rotating", group: GroupDrive, kind: KindRclone, backend: "webdav", pathHint: "folder", fields: []field{loc("url"), {name: "user"}}, connect: ConnectOAuth, serial: true, noPitr: true},
		provider{id: "test-steady", name: "Steady", group: GroupDrive, kind: KindRclone, backend: "webdav", pathHint: "folder", fields: []field{loc("url"), {name: "user"}}, connect: ConnectOAuth},
	)
}

func TestStateLifecycle(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.WriteFile(s.deps.Tools.Path(Rclone), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tok := `{"access_token":"a","refresh_token":"r1"}`
	mk := func(name, prov string) (string, storageView) {
		t.Helper()
		in := BackupStorageInput{Name: name, Kind: KindRclone, Provider: prov, Path: "folder", Options: map[string]string{"url": "https://" + name + ".example.com", "user": "u"}}
		if _, err := s.CreateStorage(ctx, in); fieldOf(err) != "connect" {
			t.Fatalf("created without a connection: %v", err)
		}
		in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": tok})
		st, err := s.CreateStorage(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateStorage(ctx, BackupStorageInput{Name: name + "2", Kind: in.Kind, Provider: prov, Path: in.Path, Options: in.Options, Connect: in.Connect}); !errors.Is(err, ErrConnectSession) {
			t.Fatalf("a connection was used twice: %v", err)
		}
		r, _ := s.storageRow(ctx, st.ID)
		v, _ := s.open(r)
		if err := s.ensureState(ctx, v); err != nil {
			t.Fatal(err)
		}
		return st.ID, v
	}
	rotID, _ := mk("rot", "test-rotating")
	steadyID, _ := mk("steady", "test-steady")
	stateOf := func(id string) storageState {
		t.Helper()
		r, _ := s.storageRow(ctx, id)
		st, err := s.openState(r)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	authOf := func(id string) *BackupStorageAuth {
		r, _ := s.storageRow(ctx, id)
		return parseStatus(r).Auth
	}
	invariants := func(step string) {
		t.Helper()
		for _, id := range []string{rotID, steadyID} {
			r, err := s.storageRow(ctx, id)
			if err != nil {
				continue
			}
			st, _ := s.openState(r)
			a := parseStatus(r).Auth
			_, ferr := os.Stat(s.stateFile(id))
			if (st.Epoch == "") != (a != nil && a.Reconnect) {
				t.Fatalf("%s: %s state %q with auth %+v", step, id, st.Epoch, a)
			}
			if st.Epoch == "" && ferr == nil {
				t.Fatalf("%s: %s keeps a state file without state", step, id)
			}
		}
	}

	file, complete, err := s.StorageAccessFile(ctx)
	if err != nil || !complete {
		t.Fatal(complete, err)
	}
	sections := string(file)
	steadySec := sections[strings.Index(sections, "# storage steady"):]
	rotSec := sections[strings.Index(sections, "# storage rot"):strings.Index(sections, "# storage steady")]
	if !strings.Contains(steadySec, "token = "+tok) {
		t.Fatalf("a steady token is missing from the export:\n%s", steadySec)
	}
	if strings.Contains(rotSec, "token =") || !strings.Contains(rotSec, "Connect the storage again") {
		t.Fatalf("a rotating token must not be exported:\n%s", rotSec)
	}
	if err := s.MarkStorageAccessExported(ctx); err != nil {
		t.Fatal(err)
	}
	staleBefore := s.StorageAccessState(ctx).Stale
	if err := s.saveState(ctx, steadyID, storageState{Epoch: stateOf(steadyID).Epoch, Keys: map[string]string{"token": "x"}}); err != nil {
		t.Fatal(err)
	}
	if s.StorageAccessState(ctx).Stale != staleBefore {
		t.Fatal("a token refresh made the export stale")
	}
	invariants("export")

	if _, err := s.UpdateStorage(ctx, rotID, BackupStorageInput{Name: "rot2", Kind: KindRclone, Provider: "test-rotating", Path: "other", Options: map[string]string{"url": "https://rot.example.com", "user": "v"}}); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(rotID); got.Keys["token"] != tok || authOf(rotID) != nil {
		t.Fatalf("an edit outside the account reset the sign-in: %+v %+v", got, authOf(rotID))
	}
	invariants("edit name, path and user")

	moved := BackupStorageInput{Name: "rot2", Kind: KindRclone, Provider: "test-rotating", Path: "other", Options: map[string]string{"url": "https://moved.example.com", "user": "v"}}
	if _, err := s.UpdateStorage(ctx, rotID, moved); fieldOf(err) != "connect" {
		t.Fatalf("moved the account without a connection: %v", err)
	}
	if r, _ := s.storageRow(ctx, rotID); !strings.Contains(r.Config, "rot.example.com") || stateOf(rotID).Keys["token"] != tok {
		t.Fatal("a refused edit changed the storage")
	}
	invariants("edit the account url without a connection")

	other := fakeConnect(t, s, BackupStorageInput{Name: "rot2", Kind: KindRclone, Provider: "test-rotating", Path: "other", Options: map[string]string{"url": "https://third.example.com", "user": "v"}}, rotID, map[string]string{"token": "t3"})
	moved.Connect = other
	if _, err := s.UpdateStorage(ctx, rotID, moved); fieldOf(err) != "connect" {
		t.Fatalf("a connection to another account was accepted: %v", err)
	}
	epoch := stateOf(rotID).Epoch
	tok2 := `{"access_token":"b","refresh_token":"r2"}`
	_ = s.updateStatus(ctx, rotID, func(st *storageStatus) { st.Auth = &BackupStorageAuth{Error: "invalid_grant", Reconnect: true} })
	moved.Connect = fakeConnect(t, s, moved, rotID, map[string]string{"token": tok2})
	if _, err := s.UpdateStorage(ctx, rotID, moved); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(rotID); got.Keys["token"] != tok2 || got.Epoch == epoch || authOf(rotID) != nil {
		t.Fatalf("connect again: %+v %+v", got, authOf(rotID))
	}
	r, _ := s.storageRow(ctx, rotID)
	rot, _ := s.open(r)
	if err := s.ensureState(ctx, rot); err != nil {
		t.Fatal(err)
	}
	if keys, _ := readSection(s.stateFile(rotID), rclone.RemoteName(rotID)); keys["token"] != tok2 {
		t.Fatalf("the new connection did not replace the state file: %v", keys)
	}
	invariants("connect again with the moved account")
	if err := markRotatingRestored(ctx, s.deps.Store.Q); err != nil {
		t.Fatal(err)
	}
	if a := authOf(rotID); a == nil || !a.Reconnect || !strings.Contains(a.Error, "restored") {
		t.Fatalf("restore left a rotating storage usable: %+v", a)
	}
	if authOf(steadyID) != nil || stateOf(steadyID).Epoch == "" {
		t.Fatal("restore reset a storage whose token does not rotate")
	}
	if err := s.ensureState(ctx, rot); !errors.Is(err, ErrReconnect) {
		t.Fatalf("after restore: %v", err)
	}
	if _, err := os.Stat(s.stateFile(rotID)); err != nil {
		t.Fatal("ensureState touched the state file of a storage waiting for a new connection")
	}
	removeState(s.stateFile(rotID))
	invariants("panel restore")
	if err := s.RefreshTokens(ctx, false); err != nil && strings.Contains(err.Error(), "rot2") {
		t.Fatalf("keepalive opened a storage waiting for a new connection: %v", err)
	}
	if h, _ := s.Health(ctx); len(h) != 0 {
		t.Fatalf("no sets, no findings: %+v", h)
	}

	_, release, err := s.hold(ctx, rot, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.DeleteStorage(ctx, rotID)
		done <- err
	}()
	if err := <-done; !errors.Is(err, ErrStorageBusy) {
		t.Fatalf("delete while an operation runs: %v", err)
	}
	release()
	if _, err := s.DeleteStorage(ctx, rotID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.connects.Load(other); ok {
		t.Fatal("delete kept a connection of the storage")
	}
	if _, err := s.DeleteStorage(ctx, steadyID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{rotID, steadyID} {
		if m, _ := filepath.Glob(s.stateFile(id) + "*"); len(m) > 0 {
			t.Fatalf("delete left %v", m)
		}
	}
}

func TestAuthFromBeforeReconnect(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	in := BackupStorageInput{Name: "r", Kind: KindRclone, Provider: "test-steady", Path: "p", Options: map[string]string{"url": "https://r.example.com"}}
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": "t1"})
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.storageRow(ctx, st.ID)
	v, _ := s.open(r)
	auth := func() *BackupStorageAuth {
		r, _ := s.storageRow(ctx, st.ID)
		return parseStatus(r).Auth
	}
	running := &tailBuffer{gen: s.authGen(st.ID)}
	running.buf.WriteString("couldn't fetch token: invalid_grant")
	in.Connect = fakeConnect(t, s, in, st.ID, map[string]string{"token": "t2"})
	if _, err := s.UpdateStorage(ctx, st.ID, in); err != nil {
		t.Fatal(err)
	}
	s.afterProcess(ctx, v, running, true)
	if a := auth(); a != nil {
		t.Fatalf("a process from before the new connection marked it bad: %+v", a)
	}
	late := &tailBuffer{gen: s.authGen(st.ID)}
	late.buf.WriteString("couldn't fetch token: invalid_grant")
	s.afterProcess(ctx, v, late, true)
	if a := auth(); a == nil {
		t.Fatal("a failure after the connection was ignored")
	}
	s.afterProcess(ctx, v, &tailBuffer{gen: s.authGen(st.ID)}, false)
	if a := auth(); a != nil {
		t.Fatalf("a success did not clear the failure: %+v", a)
	}
}

func TestStorageAccessUnreadableState(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	tok := `{"access_token":"a","refresh_token":"r1"}`
	in := BackupStorageInput{Name: "steady", Kind: KindRclone, Provider: "test-steady", Path: "folder", Options: map[string]string{"url": "https://steady.example.com", "user": "u"}}
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": tok})
	created, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.storageRow(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	good := r.State
	setState := func(state []byte) {
		t.Helper()
		if err := s.deps.Store.Q.SetBackupStorageState(ctx, db.SetBackupStorageStateParams{State: state, ID: created.ID}); err != nil {
			t.Fatal(err)
		}
	}
	export := func(step string, wantComplete bool) string {
		t.Helper()
		data, complete, err := s.StorageAccessFile(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if complete != wantComplete {
			t.Fatalf("%s: complete %v, want %v", step, complete, wantComplete)
		}
		if complete {
			if err := s.MarkStorageAccessExported(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return string(data)
	}
	const note = "# Sign-in state could not be read"
	if st := s.StorageAccessState(ctx); !st.Stale || st.ExportedAt != nil {
		t.Fatalf("created: %+v", st)
	}

	setState([]byte("not sealed"))
	if file := export("corrupt", false); !strings.Contains(file, note) || strings.Contains(file, "token =") {
		t.Fatalf("corrupt: an export without the state must say so:\n%s", file)
	}
	if st := s.StorageAccessState(ctx); !st.Stale || st.ExportedAt != nil {
		t.Fatalf("corrupt: an incomplete export cleared stale: %+v", st)
	}

	setState(good)
	if file := export("repaired", true); strings.Contains(file, note) || !strings.Contains(file, "token = "+tok) {
		t.Fatalf("repaired: the token is missing:\n%s", file)
	}
	done := s.StorageAccessState(ctx)
	if done.Stale || done.ExportedAt == nil {
		t.Fatalf("repaired: %+v", done)
	}

	setState([]byte("not sealed"))
	if file := export("corrupt again", false); !strings.Contains(file, note) {
		t.Fatalf("corrupt again: no note:\n%s", file)
	}
	if st := s.StorageAccessState(ctx); !st.Stale || st.ExportedAt == nil || !st.ExportedAt.Equal(*done.ExportedAt) {
		t.Fatalf("corrupt again: the sign-in must be connected again and saved, the last export stays: %+v, was %+v", st, done)
	}
}

func TestAccessNoteKeepsStateErrorOnOneLine(t *testing.T) {
	var b strings.Builder
	v := storageView{id: "st1", name: "drive", kind: KindRclone, cfg: storageConfig{Provider: "drive", Path: "backups"}}
	accessSection(&b, v, nil, false, errors.New("open state:\n  cipher: message authentication failed\r\nretry"))
	for line := range strings.Lines(b.String()) {
		if line = strings.TrimRight(line, "\n"); line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "[") && !strings.Contains(line, " = ") {
			t.Fatalf("the state error broke out of its comment: %q in\n%s", line, b.String())
		}
	}
	if !strings.Contains(b.String(), "(open state: cipher: message authentication failed retry)") {
		t.Fatalf("the note lost the error:\n%s", b.String())
	}
}

func TestStorageAccessNewSignInNeedsSaving(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	in := BackupStorageInput{Name: "steady", Kind: KindRclone, Provider: "test-steady", Path: "folder", Options: map[string]string{"url": "https://steady.example.com", "user": "u"}}
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": `{"access_token":"a","refresh_token":"r1"}`})
	created, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, complete, err := s.StorageAccessFile(ctx); err != nil || !complete {
		t.Fatalf("export: %v %v", complete, err)
	}
	if err := s.MarkStorageAccessExported(ctx); err != nil {
		t.Fatal(err)
	}
	if st := s.StorageAccessState(ctx); st.Stale {
		t.Fatalf("after saving: %+v", st)
	}
	if err := s.saveState(ctx, created.ID, storageState{Epoch: newEpoch(), Keys: map[string]string{"token": `{"access_token":"b","refresh_token":"r2"}`}, At: s.now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if st := s.StorageAccessState(ctx); !st.Stale {
		t.Fatalf("a new sign-in left the saved access current: %+v", st)
	}
}
