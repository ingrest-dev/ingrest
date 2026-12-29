package replication

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

const (
	primID = "01a1d726-19cf-7d77-bb5b-583e171b0850"
	repID  = "01a1d726-8db0-786e-90a6-d1980bbaf267"
)

type call struct{ node, method, target, body string }

type fakeExec struct {
	calls []call
	fail  map[string]int
	down  map[string]bool
	body  string
	reply map[string]any
}

func (f *fakeExec) Execute(_ context.Context, _ *auth.Principal, c api.Call) (int, []byte, error) {
	key := c.Node + " " + c.Method + " " + c.Target
	f.calls = append(f.calls, call{c.Node, c.Method, c.Target, string(c.Body)})
	if f.down[c.Node] {
		return 0, nil, errors.New("tunnel closed")
	}
	if st, ok := f.fail[key]; ok {
		return st, []byte(cmp.Or(f.body, `{"detail":"boom"}`)), nil
	}
	r, ok := f.reply[key]
	if !ok && c.Method == http.MethodGet && c.Target == "/postgres" {
		return f.list(c.Node)
	}
	if !ok && c.Method == http.MethodGet {
		return http.StatusNotFound, []byte(`{"detail":"not found","code":"not_found"}`), nil
	}
	if raw, ok := r.(string); ok {
		return http.StatusOK, []byte(raw), nil
	}
	out, _ := json.Marshal(r)
	return http.StatusOK, out, nil
}

func (f *fakeExec) list(node string) (int, []byte, error) {
	prefix := node + " GET /postgres/"
	for key, st := range f.fail {
		if id, ok := strings.CutPrefix(key, prefix); ok && !strings.Contains(id, "/") {
			return st, []byte(`{"detail":"boom"}`), nil
		}
	}
	items := []postgres.PgInstance{}
	for key, r := range f.reply {
		if id, ok := strings.CutPrefix(key, prefix); ok && !strings.Contains(id, "/") {
			items = append(items, r.(postgres.PgInstance))
		}
	}
	out, _ := json.Marshal(map[string]any{"items": items})
	return http.StatusOK, out, nil
}

func (f *fakeExec) saw(key string) bool {
	for _, c := range f.calls {
		if c.node+" "+c.method+" "+c.target == key {
			return true
		}
	}
	return false
}

func newRig(t *testing.T) (*Service, *fakeExec) {
	t.Helper()
	st := storetest.Open(t)
	if err := st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n2", Name: "second", CreatedAt: time.Now(), Address: "100.64.0.2:42010", Fingerprint: "fp"}); err != nil {
		t.Fatal(err)
	}
	f := &fakeExec{fail: map[string]int{}, down: map[string]bool{}, reply: map[string]any{
		"local GET /postgres/" + primID:                              postgres.PgInstance{ID: primID, Name: "main", Major: 17, User: "postgres"},
		"local GET /postgres/" + primID + "/replication":             postgres.PgReplication{Endpoint: &postgres.PgReplEndpoint{Advertise: "192.0.2.10", Port: 15432, Applied: true}, Replicas: []postgres.PgReplica{{ID: "r1", ReplicaInstance: repID, Label: "second / rep"}}},
		"n2 POST /postgres/standbys":                                 postgres.PgStandbyPrepared{Instance: repID, CSR: "csr", Source: "198.51.100.4"},
		"local POST /postgres/" + primID + "/replicas":               postgres.PgReplicaGrant{Replica: postgres.PgReplica{ID: "r1"}, Cert: "c", CA: "ca", Host: "192.0.2.10", Port: 15432, Slot: "s", User: "postgres", Password: "pw", DBName: "postgres", Major: 17},
		"n2 POST /postgres/" + repID + "/standby/seed":               api.AcceptedBody{JobID: "j1"},
		"local GET /postgres/" + primID + "/roles/postgres/password": map[string]string{"password": "pw2"},
	}}
	return New(f, st), f
}

