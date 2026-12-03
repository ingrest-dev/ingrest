package backups

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func asCaller(ctx context.Context, session string) context.Context {
	return auth.WithPrincipal(ctx, &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: session})
}

func TestConnectWizard(t *testing.T) {
	if os.Getenv("INGREST_TEST_RESTIC") == "" {
		t.Skip("set INGREST_TEST_RESTIC")
	}
	s, f, _ := statefulTestStorage(t, true)
	if err := os.Symlink(os.Getenv("INGREST_TEST_RESTIC"), s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	ctx := asCaller(t.Context(), "s1")
	in := BackupStorageInput{Name: "wizard", Kind: KindRclone, Provider: "test-oauth", Path: "folder"}
	noReuse := func(step string) {
		t.Helper()
		if _, reused := f.state(); len(reused) > 0 {
			t.Fatalf("%s: refresh tokens used twice: %v", step, reused)
		}
	}

	step, err := s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: in})
	if err != nil {
		t.Fatal(err)
	}
	q := step.Question
	if step.Done || q == nil || q.Name != "config_verification_code" || !strings.Contains(q.Link, "client_id=cid") {
		t.Fatalf("first step %+v %+v", step, q)
	}
	if _, err := s.AnswerConnect(asCaller(t.Context(), "s2"), step.Session, BackupStorageConnectAnswer{Answer: "good-code"}); !errors.Is(err, ErrConnectSession) {
		t.Fatalf("another caller answered: %v", err)
	}
	bad, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "bad-code"})
	if err != nil {
		t.Fatal(err)
	}
	if bad.Done || bad.Error == "" || bad.Question == nil || bad.Question.Name != q.Name {
		t.Fatalf("a bad code: %+v", bad)
	}
	in.Connect = step.Session
	if _, err := s.CreateStorage(ctx, in); fieldOf(err) != "connect" {
		t.Fatalf("created before the connection finished: %v", err)
	}
	done, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "good-code"})
	if err != nil || !done.Done {
		t.Fatalf("good code: %+v %v", done, err)
	}
	noReuse("connect")
	if _, err := s.TestStorage(ctx, in); err != nil {
		t.Fatal(err)
	}
	noReuse("test with the connection")
	if _, err := s.TestStorage(ctx, in); err != nil {
		t.Fatal(err)
	}
	noReuse("second test with the connection")
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := f.state(); storedRefresh(t, s, st.ID) != cur {
		t.Fatalf("created storage holds %s, provider expects %s", storedRefresh(t, s, st.ID), cur)
	}
	if entries, _ := os.ReadDir(s.connectDir()); len(entries) != 0 {
		t.Fatalf("a used connection left files: %v", entries)
	}
	if err := touch(t, s, st.ID); err != nil {
		t.Fatal(err)
	}
	noReuse("first use")

	step, err = s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: in, Storage: st.ID})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "good-code"}); err != nil || !done.Done {
		t.Fatalf("reconnect: %+v %v", done, err)
	}
	in.Connect = step.Session
	if _, err := s.TestStoredStorage(ctx, st.ID, in); err != nil {
		t.Fatal(err)
	}
	if sess, ok := s.connects.Load(step.Session); !ok {
		t.Fatal("the stored test dropped the session")
	} else if left, _ := filepath.Glob(filepath.Join(sess.(*connectSession).dir, "probe-*")); len(left) != 0 {
		t.Fatalf("the stored test left %v", left)
	}
	if _, err := s.UpdateStorage(ctx, st.ID, in); err != nil {
		t.Fatal(err)
	}
	if cur, _ := f.state(); storedRefresh(t, s, st.ID) != cur {
		t.Fatalf("reconnected storage holds %s, provider expects %s", storedRefresh(t, s, st.ID), cur)
	}
	if err := touch(t, s, st.ID); err != nil {
		t.Fatal(err)
	}
	noReuse("after reconnect")
}

