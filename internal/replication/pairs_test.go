package replication

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	fenceCall   = "local POST /postgres/" + primID + "/fence"
	promoteCall = "n2 POST /postgres/" + repID + "/promote"
)

func thirdNode(t *testing.T, s *Service) {
	t.Helper()
	if err := s.st.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "n3", Name: "third", CreatedAt: time.Now(), Address: "198.51.100.9:42010", Fingerprint: "fp3"}); err != nil {
		t.Fatal(err)
	}
}

func pairedRig(t *testing.T) (*Service, *fakeExec) {
	t.Helper()
	s, f := newRig(t)
	thirdNode(t, s)
	if _, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"}); err != nil {
		t.Fatal(err)
	}
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	f.reply[fenceCall] = postgres.PgFence{Clean: true, LSN: "1/28"}
	f.reply[promoteCall] = api.AcceptedBody{JobID: "jp"}
	f.calls = nil
	return s, f
}

func reconcile(t *testing.T, s *Service, f *fakeExec) bool {
	t.Helper()
	f.calls = nil
	if err := s.Reconcile(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if c.method != http.MethodGet && c.node+" "+c.method+" "+c.target != fenceCall {
			t.Fatalf("unexpected %s %s on %s", c.method, c.target, c.node)
		}
	}
	return f.saw(fenceCall)
}

func pairRow(t *testing.T, s *Service) *db.PgPair {
	t.Helper()
	rows, err := s.st.Q.ListPgPairs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

func TestStandbyLoginNeedsItsNode(t *testing.T) {
	for name, recorded := range map[string]bool{"recorded": true, "not recorded": false} {
		t.Run(name, func(t *testing.T) {
			s, f := pairedRig(t)
			if !recorded {
				s.dropPair(t.Context(), repID)
			}
			f.down["n2"] = true
			f.reply["n3 GET /postgres/"+repID] = standbyOf("streaming", nil)
			f.reply["n3 PUT /postgres/"+repID+"/standby/login"] = map[string]string{}
			if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err == nil {
				t.Fatal("resynced while the node of the standby is offline")
			}
			if recorded {
				if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaNode: "n3", ReplicaInstance: repID}); !isCode(err, "other_node") {
					t.Fatalf("resync to a node that is not the recorded one: %v", err)
				}
			}
			for _, c := range f.calls {
				if strings.HasSuffix(c.target, "/password") || strings.HasSuffix(c.target, "/standby/login") {
					t.Fatalf("%s %s ran on %s", c.method, c.target, c.node)
				}
			}
			delete(f.down, "n2")
			delete(f.reply, "n3 GET /postgres/"+repID)
			if err := s.Resync(t.Context(), ReplResyncInput{PrimaryInstance: primID, ReplicaInstance: repID}); err != nil || !f.saw("n2 PUT /postgres/"+repID+"/standby/login") {
				t.Fatalf("resync once the node is back: %v", err)
			}
		})
	}
}

func TestResyncOnlyForListedReplica(t *testing.T) {
	s, f := newRig(t)
	f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
	f.reply["local GET /postgres/"+primID+"/replication"] = postgres.PgReplication{}
	err := s.Resync(t.Context(), ReplResyncInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", ReplicaInstance: repID})
	if !isCode(err, "not_replica") || f.saw("n2 PUT /postgres/"+repID+"/standby/login") {
		t.Fatalf("password copied to an unlisted standby: %v", err)
	}
}

func TestFailoverWhileAnotherNodeClaimsThePrimary(t *testing.T) {
	for name, recorded := range map[string]bool{"recorded": true, "not recorded": false} {
		t.Run(name, func(t *testing.T) {
			s, f := pairedRig(t)
			if !recorded {
				s.dropPair(t.Context(), repID)
			}
			f.down["local"] = true
			f.reply["n3 GET /postgres/"+primID] = postgres.PgInstance{ID: primID, Name: "main"}
			f.reply["n3 GET /postgres/"+primID+"/replication"] = f.reply["local GET /postgres/"+primID+"/replication"]
			f.reply["n3 POST /postgres/"+primID+"/fence"] = postgres.PgFence{Clean: true, LSN: "0/0"}
			if out, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaNode: "n2", ReplicaInstance: repID}); err == nil {
				t.Fatalf("planned promote with the primary offline: %+v", out)
			}
			out, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaNode: "n2", ReplicaInstance: repID, PrimaryDead: true})
			if err != nil || out.Fenced || out.JobID != "jp" {
				t.Fatalf("failover: %+v %v", out, err)
			}
			at := store.Now()
			f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", &at)
			delete(f.down, "local")
			delete(f.reply, "n3 GET /postgres/"+primID)
			if !reconcile(t, s, f) {
				t.Fatal("the old primary runs on after it came back")
			}
		})
	}
}