func TestAdd(t *testing.T) {
	s, f := newRig(t)
	out, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep", ExtraSources: []string{"203.0.113.9", "198.51.100.4"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Instance != repID || out.JobID != "j1" || out.Replica != "r1" {
		t.Fatalf("%+v", out)
	}
	var add, seed map[string]any
	for _, c := range f.calls {
		switch c.target {
		case "/postgres/" + primID + "/replicas":
			_ = json.Unmarshal([]byte(c.body), &add)
		case "/postgres/" + repID + "/standby/seed":
			_ = json.Unmarshal([]byte(c.body), &seed)
		}
	}
	if srcs, _ := json.Marshal(add["sources"]); string(srcs) != `["198.51.100.4","203.0.113.9"]` || add["csr"] != "csr" || add["label"] != "second / rep" {
		t.Fatalf("add body %v", add)
	}
	if seed["password"] != "pw" || seed["slot"] != "s" || seed["major"] != float64(17) {
		t.Fatalf("seed body %v", seed)
	}
	if !strings.Contains(f.calls[2].body, `"primary_label":"`) || !strings.Contains(f.calls[2].body, `"host":"192.0.2.10"`) {
		t.Fatalf("prepare body %s", f.calls[2].body)
	}
}

func TestAddRollsBack(t *testing.T) {
	for name, tc := range map[string]struct {
		fail   string
		undone []string
		kept   []string
	}{
		"register": {fail: "local POST /postgres/" + primID + "/replicas", undone: []string{"n2 DELETE /postgres/" + repID + "?volume=true"}, kept: []string{"local DELETE /postgres/" + primID + "/replicas/r1"}},
		"seed":     {fail: "n2 POST /postgres/" + repID + "/standby/seed", undone: []string{"local DELETE /postgres/" + primID + "/replicas/r1", "n2 DELETE /postgres/" + repID + "?volume=true"}},
		"prepare":  {fail: "n2 POST /postgres/standbys", kept: []string{"n2 DELETE /postgres/" + repID + "?volume=true"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newRig(t)
			f.fail[tc.fail] = http.StatusConflict
			if _, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"}); err == nil || !strings.Contains(err.Error(), "boom") {
				t.Fatalf("error %v", err)
			}
			for _, k := range tc.undone {
				if !f.saw(k) {
					t.Errorf("not undone: %s", k)
				}
			}
			for _, k := range tc.kept {
				if f.saw(k) {
					t.Errorf("unexpected call %s", k)
				}
			}
		})
	}
}

func TestAddRefused(t *testing.T) {
	s, f := newRig(t)
	if _, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: "n2", PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"}); err == nil {
		t.Fatal("same node accepted")
	}
	if _, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "nope", Name: "rep"}); err == nil {
		t.Fatal("unknown node accepted")
	}
	f.reply["local GET /postgres/"+primID+"/replication"] = postgres.PgReplication{}
	if _, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"}); err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("no endpoint: %v", err)
	}
	if f.saw("n2 POST /postgres/standbys") {
		t.Fatal("standby prepared without an endpoint")
	}
}

func TestRemoveAndResync(t *testing.T) {
	s, f := newRig(t)
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	f.reply["local GET /postgres/"+primID+"/replication"] = postgres.PgReplication{Replicas: []postgres.PgReplica{{ID: "r0", ReplicaInstance: primID}, {ID: "r1", ReplicaInstance: repID}}}
	f.fail["local DELETE /postgres/"+primID+"/replicas/r1"] = http.StatusBadGateway
	out, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaInstance: repID})
	if err != nil || len(out.Problems) != 1 || out.Node != "n2" || !f.saw("n2 DELETE /postgres/"+repID+"?volume=true") || f.saw("local DELETE /postgres/"+primID+"/replicas/r0") {
		t.Fatalf("%+v %v", out, err)
	}
	f.fail["n2 DELETE /postgres/"+repID+"?volume=true"] = http.StatusBadGateway
	out, err = s.Remove(t.Context(), ReplRemoveInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaInstance: repID})
	if err != nil || len(out.Problems) != 2 || out.Node != "" || out.JobID != "" {
		t.Fatalf("failed standby delete: %+v %v", out, err)
	}
	delete(f.fail, "n2 DELETE /postgres/"+repID+"?volume=true")
	delete(f.fail, "local DELETE /postgres/"+primID+"/replicas/r1")
	f.calls = nil
	out, err = s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID, KeepStandby: true})
	if err != nil || len(out.Problems) != 0 || out.Node != "" || out.JobID != "" || !f.saw("local DELETE /postgres/"+primID+"/replicas/r1") || f.saw("n2 DELETE /postgres/"+repID+"?volume=true") {
		t.Fatalf("keep standby: %+v %v %+v", out, err, f.calls)
	}
	if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err != nil {
		t.Fatal(err)
	}
	last := f.calls[len(f.calls)-1]
	if last.node != "n2" || last.target != "/postgres/"+repID+"/standby/login" || !strings.Contains(last.body, "pw2") {
		t.Fatalf("%+v", last)
	}
	e := &CallError{Node: "second", Status: 404, Detail: "404 page not found"}
	if !strings.Contains(e.Error(), "update the panel") {
		t.Fatal(e.Error())
	}
}