func TestConnectDriveCommand(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RCLONE")
	if bin == "" {
		t.Skip("set INGREST_TEST_RCLONE")
	}
	saved, savedCheck := providers, rcloneConnectRun
	t.Cleanup(func() { providers, rcloneConnectRun = saved, savedCheck })
	rcloneConnectRun = func(*Service, context.Context, *connectSession) error { return nil }
	providers = append(append([]provider{}, saved...), provider{
		id: "test-drive", name: "Drive", group: GroupDrive, kind: KindRclone, backend: "drive", pathHint: "folder", connect: ConnectOAuth,
		fixed: map[string]string{"client_id": "cid.apps.googleusercontent.com", "client_secret": "csecret", "scope": "drive"},
	})
	s := newTestService(t)
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.Symlink(bin, s.deps.Tools.Path(Rclone)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	in := BackupStorageInput{Name: "drive", Kind: KindRclone, Provider: "test-drive", Path: "backups"}
	step, err := s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: in})
	if err != nil {
		t.Fatal(err)
	}
	if q := step.Question; q == nil || q.Name != "config_token" || !strings.HasPrefix(q.Command, `rclone authorize "drive" "`) {
		t.Fatalf("token step %+v", step.Question)
	}
	tok := `{"access_token":"ya29.x","token_type":"Bearer","refresh_token":"1//r","expiry":"2030-01-01T00:00:00Z"}`
	step, err = s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: tok})
	if err != nil {
		t.Fatal(err)
	}
	if q := step.Question; q == nil || q.Name != "config_change_team_drive" || len(q.Choices) != 2 {
		t.Fatalf("shared drive step %+v", step.Question)
	}
	step, err = s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "false"})
	if err != nil || !step.Done {
		t.Fatalf("done %+v %v", step, err)
	}
	in.Connect = step.Session
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.storageRow(ctx, st.ID)
	state, _ := s.openState(r)
	if len(state.Keys) != 1 || state.Keys["token"] != tok {
		t.Fatalf("state keys %v", state.Keys)
	}
}

func TestConnectRefusesOtherOptions(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	saved := rcloneConfigRun
	t.Cleanup(func() { rcloneConfigRun = saved })
	var answers []string
	script := []string{"config_is_local", "config_fs_advanced", "config_code", "pass_command"}
	rcloneConfigRun = func(_ *Service, _ context.Context, _ *connectSession, cont bool, answer string) (rcloneQuestion, error) {
		if cont {
			answers = append(answers, answer)
		}
		var q rcloneQuestion
		q.State = "s"
		q.Option = &struct {
			Name       string
			Help       string
			Type       string
			DefaultStr string
			Required   bool
			IsPassword bool
			Exclusive  bool
			Examples   []struct{ Value, Help string }
		}{Name: script[len(answers)], Help: "Open https://example.com/auth?x=1 then paste"}
		return q, nil
	}
	ctx := t.Context()
	in := BackupStorageConnectInput{BackupStorageInput: BackupStorageInput{Name: "r", Kind: KindRclone, Provider: "test-rotating", Path: "p", Options: map[string]string{"url": "https://r.example.com"}}}
	step, err := s.StartConnect(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(answers, ",") != "false,false" || step.Question.Name != "config_code" || step.Question.Link != "https://example.com/auth?x=1" {
		t.Fatalf("auto answers %v, step %+v", answers, step.Question)
	}
	if _, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "x"}); err == nil || !strings.Contains(err.Error(), "pass_command") {
		t.Fatalf("a question outside config_* went on: %v", err)
	}
	if _, err := s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: BackupStorageInput{Name: "w", Kind: KindRclone, Provider: "webdav", Path: "p", Options: map[string]string{"url": "https://w.example.com"}}}); fieldOf(err) != "provider" {
		t.Fatalf("connect for a provider without sign-in: %v", err)
	}
}

