package firewall

import (
	"context"
	"testing"
)

func TestApplyCutByTheClientKeepsItsRollback(t *testing.T) {
	nft := &fakeNFT{}
	s := newService(t, nft)
	ctx, cancel := context.WithCancel(t.Context())
	nft.checkFn = func(string) ([]byte, error) {
		cancel()
		return nil, nil
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := s.Apply(ctx, cfg, false); err != nil {
		t.Fatalf("apply cut after the rules were loaded: %v", err)
	}
	st, err := s.State(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Pending == nil || !st.Pending.Config.Enabled {
		t.Fatalf("loaded rules without a pending change: %+v", st.Pending)
	}
	if s.timer == nil {
		t.Fatal("no rollback timer for the loaded rules")
	}
}