func TestRemoveKeepsPromoted(t *testing.T) {
	at := time.Now()
	for name, inst := range map[string]postgres.PgInstance{
		"promoted":    standbyOf("promoted", &at),
		"not standby": {ID: repID, Name: "rep"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newRig(t)
			f.reply["n2 GET /postgres/"+repID] = inst
			f.reply["local GET /postgres/"+primID+"/replication"] = postgres.PgReplication{Replicas: []postgres.PgReplica{{ID: "r1", ReplicaInstance: repID}}}
			if _, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil || !strings.Contains(err.Error(), "not a standby") {
				t.Fatalf("error %v", err)
			}
			if f.saw("n2 DELETE /postgres/"+repID+"?volume=true") || f.saw("local DELETE /postgres/"+primID+"/replicas/r1") {
				t.Fatal("removed after the refusal")
			}
			if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil || f.saw("n2 PUT /postgres/"+repID+"/standby/login") {
				t.Fatalf("resynced: %v", err)
			}
			out, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID, KeepStandby: true})
			if err != nil || len(out.Problems) != 0 || !f.saw("local DELETE /postgres/"+primID+"/replicas/r1") || f.saw("n2 DELETE /postgres/"+repID+"?volume=true") {
				t.Fatalf("keep standby: %+v %v", out, err)
			}
		})
	}
}

func TestRemoveOtherPrimary(t *testing.T) {
	s, f := newRig(t)
	other := standbyOf("streaming", nil)
	other.Standby.PrimaryInstance = "019a0000-0000-7000-8000-00000000beef"
	f.reply["n2 GET /postgres/"+repID] = other
	f.reply["local GET /postgres/"+primID+"/replication"] = postgres.PgReplication{Replicas: []postgres.PgReplica{{ID: "r1", ReplicaInstance: repID}}}
	if _, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil || f.saw("n2 DELETE /postgres/"+repID+"?volume=true") {
		t.Fatalf("removed a standby of another primary: %v", err)
	}
	if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil || f.saw("n2 PUT /postgres/"+repID+"/standby/login") {
		t.Fatalf("resynced a standby of another primary: %v", err)
	}
}

func TestPromoteNeedsCopy(t *testing.T) {
	for _, state := range []string{"preparing", "seeding", "failed"} {
		s, f := newRig(t)
		f.reply["n2 GET /postgres/"+repID] = standbyOf(state, nil)
		if _, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: repID, PrimaryDead: true}); err == nil {
			t.Fatalf("%s: promoted", state)
		}
		if f.saw("local POST /postgres/" + primID + "/fence") {
			t.Fatalf("%s: primary fenced for a standby that cannot take over", state)
		}
	}
}

func TestRemoveWithPrimaryGone(t *testing.T) {
	s, f := newRig(t)
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	delete(f.reply, "local GET /postgres/"+primID)
	f.fail["local GET /postgres/"+primID] = http.StatusBadGateway
	out, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID})
	if err != nil || len(out.Problems) != 1 || !strings.Contains(out.Problems[0], "not answering: local") || !f.saw("n2 DELETE /postgres/"+repID+"?volume=true") {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID, KeepStandby: true}); err == nil {
		t.Fatal("nothing to remove reported as done")
	}
	delete(f.fail, "local GET /postgres/"+primID)
	if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil || !strings.Contains(err.Error(), "on no node") {
		t.Fatal(err)
	}
}

func standbyOf(state string, promoted *time.Time) postgres.PgInstance {
	return postgres.PgInstance{ID: repID, Name: "rep", Standby: &postgres.PgStandbyInfo{PrimaryInstance: primID, PrimaryLabel: "local / main", State: state, PromotedAt: promoted}}
}