func TestFenceOnlyRecordedPairs(t *testing.T) {
	future := time.Now().Add(24 * time.Hour)
	for name, recorded := range map[string]bool{"recorded": true, "not recorded": false} {
		t.Run(name, func(t *testing.T) {
			s, f := pairedRig(t)
			if !recorded {
				s.dropPair(t.Context(), repID)
			}
			f.reply["n3 GET /postgres/x"] = postgres.PgInstance{ID: "x", Name: "x", Standby: &postgres.PgStandbyInfo{PrimaryInstance: primID, PrimaryLabel: "local / main", State: "promoted", PromotedAt: &future}}
			f.reply["n3 GET /postgres/"+primID+"/replication"] = postgres.PgReplication{Replicas: []postgres.PgReplica{{ID: "r9", ReplicaInstance: "x", Label: "third / x"}}}
			for range 2 {
				if reconcile(t, s, f) {
					t.Fatal("fenced for a node the primary does not know")
				}
			}
			p := pairRow(t, s)
			if p == nil || p.StandbyNode != "n2" || p.PrimaryNode.String != store.LocalNode || p.PromotedAt.Valid {
				t.Fatalf("pair %+v", p)
			}
		})
	}
}

func TestPromotionOnTheStandbyFencesOnce(t *testing.T) {
	s, f := pairedRig(t)
	future := time.Now().Add(24 * time.Hour)
	f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", &future)
	if !reconcile(t, s, f) {
		t.Fatal("two primaries after a failover on the standby's own panel")
	}
	unfenced := time.Now().Add(time.Second)
	f.reply["local GET /postgres/"+primID] = postgres.PgInstance{ID: primID, Name: "main", UnfencedAt: &unfenced}
	for range 2 {
		later := time.Now().Add(48 * time.Hour)
		f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", &later)
		if reconcile(t, s, f) {
			t.Fatal("fenced again after someone unfenced it")
		}
	}
}

func TestUnfenceAfterAFailedPromotion(t *testing.T) {
	now := store.Now()
	for name, tc := range map[string]struct {
		accepted, unfenced, promoted time.Duration
		watched, fence               bool
	}{
		"retried while watched":       {accepted: -4 * time.Minute, unfenced: -3 * time.Minute, promoted: -time.Second, watched: true, fence: true},
		"retried while not watched":   {accepted: -2 * time.Hour, unfenced: -110 * time.Minute, promoted: -time.Hour, fence: true},
		"unfenced after the failover": {accepted: -2 * time.Hour, unfenced: -time.Minute, promoted: -time.Hour},
		"retried within a minute":     {accepted: -10 * time.Minute, unfenced: -580 * time.Second, promoted: -550 * time.Second, fence: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := pairedRig(t)
			if err := s.st.Q.SetPgPairPromoted(t.Context(), db.SetPgPairPromotedParams{Now: store.NullTime(store.Now()), PromotedAt: store.NullTime(now.Add(tc.accepted)), StandbyInstance: repID}); err != nil {
				t.Fatal(err)
			}
			unfenced, promoted := now.Add(tc.unfenced), now.Add(tc.promoted)
			f.reply["local GET /postgres/"+primID] = postgres.PgInstance{ID: primID, Name: "main", UnfencedAt: &unfenced}
			if tc.watched && reconcile(t, s, f) {
				t.Fatal("fenced while the standby still streams")
			}
			f.reply["n2 GET /postgres/"+repID] = standbyOf("promoted", &promoted)
			for range 2 {
				if got := reconcile(t, s, f); got != tc.fence {
					t.Fatalf("fenced %v, want %v: %+v", got, tc.fence, pairRow(t, s))
				}
			}
			again := time.Now().Add(time.Second)
			f.reply["local GET /postgres/"+primID] = postgres.PgInstance{ID: primID, Name: "main", UnfencedAt: &again}
			if reconcile(t, s, f) {
				t.Fatal("fenced again after someone unfenced it")
			}
		})
	}
}

func TestPromotionTimeIsWhenTheStateWasRead(t *testing.T) {
	seen := store.Now().Add(-30 * time.Second)
	p := db.PgPair{PromotedAt: store.NullTime(seen.Add(-time.Hour))}
	if at, ok := promotionTime(p, &postgres.PgStandbyInfo{State: "streaming"}, seen); !ok || !at.Equal(seen) {
		t.Fatalf("recorded %s %v, want %s: an unfence during a slow pass counts as older", at, ok, seen)
	}
	if _, ok := promotionTime(db.PgPair{}, &postgres.PgStandbyInfo{State: "streaming"}, seen); ok {
		t.Fatal("a standby nobody promoted got a promotion time")
	}
}