func TestConnectSessionClaims(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	in := BackupStorageInput{Name: "r", Kind: KindRclone, Provider: "test-rotating", Path: "p", Options: map[string]string{"url": "https://r.example.com"}}
	keys := map[string]string{"token": "t1"}

	in.Connect = fakeConnect(t, s, in, "", keys)
	v, err := s.connectView(ctx, BackupStorageConnectInput{BackupStorageInput: in})
	if err != nil {
		t.Fatal(err)
	}
	_, unprobe, err := s.connectFor(ctx, in, "", v, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStorage(ctx, in); fieldOf(err) != "connect" {
		t.Fatalf("saved while a test used the connection: %v", err)
	}
	unprobe()

	other := in
	other.Name = "taken"
	other.Connect = fakeConnect(t, s, other, "", map[string]string{"token": "t0"})
	if _, err := s.CreateStorage(ctx, other); err != nil {
		t.Fatal(err)
	}
	dup := in
	dup.Name = "taken"
	if _, err := s.CreateStorage(ctx, dup); err == nil {
		t.Fatal("a duplicate name was saved")
	}

	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			next := in
			next.Name = fmt.Sprintf("r%d", i)
			_, err := s.CreateStorage(ctx, next)
			results <- err
		})
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrConnectSession):
			t.Fatalf("parallel create: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("one connection made %d storages", ok)
	}

	saved := rcloneConfigRun
	t.Cleanup(func() { rcloneConfigRun = saved })
	rcloneConfigRun = func(_ *Service, _ context.Context, _ *connectSession, _ bool, _ string) (rcloneQuestion, error) {
		var q rcloneQuestion
		q.State = "s"
		q.Option = &struct {
			Name       string
			Help       string
			Type       string
			DefaultStr string
			Required   bool
			IsPassword bool
			Exclusive  bool
			Examples   []struct{ Value, Help string }
		}{Name: "config_code"}
		return q, nil
	}
	orphan := filepath.Join(s.connectDir(), "left-from-a-restart")
	_ = os.MkdirAll(orphan, 0o700)
	_ = os.WriteFile(filepath.Join(orphan, "rclone.conf"), []byte("[igconnect]\nclient_secret = s\n"), 0o600)
	start := BackupStorageConnectInput{BackupStorageInput: in}
	start.Connect = ""
	first, err := s.StartConnect(asCaller(ctx, "a"), start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("a directory without a session stays: %v", err)
	}
	second, err := s.StartConnect(asCaller(ctx, "a"), start)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerConnect(asCaller(ctx, "a"), first.Session, BackupStorageConnectAnswer{Answer: "x"}); !errors.Is(err, ErrConnectSession) {
		t.Fatalf("a restarted wizard left the old session open: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.connectDir(), first.Session)); !os.IsNotExist(err) {
		t.Fatalf("the old session keeps its files: %v", err)
	}
	for i := range connectPerOwner {
		c := &connectSession{id: fmt.Sprintf("busy%d", i), owner: "session:a", storage: "other", claimed: true, expires: s.now().Add(connectTTL)}
		s.connects.Store(c.id, c)
	}
	if _, err := s.StartConnect(asCaller(ctx, "a"), start); !errors.Is(err, ErrBusy) {
		t.Fatalf("one caller opened more sessions than allowed: %v", err)
	}
	if _, err := s.StartConnect(asCaller(ctx, "b"), start); err != nil {
		t.Fatalf("another caller is blocked: %v", err)
	}
	if _, err := s.AnswerConnect(asCaller(ctx, "a"), second.Session, BackupStorageConnectAnswer{Answer: "x"}); err != nil {
		t.Fatalf("a refused start closed the running session: %v", err)
	}
}