func TestPromote(t *testing.T) {
	cases := map[string]struct {
		fence   int
		fenced  postgres.PgFence
		gone    bool
		dead    bool
		body    string
		wantErr string
		code    string
		want    postgres.PgPromoteInput
	}{
		"planned":           {fenced: postgres.PgFence{Clean: true, LSN: "1/28"}, want: postgres.PgPromoteInput{WaitLSN: "1/28"}},
		"unclean stop":      {fenced: postgres.PgFence{}, wantErr: "did not stop cleanly"},
		"unclean, dead":     {fenced: postgres.PgFence{}, dead: true, want: postgres.PgPromoteInput{PrimaryStopped: true}},
		"fence fails":       {fence: http.StatusBadGateway, wantErr: "fence the primary"},
		"node offline":      {fence: http.StatusBadGateway, body: `{"detail":"node second is unreachable","code":"node_unreachable"}`, wantErr: "primary_dead", code: "primary_unreachable"},
		"node offline dead": {fence: http.StatusBadGateway, body: `{"detail":"node second is unreachable","code":"node_unreachable"}`, dead: true, want: postgres.PgPromoteInput{PrimaryStopped: true}},
		"fence fails dead":  {fence: http.StatusBadGateway, dead: true, want: postgres.PgPromoteInput{PrimaryStopped: true}},
		"primary gone":      {gone: true, wantErr: "primary_dead"},
		"primary gone dead": {gone: true, dead: true, want: postgres.PgPromoteInput{PrimaryStopped: true}},
		"clean, dead":       {fenced: postgres.PgFence{Clean: true, LSN: "1/28"}, dead: true, want: postgres.PgPromoteInput{PrimaryStopped: true}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s, f := newRig(t)
			f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
			f.reply["local POST /postgres/"+primID+"/fence"] = tc.fenced
			f.reply["n2 POST /postgres/"+repID+"/promote"] = api.AcceptedBody{JobID: "jp"}
			if tc.fence != 0 {
				f.fail["local POST /postgres/"+primID+"/fence"], f.body = tc.fence, tc.body
			}
			if tc.gone {
				delete(f.reply, "local GET /postgres/"+primID)
			}
			out, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: repID, PrimaryDead: tc.dead})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %v", err)
				}
				if tc.code != "" && !isCode(err, tc.code) {
					t.Fatalf("code of %v", err)
				}
				if f.saw("n2 POST /postgres/" + repID + "/promote") {
					t.Fatal("promoted after an error")
				}
				return
			}
			if err != nil || out.JobID != "jp" || out.Node != "n2" {
				t.Fatalf("%+v %v", out, err)
			}
			var got postgres.PgPromoteInput
			for _, c := range f.calls {
				if c.target == "/postgres/"+repID+"/promote" {
					_ = json.Unmarshal([]byte(c.body), &got)
				}
			}
			if got != tc.want {
				t.Fatalf("promote body %+v, want %+v", got, tc.want)
			}
		})
	}
	s, f := newRig(t)
	f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", nil)
	if _, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: repID}); err == nil || f.saw("local POST /postgres/"+primID+"/fence") {
		t.Fatalf("promoted twice: %v", err)
	}
}

func TestReconcileFencesOldPrimary(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	for name, tc := range map[string]struct {
		old   postgres.PgInstance
		fence bool
	}{
		"running":            {old: postgres.PgInstance{ID: primID, State: "running"}, fence: true},
		"stopped":            {old: postgres.PgInstance{ID: primID, State: "stopped"}, fence: true},
		"fenced":             {old: postgres.PgInstance{ID: primID, Fenced: &postgres.PgFence{}}},
		"unfenced after":     {old: postgres.PgInstance{ID: primID, UnfencedAt: new(at.Add(time.Minute))}},
		"unfenced before":    {old: postgres.PgInstance{ID: primID, UnfencedAt: new(at.Add(-time.Minute))}, fence: true},
		"rebuilt as standby": {old: postgres.PgInstance{ID: primID, Standby: &postgres.PgStandbyInfo{State: "streaming"}}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newRig(t)
			f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", &at)
			f.reply["n2 GET /postgres/other"] = postgres.PgInstance{ID: "other", Name: "plain"}
			f.reply["local GET /postgres/"+primID] = tc.old
			if err := s.Reconcile(t.Context(), false); err != nil {
				t.Fatal(err)
			}
			if got := f.saw("local POST /postgres/" + primID + "/fence"); got != tc.fence {
				t.Fatalf("fenced %v, want %v", got, tc.fence)
			}
		})
	}
}

