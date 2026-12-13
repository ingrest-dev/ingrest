package agent

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func TestReconnectCodeNeverTakesALiveNode(t *testing.T) {
	p := newPair(t, echoInner())
	ctx := p.ctx
	real := p.ag.Fingerprint()
	other := startAgent(t, openStore(t), t.TempDir(), echoInner())
	fingerprint := func(step, want string) {
		t.Helper()
		row, err := p.ctlDB.Q.GetNode(ctx, p.node)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if row.Fingerprint != want {
			t.Fatalf("%s: node fingerprint %.16s, want %.16s", step, row.Fingerprint, want)
		}
	}
	enrolls := func() []map[string]any {
		t.Helper()
		rows, err := p.ctlDB.DB.QueryContext(ctx, "SELECT status, details FROM audit_log WHERE operation = 'nodeEnroll' AND target = ? ORDER BY created_at, id", p.node)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var out []map[string]any
		for rows.Next() {
			var status int
			var raw string
			if err := rows.Scan(&status, &raw); err != nil {
				t.Fatal(err)
			}
			d := map[string]any{}
			_ = json.Unmarshal([]byte(raw), &d)
			d["status"] = status
			out = append(out, d)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	settle := func() {
		p.ctl.epMu.Lock()
		p.ctl.opened = time.Now().Add(-reconnectGrace)
		p.ctl.epMu.Unlock()
	}
	base := len(enrolls())
	settle()
	leaked, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Join(ctx, leaked.Code); err == nil || !strings.Contains(err.Error(), "connected with another agent") {
		t.Fatalf("a reconnect code took a live node: %v", err)
	}
	fingerprint("refused while live", real)
	if !online(p.ctl, p.node)() {
		t.Fatal("the real agent lost its tunnel")
	}
	if got := enrolls()[base:]; len(got) != 1 || got[0]["status"] != http.StatusConflict || got[0]["previous_fingerprint"] != real || got[0]["fingerprint"] != other.Fingerprint() {
		t.Fatalf("refusal audit %v", got)
	}

	if _, err := other.Join(ctx, leaked.Code); err == nil || !strings.Contains(err.Error(), "invalid, expired or already used") {
		t.Fatalf("a refused code was kept for another try: %v", err)
	}
	fingerprint("refused code reused", real)

	same, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ag.Join(ctx, same.Code); err != nil {
		t.Fatalf("the connected agent itself could not use a reconnect code: %v", err)
	}
	fingerprint("same agent", real)

	st, _ := p.ag.Status(ctx)
	for _, c := range st.Controllers {
		if _, err := p.ag.Revoke(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "offline after revoke", func() bool { return !online(p.ctl, p.node)() })
	early, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Join(ctx, early.Code); err == nil || !strings.Contains(err.Error(), "less than 3 minutes ago") {
		t.Fatalf("a node that just went offline moved: %v", err)
	}
	fingerprint("refused right after the disconnect", real)

	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	dropped, err := yamux.Client(c1, tunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	_ = dropped.Close()
	p.ctl.mu.Lock()
	r := p.ctl.nodes[p.node]
	lost := r.lost
	r.sess, r.lost = dropped, time.Time{}
	p.ctl.mu.Unlock()
	if _, err := p.ctl.claim(p.node); !errors.Is(err, errNodeRecent) {
		t.Fatalf("claim on a tunnel that closed a moment ago: %v", err)
	}
	p.ctl.mu.Lock()
	r.sess, r.lost = nil, time.Now().Add(-reconnectGrace)
	p.ctl.mu.Unlock()
	p.ctl.epMu.Lock()
	ep := p.ctl.listening
	p.ctl.stopListener()
	p.ctl.startListener(p.ctl.ctx, ep)
	reopened := p.ctl.ln != nil
	p.ctl.epMu.Unlock()
	if !reopened {
		t.Fatal("the node endpoint did not reopen")
	}
	if _, err := p.ctl.claim(p.node); !errors.Is(err, errEndpointOpen) {
		t.Fatalf("claim right after the endpoint reopened: %v", err)
	}
	p.ctl.enrolls.mu.Lock()
	clear(p.ctl.enrolls.peers)
	p.ctl.enrolls.mu.Unlock()
	kept, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Join(ctx, kept.Code); err == nil || !strings.Contains(err.Error(), "run the same code again") {
		t.Fatalf("a reconnect code right after the endpoint reopened: %v", err)
	}
	fingerprint("refused right after the endpoint reopened", real)
	p.ctl.mu.Lock()
	r.lost = lost
	p.ctl.mu.Unlock()

	p.ctl.mu.Lock()
	p.ctl.nodes[p.node].lost = time.Now().Add(-reconnectGrace)
	p.ctl.mu.Unlock()
	settle()
	if ok, err := p.ctl.claim(p.node); !ok {
		t.Fatal(err)
	}
	if ok, err := p.ctl.claim(p.node); ok || !errors.Is(err, errNodeMoving) {
		t.Fatalf("a second claim on a moving node: %v", err)
	}
	row, err := p.ctlDB.Q.GetNode(ctx, p.node)
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	sess, err := yamux.Client(a, tunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	p.ctl.attach(ctx, p.ctl.ln, row, sess, netip.MustParseAddr("127.0.0.1"))
	if !sess.IsClosed() || online(p.ctl, p.node)() {
		t.Fatal("the old agent attached while the node was moving")
	}
	p.ctl.unclaim(p.node)

	p.ctl.enrolls.mu.Lock()
	clear(p.ctl.enrolls.peers)
	p.ctl.enrolls.mu.Unlock()
	if _, err := other.Join(ctx, kept.Code); err != nil {
		t.Fatalf("the code refused while the endpoint opened does not move the node later: %v", err)
	}
	fingerprint("moved while offline", other.Fingerprint())
	got := enrolls()
	if last := got[len(got)-1]; last["status"] != http.StatusOK || last["previous_fingerprint"] != real || last["fingerprint"] != other.Fingerprint() {
		t.Fatalf("move audit %v", last)
	}
	p.ctl.mu.Lock()
	since := time.Since(p.ctl.nodes[p.node].moved)
	p.ctl.mu.Unlock()
	if since >= reconnectGrace {
		t.Fatal("a moved node does not count as just moved")
	}
	p.ctl.enrolls.mu.Lock()
	clear(p.ctl.enrolls.peers)
	p.ctl.enrolls.mu.Unlock()
	again, err := p.ctl.NewJoinCode(ctx, "", p.node)
	if err != nil {
		t.Fatal(err)
	}
	third := startAgent(t, openStore(t), t.TempDir(), echoInner())
	if _, err := third.Join(ctx, again.Code); err == nil || !strings.Contains(err.Error(), "moved to another agent") {
		t.Fatalf("a node that just moved moved again: %v", err)
	}
	fingerprint("refused right after the move", other.Fingerprint())
	if _, err := third.Join(ctx, again.Code); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("a code refused after a move stays valid: %v", err)
	}
	got = enrolls()
	if last := got[len(got)-1]; last["status"] != http.StatusConflict || last["previous_fingerprint"] != other.Fingerprint() || last["fingerprint"] != third.Fingerprint() {
		t.Fatalf("refused move audit %v", last)
	}
	waitFor(t, "new agent online", online(p.ctl, p.node))
}