func TestConnectErrorKeepsQuestionState(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := asCaller(t.Context(), "a")
	type call struct {
		state  string
		cont   bool
		answer string
	}
	var calls []call
	replies := []func() rcloneQuestion{
		func() rcloneQuestion { return askQ("st-code", "config_code") },
		func() rcloneQuestion { return rcloneQuestion{State: "st-broken", Error: "the code is wrong"} },
		func() rcloneQuestion { return rcloneQuestion{Error: "still wrong"} },
		func() rcloneQuestion { return askQ("st-team", "config_team") },
	}
	saved := rcloneConfigRun
	t.Cleanup(func() { rcloneConfigRun = saved })
	rcloneConfigRun = func(_ *Service, _ context.Context, c *connectSession, cont bool, answer string) (rcloneQuestion, error) {
		calls = append(calls, call{c.state, cont, answer})
		next := replies[0]
		replies = replies[1:]
		return next(), nil
	}
	in := BackupStorageInput{Name: "r", Kind: KindRclone, Provider: "test-steady", Path: "p", Options: map[string]string{"url": "https://r.example.com"}}
	step, err := s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: in})
	if err != nil || step.Question == nil || step.Question.Name != "config_code" {
		t.Fatalf("start: %+v %v", step, err)
	}
	session := func() *connectSession {
		v, _ := s.connects.Load(step.Session)
		return v.(*connectSession)
	}
	invariants := func(name, wantQ string) {
		t.Helper()
		c := session()
		if c.state != "st-code" && wantQ == "config_code" {
			t.Fatalf("%s: state %q after the code question", name, c.state)
		}
		if c.question == nil || c.question.Name != wantQ {
			t.Fatalf("%s: question %+v", name, c.question)
		}
		if c.done {
			t.Fatalf("%s: done too early", name)
		}
	}
	invariants("start", "config_code")
	for i, answer := range []string{"bad1", "bad2"} {
		got, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: answer})
		if err != nil || got.Question == nil || got.Question.Name != "config_code" || got.Error == "" {
			t.Fatalf("answer %d: %+v %v", i, got, err)
		}
		invariants(answer, "config_code")
	}
	got, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "good"})
	if err != nil || got.Question == nil || got.Question.Name != "config_team" {
		t.Fatalf("good answer: %+v %v", got, err)
	}
	if session().state != "st-team" {
		t.Fatalf("state after the next question: %q", session().state)
	}
	want := []call{{"", false, ""}, {"st-code", true, "bad1"}, {"st-code", true, "bad2"}, {"st-code", true, "good"}}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("rclone saw %v, want %v", calls, want)
	}
}

func askQ(state, name string) rcloneQuestion {
	var q rcloneQuestion
	q.State = state
	q.Option = &struct {
		Name       string
		Help       string
		Type       string
		DefaultStr string
		Required   bool
		IsPassword bool
		Exclusive  bool
		Examples   []struct{ Value, Help string }
	}{Name: name}
	return q
}

func TestCreateRollsBackFailedConnect(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	in := BackupStorageInput{Name: "r", Kind: KindRclone, Provider: "test-steady", Path: "p", Options: map[string]string{"url": "https://r.example.com"}}
	exec := func(q string) {
		t.Helper()
		if _, err := s.deps.Store.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	invariants := func(step string, want int) {
		t.Helper()
		list, err := s.Storages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, st := range list {
			if st.Name == "r" {
				n++
				if st.Auth != nil {
					t.Fatalf("%s: auth %+v", step, st.Auth)
				}
			}
		}
		if n != want {
			t.Fatalf("%s: %d storages named r, want %d", step, n, want)
		}
		entries, _ := os.ReadDir(s.backupsDir("rclone"))
		if want == 0 && len(entries) != 0 {
			t.Fatalf("%s: state files %v", step, entries)
		}
	}

	exec("CREATE TRIGGER fail_state BEFORE UPDATE OF state ON backup_storages BEGIN SELECT RAISE(ABORT, 'state write failed'); END")
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": "t1"})
	if _, err := s.CreateStorage(ctx, in); err == nil || !strings.Contains(err.Error(), "state write failed") {
		t.Fatalf("create with a failing state write: %v", err)
	}
	invariants("failed create", 0)
	if _, err := s.CreateStorage(ctx, in); !errors.Is(err, ErrConnectSession) {
		t.Fatalf("the failed session was reused: %v", err)
	}
	invariants("reuse", 0)

	exec("DROP TRIGGER fail_state")
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": "t2"})
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatalf("create after the failure: %v", err)
	}
	invariants("created", 1)
	r, _ := s.storageRow(ctx, st.ID)
	if state, err := s.openState(r); err != nil || state.Keys["token"] != "t2" {
		t.Fatalf("stored state %+v %v", state, err)
	}
}