func TestHostileNodeClaimingInstances(t *testing.T) {
	s, f := newRig(t)
	if err := s.st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n0", Name: "aaa", CreatedAt: time.Now(), Address: "198.51.100.9:42010", Fingerprint: "fp0"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	f.reply["local POST /postgres/"+primID+"/fence"] = postgres.PgFence{Clean: true, LSN: "1/28"}
	f.reply["n2 POST /postgres/"+repID+"/promote"] = api.AcceptedBody{JobID: "jp"}
	claim := func() {
		f.reply["n0 GET /postgres/"+primID] = postgres.PgInstance{ID: primID, Name: "fake", User: "postgres"}
		f.reply["n0 GET /postgres/"+repID] = standbyOf("streaming", nil)
		f.reply["n0 POST /postgres/"+primID+"/fence"] = postgres.PgFence{Clean: true, LSN: "0/0"}
		f.reply["n0 PUT /postgres/"+repID+"/standby/login"] = map[string]string{}
		f.reply["n0 GET /postgres/fake"] = postgres.PgInstance{ID: "fake", Name: "fake", Standby: &postgres.PgStandbyInfo{PrimaryInstance: primID, State: "promoted", PromotedAt: new(time.Now().Add(24 * time.Hour))}}
	}
	untouched := func(step string) {
		t.Helper()
		for _, c := range f.calls {
			if c.node == "n0" && c.method != http.MethodGet {
				t.Fatalf("%s: sent %s %s to the claiming node", step, c.method, c.target)
			}
			if c.method != http.MethodGet && (c.target == "/postgres/"+primID+"/fence" || c.target == "/postgres/"+repID+"/promote" || strings.HasSuffix(c.target, "/standby/login")) {
				t.Fatalf("%s: %s %s ran on %s while the instance was ambiguous", step, c.method, c.target, c.node)
			}
			if strings.HasSuffix(c.target, "/password") {
				t.Fatalf("%s: read the primary password while the instance was ambiguous", step)
			}
		}
	}
	claim()
	f.calls = nil
	if _, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaNode: "n2", ReplicaInstance: repID}); err == nil || !strings.Contains(err.Error(), "several nodes") {
		t.Fatalf("promote with a second claimant of the primary: %v", err)
	}
	untouched("promote")
	f.calls = nil
	if _, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaNode: "n2", ReplicaInstance: repID, PrimaryDead: true}); err == nil || !strings.Contains(err.Error(), "several nodes") {
		t.Fatalf("promote with primary_dead and a second claimant of the primary: %v", err)
	}
	untouched("promote primary_dead")
	f.calls = nil
	if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil || !strings.Contains(err.Error(), "several nodes") {
		t.Fatalf("resync by id with two claimants: %v", err)
	}
	untouched("resync by id")
	f.calls = nil
	f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", &at)
	f.reply["local GET /postgres/"+primID] = postgres.PgInstance{ID: primID, State: "running", User: "postgres"}
	if err := s.Reconcile(t.Context(), false); err == nil || !strings.Contains(err.Error(), "several nodes") {
		t.Fatalf("fence loop hid an ambiguous old primary: %v", err)
	}
	untouched("fence loop")
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	f.calls = nil
	if err := s.Resync(t.Context(), ReplResyncInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", ReplicaInstance: repID}); err != nil {
		t.Fatalf("resync with pinned nodes: %v", err)
	}
	if f.saw("n0 PUT /postgres/"+repID+"/standby/login") || !f.saw("n2 PUT /postgres/"+repID+"/standby/login") {
		t.Fatalf("pinned resync went to the wrong node: %+v", f.calls)
	}
	for _, k := range []string{"n0 GET /postgres/" + primID, "n0 GET /postgres/" + repID, "n0 GET /postgres/fake"} {
		delete(f.reply, k)
	}
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	f.calls = nil
	out, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: repID})
	if err != nil || out.LSN != "1/28" || !f.saw("local POST /postgres/"+primID+"/fence") || f.saw("n0 POST /postgres/"+primID+"/fence") {
		t.Fatalf("promote once the claim is gone: %+v %v", out, err)
	}
}

