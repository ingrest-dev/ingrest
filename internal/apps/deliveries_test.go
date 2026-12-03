package apps

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/httpx/httpxtest"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func checkDeliveries(t *testing.T, step string, list []HookDelivery) {
	t.Helper()
	if len(list) > KeepDeliveries {
		t.Fatalf("%s: %d deliveries kept", step, len(list))
	}
	seen := map[string]bool{}
	for i, d := range list {
		if seen[d.ID] {
			t.Fatalf("%s: duplicate %s", step, d.ID)
		}
		seen[d.ID] = true
		if i > 0 && list[i-1].ID < d.ID {
			t.Fatalf("%s: not newest first at %d", step, i)
		}
		ok := false
		switch d.Status {
		case "queued", "ignored", "ok":
			ok = d.Code == http.StatusAccepted
		case "refused":
			ok = d.Code >= 400 && d.Code < 500
		case "failed":
			ok = d.Code >= 500
		}
		if !ok {
			t.Fatalf("%s: status %q with code %d", step, d.Status, d.Code)
		}
	}
}

func TestWebhookDeliverySequence(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	key2, _, _ := svc.CreateKey(ctx)
	other, err := svc.Create(ctx, AppInput{Name: "blog", Spec: validSpec(), KeyID: key2})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := svc.WebhookSecret(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(body string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	send := func(id, body string, hdr map[string]string) (int, bool) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+id, strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		aborted := httpxtest.Aborted(http.HandlerFunc(svc.HookHandler), w, r)
		return w.Code, aborted
	}
	list := func(step string, want int) []HookDelivery {
		t.Helper()
		got, err := svc.Deliveries(ctx, a.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		checkDeliveries(t, step, got)
		var rows int
		if err := svc.deps.Store.DB.QueryRowContext(ctx, "SELECT count(*) FROM hook_deliveries WHERE app_id = ?", a.ID).Scan(&rows); err != nil || rows != len(got) {
			t.Fatalf("%s: %d rows stored, %d listed %v", step, rows, len(got), err)
		}
		if len(got) != want {
			t.Fatalf("%s: %d deliveries, want %d", step, len(got), want)
		}
		if others, _ := svc.Deliveries(ctx, other.ID, 0); len(others) != 0 {
			t.Fatalf("%s: deliveries leaked to another app: %+v", step, others)
		}
		return got
	}

	list("fresh", 0)

	if code, _ := send(a.ID, `{"zen":"x"}`, map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": "sha256=00", "X-GitHub-Delivery": "d-1"}); code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d", code)
	}
	got := list("bad signature", 1)
	if d := got[0]; d.Status != "refused" || d.Source != "github" || d.Event != "ping" || d.Delivery != "d-1" || d.Reason != "invalid signature" {
		t.Fatalf("bad signature recorded as %+v", d)
	}

	body := `{"zen":"y"}`
	if code, _ := send(a.ID, body, map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": sign(body)}); code != http.StatusAccepted {
		t.Fatalf("ping: %d", code)
	}
	if d := list("ping", 2)[0]; d.Status != "ok" || d.Reason != "pong" {
		t.Fatalf("ping recorded as %+v", d)
	}

	push := `{"ref":"refs/heads/dev","after":"1111111111111111111111111111111111111111"}`
	if code, _ := send(a.ID, push, map[string]string{"X-Ingrest-Token": secret}); code != http.StatusAccepted {
		t.Fatalf("push to dev: %d", code)
	}
	if d := list("push to another branch", 3)[0]; d.Status != "ignored" || d.Source != "token" || d.Reason != "push to refs/heads/dev" {
		t.Fatalf("push recorded as %+v", d)
	}

	if _, aborted := send("0190aaaa-0000-7000-8000-000000000000", body, nil); !aborted {
		t.Fatal("unknown hook answered")
	}
	list("unknown hook", 3)

	if code, _ := send(a.ID, strings.Repeat("x", MaxHookBody+1), map[string]string{"X-Gitlab-Event": "Push Hook"}); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large payload: %d", code)
	}
	if d := list("large payload", 4)[0]; d.Status != "refused" || d.Source != "gitlab" {
		t.Fatalf("large payload recorded as %+v", d)
	}

	for i := range KeepDeliveries + 5 {
		if code, _ := send(a.ID, body, map[string]string{"X-GitHub-Event": "ping", "X-Hub-Signature-256": sign(body)}); code != http.StatusAccepted {
			t.Fatalf("ping %d: %d", i, code)
		}
	}
	for _, d := range list("over the limit", KeepDeliveries) {
		if d.Status != "ok" {
			t.Fatalf("an old delivery outlived newer ones: %+v", d)
		}
	}

	gone, stop := context.WithCancel(ctx)
	stop()
	r := httptest.NewRequestWithContext(gone, http.MethodPost, WebhookPath+a.ID, strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", "ping")
	r.Header.Set("X-Hub-Signature-256", sign(body))
	w := httptest.NewRecorder()
	svc.HookHandler(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("a delivery whose sender gave up: %d %s", w.Code, w.Body)
	}
	if d := list("sender gave up", KeepDeliveries)[0]; d.Status != "ok" || d.Reason != "pong" {
		t.Fatalf("a delivery whose sender gave up recorded as %+v", d)
	}

	if err := svc.deps.Store.Q.DeleteApp(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	left, err := ListDeliveries(ctx, svc.deps.Store.Q, DeliveryTarget{App: a.ID}, 0)
	if err != nil || len(left) != 0 {
		t.Fatalf("deliveries of a deleted app: %d %v", len(left), err)
	}
}

func TestWebhookTestPing(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(svc.HookHandler))
	t.Cleanup(srv.Close)

	res, err := svc.TestWebhook(ctx, a.ID, srv.URL+WebhookPath+a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "delivered" || res.Code != http.StatusAccepted || res.Result == nil || res.Result.Reason != "pong" || res.TLSError == "" {
		t.Fatalf("test ping %+v", res)
	}
	got, err := svc.Deliveries(ctx, a.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkDeliveries(t, "test ping", got)
	if len(got) != 1 || got[0].Source != "test" || got[0].Status != "ok" {
		t.Fatalf("test ping recorded as %+v", got)
	}

	if _, err := svc.RotateWebhookSecret(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.TestWebhook(ctx, a.ID, srv.URL+"/hooks/node/n1"+WebhookPath+a.ID); err != nil || res.Outcome != "closed" {
		t.Fatalf("a path the server does not route: %+v %v", res, err)
	}

	closed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { httpx.Deny(w, r) }))
	t.Cleanup(closed.Close)
	if res, err := svc.TestWebhook(ctx, a.ID, closed.URL+WebhookPath+a.ID); err != nil || res.Outcome != "closed" {
		t.Fatalf("silent close: %+v %v", res, err)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	addr := gone.URL
	gone.Close()
	if res, err := svc.TestWebhook(ctx, a.ID, addr+WebhookPath+a.ID); err != nil || res.Outcome != "unreachable" {
		t.Fatalf("nothing listening: %+v %v", res, err)
	}

	for _, bad := range []string{
		"ftp://x" + WebhookPath + a.ID,
		"https://u:p@x" + WebhookPath + a.ID,
		"https://x" + WebhookPath + a.ID + "?token=1",
		"https://x/other" + WebhookPath + a.ID,
		"https://x/hooks/node/a/b" + WebhookPath + a.ID,
		"https://x" + WebhookPath + "0190aaaa-0000-7000-8000-000000000000",
		"https://x/",
	} {
		if _, err := svc.TestWebhook(ctx, a.ID, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestPreviewDeliveriesReachTheHookOwner(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	svc.runner = jobs.NewRunner(svc.deps.Store, events.NewBroker(), 1)
	svc.runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(context.Context, *jobs.Run) (any, error) { return nil, nil }})
	keyID, _, _ := svc.CreateKey(ctx)
	sp := validSpec()
	sp.Preview = &AppPreview{Enabled: true, Domain: "preview.example.com", Branches: []string{"main"}}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: sp, KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := svc.WebhookSecret(ctx, a.ID)
	send := func(body []byte) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, bytes.NewReader(body))
		r.Header.Set("X-GitHub-Event", "pull_request")
		r.Header.Set("X-Hub-Signature-256", "sha256="+sign(secret, body))
		w := httptest.NewRecorder()
		svc.HookHandler(w, r)
		if w.Code != http.StatusAccepted {
			t.Fatalf("code %d %s", w.Code, w.Body)
		}
	}
	reasons := func(id string) []string {
		t.Helper()
		got, err := svc.Deliveries(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		checkDeliveries(t, id, got)
		var out []string
		for _, d := range got {
			out = append(out, d.Status+" "+d.Reason)
		}
		return out
	}
	send(pullInto("opened", 4, "main", strings.Repeat("a", 40)))
	send(pullInto("opened", 5, "dev", strings.Repeat("b", 40)))
	preview, err := svc.deps.Store.Q.GetPreviewApp(ctx, db.GetPreviewAppParams{ParentID: a.ID, PreviewNumber: 4})
	if err != nil {
		t.Fatal(err)
	}
	if got := reasons(a.ID); !slices.Equal(got, []string{"ignored pull requests into dev get no preview", "queued preview of #4"}) {
		t.Fatalf("hook owner log %q", got)
	}
	if got := reasons(preview.ID); !slices.Equal(got, []string{"queued preview of #4"}) {
		t.Fatalf("preview log %q", got)
	}
}

func TestHookTestsLeaveNoIdleConnections(t *testing.T) {
	for _, tlsOn := range []bool{false, true} {
		var mu sync.Mutex
		open := map[net.Conn]bool{}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}))
		srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
			mu.Lock()
			defer mu.Unlock()
			switch s {
			case http.StateNew:
				open[c] = true
			case http.StateClosed, http.StateHijacked:
				delete(open, c)
			}
		}
		if tlsOn {
			srv.StartTLS()
		} else {
			srv.Start()
		}
		t.Cleanup(srv.Close)
		u, err := url.Parse(srv.URL + WebhookPath + "x")
		if err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			out := SendHookTest(t.Context(), u, "secret")
			if out.Outcome != "delivered" {
				t.Fatalf("tls %v, click %d: %+v", tlsOn, i, out)
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				mu.Lock()
				n := len(open)
				mu.Unlock()
				if n == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("tls %v, click %d: %d connections stay open after the test", tlsOn, i, n)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
}

func TestWebhookMemoryBoundsSlowBodies(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := svc.WebhookSecret(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	old, oldWait := hookMemory, hookWorkWait
	hookMemory, hookWorkWait = &byteBudget{max: 16 * hookReadChunk}, 100*time.Millisecond
	t.Cleanup(func() { hookMemory, hookWorkWait = old, oldWait })
	body := `{"zen":"ok"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	ping := func(step string, want int) {
		t.Helper()
		before := hookMemory.inUse()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, strings.NewReader(body))
		r.Header.Set("X-GitHub-Event", "ping")
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		svc.HookHandler(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d, want %d (%s)", step, w.Code, want, w.Body)
		}
		if n := hookMemory.inUse(); n != before {
			t.Fatalf("%s: %d bytes reserved after the delivery, %d before", step, n, before)
		}
	}
	waitFor := func(step string, want int64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for hookMemory.inUse() != want {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d bytes reserved, want %d", step, hookMemory.inUse(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	var writers []*io.PipeWriter
	var wg sync.WaitGroup
	open := func() *io.PipeWriter {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, pr)
		wg.Go(func() { svc.HookHandler(httptest.NewRecorder(), r) })
		return pw
	}
	release := func(step string) {
		t.Helper()
		for _, pw := range writers {
			pw.CloseWithError(io.ErrUnexpectedEOF)
		}
		writers = nil
		wg.Wait()
		waitFor(step, 0)
	}

	ping("idle", http.StatusAccepted)
	trickle := open()
	waitFor("a body that sent nothing", hookReadChunk)
	for range 3 {
		if _, err := trickle.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	waitFor("a body that sent three bytes", hookReadChunk)
	ping("a slow body leaves room", http.StatusAccepted)
	big := open()
	if _, err := big.Write(make([]byte, 7*hookReadChunk)); err != nil {
		t.Fatal(err)
	}
	waitFor("a large body is charged its buffer capacity", hookReadChunk+8*hookReadChunk)
	release("bodies ended")

	for range 16 {
		open()
	}
	waitFor("slow bodies fill the budget", 16*hookReadChunk)
	ping("no memory left", http.StatusServiceUnavailable)
	release("slow bodies ended")
	ping("memory released", http.StatusAccepted)

	for range cap(hookWork) {
		hookWork <- struct{}{}
	}
	ping("every processing slot taken", http.StatusServiceUnavailable)
	for range cap(hookWork) {
		<-hookWork
	}
	ping("processing slots free", http.StatusAccepted)
}

func TestWebhookSlowBodyKeepsItsWorkTime(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keyID, _, _ := svc.CreateKey(ctx)
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: keyID})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := svc.WebhookSecret(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldTimeout, oldWait := hookWorkTimeout, hookWorkWait
	hookWorkTimeout, hookWorkWait = 150*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { hookWorkTimeout, hookWorkWait = oldTimeout, oldWait })
	body := `{"zen":"ok"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	send := func(step string, want int, recorded int) {
		t.Helper()
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write([]byte(body[:4]))
			time.Sleep(3 * hookWorkTimeout)
			_, _ = pw.Write([]byte(body[4:]))
			_ = pw.Close()
		}()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, WebhookPath+a.ID, pr)
		r.Header.Set("X-GitHub-Event", "ping")
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		svc.HookHandler(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d, want %d (%s)", step, w.Code, want, w.Body)
		}
		got, err := svc.Deliveries(ctx, a.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		checkDeliveries(t, step, got)
		if len(got) != recorded {
			t.Fatalf("%s: %d deliveries recorded, want %d", step, len(got), recorded)
		}
	}
	send("a body slower than the work timeout", http.StatusAccepted, 1)
	for range cap(hookWork) {
		hookWork <- struct{}{}
	}
	send("a slow body behind busy slots", http.StatusServiceUnavailable, 2)
	for range cap(hookWork) {
		<-hookWork
	}
	send("slots free again", http.StatusAccepted, 3)
}

func (b *byteBudget) inUse() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}