func TestUpdateRestoresFailedConnect(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := t.Context()
	exec := func(q string) {
		t.Helper()
		if _, err := s.deps.Store.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	input := func(name, host string) BackupStorageInput {
		return BackupStorageInput{Name: name, Kind: KindRclone, Provider: "test-steady", Path: "p", Options: map[string]string{"url": "https://" + host + ".example.com", "user": "u"}}
	}
	in := input("r", "first")
	in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": "t1"})
	created, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := created.ID
	check := func(step, name, host, token string) {
		t.Helper()
		r, err := s.storageRow(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.open(r)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		state, err := s.openState(r)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if r.Name != name || v.cfg.Options["url"] != "https://"+host+".example.com" || state.Keys["token"] != token {
			t.Fatalf("%s: storage %s at %s with token %q, want %s at %s with %q", step, r.Name, v.cfg.Options["url"], state.Keys["token"], name, host, token)
		}
		if a := parseStatus(r).Auth; a != nil {
			t.Fatalf("%s: auth %+v", step, a)
		}
	}
	check("created", "r", "first", "t1")
	before, _ := s.storageRow(ctx, id)

	exec("CREATE TRIGGER fail_state BEFORE UPDATE OF state ON backup_storages BEGIN SELECT RAISE(ABORT, 'state write failed'); END")
	moved := input("r2", "second")
	moved.Connect = fakeConnect(t, s, moved, id, map[string]string{"token": "t2"})
	if _, err := s.UpdateStorage(ctx, id, moved); err == nil || !strings.Contains(err.Error(), "state write failed") {
		t.Fatalf("update with a failing state write: %v", err)
	}
	check("failed update", "r", "first", "t1")
	if r, _ := s.storageRow(ctx, id); !r.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("failed update moved updated_at from %v to %v", before.UpdatedAt, r.UpdatedAt)
	}
	if _, err := s.UpdateStorage(ctx, id, moved); !errors.Is(err, ErrConnectSession) {
		t.Fatalf("the failed session was reused: %v", err)
	}
	check("reuse", "r", "first", "t1")

	renamed := input("r3", "first")
	if _, err := s.UpdateStorage(ctx, id, renamed); err != nil {
		t.Fatalf("edit outside the account after the failure: %v", err)
	}
	check("rename", "r3", "first", "t1")

	exec("DROP TRIGGER fail_state")
	moved.Connect = fakeConnect(t, s, moved, id, map[string]string{"token": "t3"})
	if _, err := s.UpdateStorage(ctx, id, moved); err != nil {
		t.Fatalf("update after the failure: %v", err)
	}
	check("updated", "r2", "second", "t3")
}

func TestProbeLeavesNoEntries(t *testing.T) {
	if os.Getenv("INGREST_TEST_RESTIC") == "" {
		t.Skip("set INGREST_TEST_RESTIC")
	}
	s, _, _ := statefulTestStorage(t, true)
	if err := os.Symlink(os.Getenv("INGREST_TEST_RESTIC"), s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	in := BackupStorageInput{Name: "probe", Kind: KindRclone, Provider: "test-oauth", Path: "folder"}
	token := `{"access_token":"AT0","token_type":"Bearer","refresh_token":"RT0","expiry":"2099-01-01T00:00:00Z"}`
	for i := range 3 {
		in.Connect = fakeConnect(t, s, in, "", map[string]string{"token": token})
		sess, ok := s.connects.Load(in.Connect)
		if !ok {
			t.Fatalf("probe %d: no session %s", i, in.Connect)
		}
		if _, err := s.TestStorage(ctx, in); err != nil {
			t.Fatalf("probe %d: %v", i, err)
		}
		if left, _ := filepath.Glob(filepath.Join(sess.(*connectSession).dir, "probe-*")); len(left) != 0 {
			t.Errorf("probe %d left %v", i, left)
		}
		for name, m := range map[string]*sync.Map{"sems": &s.sems, "usedAt": &s.usedAt, "connGen": &s.connGen} {
			m.Range(func(k, _ any) bool {
				if strings.HasPrefix(k.(string), probePrefix) {
					t.Errorf("probe %d: %s keeps %v", i, name, k)
				}
				return true
			})
		}
	}
}

func TestHealthJoinsStorageAuth(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	var ids []string
	for _, name := range []string{"one", "two", "three"} {
		st, err := s.CreateStorage(ctx, BackupStorageInput{Name: name, Kind: KindLocal, Path: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, st.ID)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: t.TempDir()}}, Storages: ids, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	auth := func(want ...string) {
		t.Helper()
		hs, err := s.Health(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []HealthFailure
		for _, h := range hs {
			for _, fl := range h.Failures {
				if h.ID == set.ID && fl.Kind == "storage_auth" {
					got = append(got, fl)
				}
			}
		}
		if len(want) == 0 {
			if len(got) != 0 {
				t.Fatalf("auth failures %+v", got)
			}
			return
		}
		if len(got) != 1 {
			t.Fatalf("want one joined failure, got %+v", got)
		}
		for _, w := range want {
			if !strings.Contains(got[0].Error, w) {
				t.Fatalf("%q misses %q", got[0].Error, w)
			}
		}
	}
	setAuth := func(i int, msg string) {
		t.Helper()
		err := s.updateStatus(ctx, ids[i], func(st *storageStatus) {
			if msg == "" {
				st.Auth = nil
				return
			}
			st.Auth = &BackupStorageAuth{Error: msg, At: s.now().UTC()}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	auth()
	setAuth(0, "token expired")
	auth("one: token expired")
	setAuth(2, "invalid_grant")
	auth("one: token expired", "three: invalid_grant")
	setAuth(0, "")
	auth("three: invalid_grant")

	rename := func(from, to string) {
		t.Helper()
		if _, err := s.deps.Store.DB.ExecContext(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("backup_runs", "backup_runs_x")
	if hs, err := s.Health(ctx); err == nil {
		t.Fatalf("health without the runs reports %+v as complete", hs)
	}
	rename("backup_runs_x", "backup_runs")
	auth("three: invalid_grant")
	if _, err := s.deps.Store.DB.ExecContext(ctx, "ALTER TABLE backup_storages RENAME TO backup_storages_x"); err != nil {
		t.Fatal(err)
	}
	if hs, err := s.Health(ctx); err == nil {
		t.Fatalf("health without the storage list reports %+v as complete", hs)
	}
}

func TestConnectErrorAfterAutoAnswerKeepsQuestionState(t *testing.T) {
	rotatingTestProviders(t)
	s := newTestService(t)
	ctx := asCaller(t.Context(), "a")
	var states []string
	replies := []rcloneQuestion{
		askQ("st-code", "config_code"),
		askQ("st-auto", "config_is_local"),
		{Error: "the code is wrong"},
		askQ("st-auto", "config_is_local"),
		{State: "st-auto2"},
		askQ("st-team", "config_team"),
	}
	saved := rcloneConfigRun
	t.Cleanup(func() { rcloneConfigRun = saved })
	rcloneConfigRun = func(_ *Service, _ context.Context, c *connectSession, _ bool, _ string) (rcloneQuestion, error) {
		states = append(states, c.state)
		next := replies[0]
		replies = replies[1:]
		if next.State == "st-auto2" {
			return rcloneQuestion{}, errors.New("rclone config: boom")
		}
		return next, nil
	}
	in := BackupStorageInput{Name: "r", Kind: KindRclone, Provider: "test-steady", Path: "p", Options: map[string]string{"url": "https://r.example.com"}}
	step, err := s.StartConnect(ctx, BackupStorageConnectInput{BackupStorageInput: in})
	if err != nil || step.Question == nil {
		t.Fatalf("start: %+v %v", step, err)
	}
	state := func() string {
		v, _ := s.connects.Load(step.Session)
		return v.(*connectSession).state
	}
	got, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "bad"})
	if err != nil || got.Question == nil || got.Question.Name != "config_code" || got.Error == "" {
		t.Fatalf("bad answer: %+v %v", got, err)
	}
	if state() != "st-code" {
		t.Fatalf("state after a failed auto answer: %q", state())
	}
	if _, err := s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "bad2"}); err == nil {
		t.Fatal("a failing rclone step returned no error")
	}
	if state() != "st-code" {
		t.Fatalf("state after a failing rclone step: %q", state())
	}
	got, err = s.AnswerConnect(ctx, step.Session, BackupStorageConnectAnswer{Answer: "good"})
	if err != nil || got.Question == nil || got.Question.Name != "config_team" {
		t.Fatalf("good answer: %+v %v", got, err)
	}
	want := []string{"", "st-code", "st-auto", "st-code", "st-auto", "st-code"}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Fatalf("rclone saw states %v, want %v", states, want)
	}
}