func TestPromotionTimeNeverGoesBack(t *testing.T) {
	s, _ := pairedRig(t)
	now := store.Now()
	for _, step := range []struct{ write, want time.Duration }{{-time.Minute, -time.Minute}, {-2 * time.Minute, -time.Minute}, {-30 * time.Second, -30 * time.Second}, {time.Hour, time.Hour}, {0, 0}, {-time.Second, 0}} {
		if err := s.st.Q.SetPgPairPromoted(t.Context(), db.SetPgPairPromotedParams{Now: store.NullTime(store.Now()), PromotedAt: store.NullTime(now.Add(step.write)), StandbyInstance: repID}); err != nil {
			t.Fatal(err)
		}
		if p := pairRow(t, s); !p.PromotedAt.Time.Equal(now.Add(step.want)) {
			t.Fatalf("after %s: %s, want %s", step.write, p.PromotedAt.Time, now.Add(step.want))
		}
	}
}

func TestAdoptExistingPairs(t *testing.T) {
	label := func(l string) postgres.PgReplication {
		return postgres.PgReplication{Replicas: []postgres.PgReplica{{ID: "r1", ReplicaInstance: repID, Label: l}}}
	}
	for name, tc := range map[string]struct {
		change func(f *fakeExec)
		want   bool
	}{
		"all answered":    {func(*fakeExec) {}, true},
		"renamed node":    {func(f *fakeExec) { f.reply["local GET /postgres/"+primID+"/replication"] = label("old / rep") }, true},
		"another offline": {func(f *fakeExec) { f.down["n3"] = true }, true},
		"another offline and renamed": {func(f *fakeExec) {
			f.down["n3"] = true
			f.reply["local GET /postgres/"+primID+"/replication"] = label("old / rep")
		}, false},
		"primary offline":      {func(f *fakeExec) { f.down["local"] = true }, false},
		"not a replica":        {func(f *fakeExec) { f.reply["local GET /postgres/"+primID+"/replication"] = postgres.PgReplication{} }, false},
		"standby on two nodes": {func(f *fakeExec) { f.reply["n3 GET /postgres/"+repID] = standbyOf("streaming", nil) }, false},
		"primary on two nodes": {func(f *fakeExec) { f.reply["n3 GET /postgres/"+primID] = postgres.PgInstance{ID: primID} }, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newRig(t)
			thirdNode(t, s)
			f.reply["n2 GET /postgres/"+repID] = standbyOf("streaming", nil)
			tc.change(f)
			_ = s.Reconcile(t.Context(), false)
			if p := pairRow(t, s); (p != nil) != tc.want {
				t.Fatalf("pair %+v, want one: %v", p, tc.want)
			}
		})
	}
}

func TestPairFollowsItsNodes(t *testing.T) {
	s, _ := pairedRig(t)
	if _, err := s.Remove(t.Context(), ReplRemoveInput{PrimaryInstance: primID, ReplicaInstance: repID}); err != nil || pairRow(t, s) != nil {
		t.Fatalf("pair kept after the standby was removed: %v", err)
	}
	s, f := pairedRig(t)
	f.fail["n2 POST /postgres/"+repID+"/standby/seed"] = http.StatusConflict
	s.dropPair(t.Context(), repID)
	if _, err := s.Add(t.Context(), ReplAddInput{PrimaryNode: store.LocalNode, PrimaryInstance: primID, ReplicaNode: "n2", Name: "rep"}); err == nil || pairRow(t, s) != nil {
		t.Fatalf("pair kept after a failed add: %v", err)
	}
	s, _ = pairedRig(t)
	if err := s.st.Q.DeleteNode(t.Context(), "n2"); err != nil || pairRow(t, s) != nil {
		t.Fatalf("pair kept without its node: %v", err)
	}
}

func TestFailedPromotionIsNotRecorded(t *testing.T) {
	for name, recorded := range map[string]bool{"recorded": true, "not recorded": false} {
		t.Run(name, func(t *testing.T) {
			s, f := pairedRig(t)
			if !recorded {
				s.dropPair(t.Context(), repID)
			}
			for step, broken := range map[string]func(){
				"unclean stop":    func() { f.reply[fenceCall] = postgres.PgFence{} },
				"fence refused":   func() { f.fail[fenceCall] = http.StatusConflict },
				"promote refused": func() { f.fail[promoteCall] = http.StatusConflict },
			} {
				broken()
				if out, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: repID}); err == nil {
					t.Fatalf("%s: %+v", step, out)
				}
				if p := pairRow(t, s); p == nil || p.PromotedAt.Valid || p.PrimaryNode.String != store.LocalNode {
					t.Fatalf("%s: %+v", step, p)
				}
				f.reply[fenceCall] = postgres.PgFence{Clean: true, LSN: "1/28"}
				clear(f.fail)
			}
			if _, err := s.Promote(t.Context(), ReplPromoteInput{ReplicaInstance: repID}); err != nil {
				t.Fatal(err)
			}
			if p := pairRow(t, s); p == nil || !p.PromotedAt.Valid {
				t.Fatalf("after the promotion: %+v", p)
			}
		})
	}
}
