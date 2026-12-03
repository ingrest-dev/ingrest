package egress

import (
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestIgnoredFollowsSaves(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	save := func(st stored) {
		t.Helper()
		if err := w.s.save(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step, subnet string, ups ...string) {
		t.Helper()
		ign := w.s.ignored(ctx)
		skip, got := ign.subnet, ign.upstream
		if skip.String() != subnet || len(got) != len(ups) {
			t.Fatalf("%s: %v %v; want %s %v", step, skip, got, subnet, ups)
		}
		for _, u := range ups {
			if !got[netip.MustParseAddr(u)] {
				t.Fatalf("%s: %s missing from %v", step, u, got)
			}
		}
	}
	st := defaults()
	st.DNS.Enabled, st.DNS.Subnet = true, "10.253.0.0/24"
	st.DNSConfig.Upstreams, st.DNSConfig.Fallback, st.DNSConfig.Bootstrap = []string{"1.1.1.1"}, nil, nil
	save(st)
	check("first", "10.253.0.0/24", "1.1.1.1")

	raw, _ := json.Marshal(stored{})
	if err := w.st.Q.SetSetting(ctx, db.SetSettingParams{Key: settingsKey, Value: string(raw), UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	check("cached between saves", "10.253.0.0/24", "1.1.1.1")

	st.DNSConfig.Upstreams = []string{"9.9.9.9", "8.8.8.8"}
	save(st)
	check("upstreams changed", "10.253.0.0/24", "9.9.9.9", "8.8.8.8")

	st.DNS.Enabled = false
	save(st)
	check("dns off", "10.253.0.0/24")

	st.DNS.Subnet = ""
	save(st)
	check("no subnet", "invalid Prefix")
	if w.s.ignored(ctx).conn {
		t.Fatal("connections are off")
	}
	st.Conn.Enabled = true
	save(st)
	if !w.s.ignored(ctx).conn {
		t.Fatal("connections turned on must reach Observe without a restart")
	}
}