func TestErrorsCarryStatus(t *testing.T) {
	s, f := newRig(t)
	const ghost = "01a00000-0000-7000-8000-000000000000"
	add := func() error {
		_, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"})
		return err
	}
	failing := func(key string, status int, body string, run func() error) func() error {
		return func() error {
			f.fail[key], f.body = status, body
			defer func() { delete(f.fail, key); f.body = "" }()
			return run()
		}
	}
	steps := []struct {
		name string
		run  func() error
		want int
		code string
	}{
		{"unknown node", func() error {
			_, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: "http://www.example.com/", PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"})
			return err
		}, http.StatusNotFound, "node_not_found"},
		{"unknown instance", func() error {
			_, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: ghost})
			return err
		}, http.StatusNotFound, "instance_not_found"},
		{"unknown pair", func() error {
			_, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: ghost, ReplicaInstance: ghost})
			return err
		}, http.StatusNotFound, "instance_not_found"},
		{"resync of nothing", func() error {
			return s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: ghost, ReplicaInstance: ghost})
		}, http.StatusNotFound, "instance_not_found"},
		{"unknown instance on a named node", func() error {
			_, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: ghost, ReplicaNode: "n2", Name: "rep"})
			return err
		}, http.StatusNotFound, "not_found"},
		{"resync on named nodes", func() error {
			return s.Resync(t.Context(), ReplResyncInput{PrimaryNode: store.LocalNode, PrimaryInstance: ghost, ReplicaNode: "n2", ReplicaInstance: ghost})
		}, http.StatusNotFound, "not_found"},
		{"node refuses", failing("n2 POST /postgres/standbys", http.StatusConflict, `{"detail":"busy","code":"conflict"}`, add), http.StatusConflict, "conflict"},
		{"node refuses without a code", failing("n2 POST /postgres/standbys", http.StatusUnprocessableEntity, "", add), http.StatusUnprocessableEntity, "node_refused"},
		{"node denies", failing("n2 POST /postgres/standbys", http.StatusUnauthorized, "", add), http.StatusBadGateway, "node_failed"},
		{"node fails", failing("n2 POST /postgres/standbys", http.StatusInternalServerError, "", add), http.StatusBadGateway, "node_failed"},
		{"node offline", failing("n2 POST /postgres/standbys", http.StatusBadGateway, `{"detail":"node second is unreachable"}`, add), http.StatusBadGateway, "node_unreachable"},
		{"node outdated", failing("n2 POST /postgres/standbys", http.StatusNotFound, "404 page not found", add), http.StatusBadGateway, "node_outdated"},
		{"node rambles", failing("n2 POST /postgres/standbys", http.StatusConflict, `{"detail":"`+strings.Repeat("x", 1<<20)+`","code":"`+strings.Repeat("c", 1<<10)+`"}`, add), http.StatusConflict, "node_refused"},
		{"node down", func() error {
			f.down["n2"] = true
			defer delete(f.down, "n2")
			_, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: ghost})
			return err
		}, http.StatusBadGateway, "node_unreachable"},
		{"node not connected", func() error {
			f.down["n2"] = true
			defer delete(f.down, "n2")
			return add()
		}, http.StatusBadGateway, "node_unreachable"},
		{"unreadable reply", func() error {
			key := "n2 POST /postgres/standbys"
			good := f.reply[key]
			f.reply[key] = "{not json"
			defer func() { f.reply[key] = good }()
			return add()
		}, http.StatusBadGateway, "node_failed"},
	}
	for _, st := range steps {
		err := replyErr(st.run())
		var ae *api.Error
		if !errors.As(err, &ae) {
			t.Fatalf("%s: %v is no API error", st.name, err)
		}
		if ae.Status != st.want || ae.Code != st.code || ae.Detail == "" || len(ae.Detail) > 1000 {
			t.Fatalf("%s: %d %s %.200q, want %d %.80s", st.name, ae.Status, ae.Code, ae.Detail, st.want, st.code)
		}
		if err := add(); err != nil {
			t.Fatalf("after %s a working pair fails: %v", st.name, err)
		}
	}
}
