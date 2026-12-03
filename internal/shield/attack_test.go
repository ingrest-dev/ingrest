package shield

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/waf"
)

func TestStuckExpiryRaisesDrift(t *testing.T) {
	s, fs := newService(t, site("s1", "shop"))
	s.deps.Drift = drift.New()
	ctx := t.Context()
	if _, err := s.SetAttack(ctx, ui, 5); err != nil {
		t.Fatal(err)
	}
	s.deps.Now = func() time.Time { return time.Now().Add(time.Hour) }
	fs.fail = errors.New("config test failed")
	for i := range attackFails {
		if got := s.deps.Drift.List(); len(got) != 0 {
			t.Fatalf("drift before %d failures: %+v", i, got)
		}
		s.tickAttack(ctx)
	}
	got := s.deps.Drift.List()
	if len(got) != 1 || got[0].Code != "shield_attack" {
		t.Fatalf("%+v", got)
	}
	st, err := s.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Challenge.AttackEnded == nil || st.Challenge.AttackUntil != nil {
		t.Fatalf("%+v", st.Challenge)
	}
	fs.fail = nil
	s.tickAttack(ctx)
	if got := s.deps.Drift.List(); len(got) != 0 {
		t.Fatalf("drift must clear: %+v", got)
	}
	cfg, _ := s.Config(ctx)
	if cfg.Attack != nil {
		t.Fatal(cfg.Attack)
	}
}

func TestExpiryKeepsExtendedAttack(t *testing.T) {
	s, _ := newService(t, site("s1", "shop"))
	ctx := t.Context()
	base := time.Now()
	clock := base
	s.deps.Now = func() time.Time { return clock }
	if _, err := s.SetAttack(ctx, ui, 1); err != nil {
		t.Fatal(err)
	}
	clock = base.Add(2 * time.Minute)
	cfg, _ := s.Config(ctx)
	late := cfg
	until := clock.Add(10 * time.Minute).UTC()
	late.Attack = &until
	raced := make(chan struct{})
	s.mu.Lock()
	go func() {
		defer close(raced)
		if err := s.expireAttack(ctx); err != nil {
			t.Error(err)
		}
	}()
	time.Sleep(50 * time.Millisecond)
	if err := s.st.Tx(ctx, func(q *db.Queries) error { return save(ctx, q, late) }); err != nil {
		t.Fatal(err)
	}
	s.mu.Unlock()
	<-raced
	got, _ := s.Config(ctx)
	if got.Attack == nil || !got.Attack.Equal(until) {
		t.Fatalf("expiry cancelled a newer attack mode: %v", got.Attack)
	}
}

func TestPowKeyHasOneValue(t *testing.T) {
	s, _ := newService(t, site("s1", "shop"))
	ctx := t.Context()
	var wg sync.WaitGroup
	keys := make([]string, 16)
	for i := range keys {
		wg.Go(func() {
			key, err := s.powKey(ctx)
			if err != nil {
				t.Error(err)
			}
			keys[i] = key
		})
	}
	wg.Wait()
	stored, err := s.powKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := hex.DecodeString(stored); err != nil || len(b) != 32 {
		t.Fatal(stored)
	}
	for _, k := range keys {
		if k != stored {
			t.Fatalf("%q and %q", k, stored)
		}
	}
}

type brokenCRS struct{ *fakeCRS }

func (brokenCRS) Current(context.Context) (string, string, error) {
	return "", "", errors.New("broken directory")
}

func TestGuardErrorNamesShield(t *testing.T) {
	s, _ := newService(t, site("s1", "shop"))
	s.deps.CRS = brokenCRS{&fakeCRS{}}
	_, err := s.SitesGuard(t.Context())
	if err == nil || !strings.Contains(err.Error(), "shield") || !strings.Contains(err.Error(), "broken directory") {
		t.Fatalf("got %v", err)
	}
}

type failSwitch struct {
	fakeCRS
	calls int
}

func (f *failSwitch) Status(context.Context) (waf.CRSStatus, error) {
	return waf.CRSStatus{Installed: true, Version: "v4.30.0"}, nil
}

func (f *failSwitch) Switch(context.Context, string) (string, error) {
	f.calls++
	if f.calls > 1 {
		return "", errors.New("rollback switch failed")
	}
	return "v4.30.0", nil
}

type failRefresh struct{ *fakeSites }

func (failRefresh) Refresh(context.Context, string) error { return errors.New("edge refused") }

func TestCRSRollbackReportsBothErrors(t *testing.T) {
	s, fs := newService(t, site("s1", "shop"))
	crs := &failSwitch{}
	s.deps.CRS = crs
	s.deps.Sites = failRefresh{fs}
	_, err := s.UpdateCRS(t.Context(), "v4.31.0")
	if err == nil || !strings.Contains(err.Error(), "edge refused") || !strings.Contains(err.Error(), "rollback switch failed") {
		t.Fatalf("got %v", err)
	}
	if crs.calls != 2 {
		t.Fatal(crs.calls)
	}
}
