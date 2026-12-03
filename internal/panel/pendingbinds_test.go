package panel

import (
	"slices"
	"testing"
)

func TestMergeBindsNeverCollide(t *testing.T) {
	devs := []string{"eth0", "wg0", "lo"}
	sets := [][]string{
		{":24817"},
		{"0.0.0.0:24817"},
		{"[::]:24817"},
		{":24817@eth0"},
		{"0.0.0.0:24817@eth0"},
		{"[::]:24817@eth0"},
		{":24817@wg0", ":24817@eth0"},
		{"0.0.0.0:24817@wg0", "0.0.0.0:24817@eth0"},
		{"[::]:24817@wg0"},
	}
	serves := func(binds []string, dev string, v6 bool) bool {
		return slices.ContainsFunc(binds, func(b string) bool {
			s := specOf(b)
			return (s.dev == "" || s.dev == dev) && (v6 && s.v6 || !v6 && s.v4)
		})
	}
	for _, cur := range sets {
		for _, next := range sets {
			out := mergeBinds(cur, next)
			for i, a := range out {
				for _, b := range out[i+1:] {
					x, y := specOf(a), specOf(b)
					if (x.dev == "" || y.dev == "" || x.dev == y.dev) && (x.v4 && y.v4 || x.v6 && y.v6) {
						t.Fatalf("%v + %v: %s and %s collide in %v", cur, next, a, b, out)
					}
				}
			}
			for _, dev := range devs {
				for _, v6 := range []bool{false, true} {
					want := serves(cur, dev, v6) || serves(next, dev, v6)
					if got := serves(out, dev, v6); got != want {
						t.Fatalf("%v + %v on %s v6=%v: serves %v, want %v (%v)", cur, next, dev, v6, got, want, out)
					}
				}
			}
			if slices.Equal(cur, next) && !slices.Equal(out, cur) {
				t.Fatalf("%v pending on itself: %v", cur, out)
			}
		}
	}
}

func TestPanelPendingSocketsOpenNextToCurrent(t *testing.T) {
	r := newListenRig(t)
	eth := via("192.0.2.10:24817")
	steps := []struct {
		name  string
		fam   string
		ifs   []string
		binds []string
	}{
		{"ipv4 only", FamilyIPv4, nil, nil},
		{"both on wg0 from eth0", FamilyBoth, []string{"wg0"}, []string{"0.0.0.0:24817", "[::]:24817@wg0"}},
		{"ipv4 on eth0", FamilyIPv4, []string{"eth0"}, nil},
		{"both on wg0 from eth0", FamilyBoth, []string{"wg0"}, []string{"0.0.0.0:24817@eth0", ":24817@wg0"}},
		{"ipv6 everywhere from eth0 ipv4", FamilyIPv6, nil, []string{"0.0.0.0:24817@eth0", "[::]:24817"}},
	}
	for _, st := range steps {
		if err := r.set(eth, st.fam, false, st.ifs...); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if st.binds == nil {
			if r.svc.pending != nil {
				r.svc.expire(r.svc.seq)
			}
			r.check(st.name, st.fam, st.ifs...)
			continue
		}
		if r.svc.pending == nil || !slices.Equal(r.binds, st.binds) {
			t.Fatalf("%s: pending %v, binds %v, want %v", st.name, r.svc.pending != nil, r.binds, st.binds)
		}
		r.svc.expire(r.svc.seq)
		if !slices.Equal(r.binds, r.cfg.Binds()) {
			t.Fatalf("%s expired: binds %v, config %v", st.name, r.binds, r.cfg.Binds())
		}
	}
}

func TestPanelPendingKeepsTheCallerSocket(t *testing.T) {
	r := newListenRig(t)
	eth := via("192.0.2.10:24817")
	if err := r.set(eth, FamilyBoth, false, "eth0"); err != nil {
		t.Fatal(err)
	}
	r.check("eth0", "", "eth0")

	r.refuse["0.0.0.0:24817@eth0"] = true
	err := r.set(eth, FamilyIPv6, false)
	if !refused(err, "listen") {
		t.Fatalf("pending that lost the caller socket: %v", err)
	}
	if r.svc.pending != nil {
		t.Fatal("a pending change that lost the caller socket stayed")
	}
	r.check("rolled back", "", "eth0")
	delete(r.refuse, "0.0.0.0:24817@eth0")

	r.refuse[":24817@wg0"] = true
	if err := r.set(eth, FamilyBoth, false, "wg0"); err != nil {
		t.Fatalf("a new socket that does not open yet: %v", err)
	}
	if r.svc.pending == nil {
		t.Fatal("a pending interface that is not up yet was refused")
	}
	delete(r.refuse, ":24817@wg0")
	r.svc.expire(r.svc.seq)
	r.check("expired", "", "eth0")

	if err := r.set(eth, FamilyIPv6, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.binds, []string{"0.0.0.0:24817@eth0", "[::]:24817"}) {
		t.Fatalf("binds %v", r.binds)
	}
	r.svc.expire(r.svc.seq)

	if err := r.set(eth, FamilyBoth, false, "eth0", "wg0"); err != nil {
		t.Fatal(err)
	}
	r.check("eth0 and wg0", "", "eth0", "wg0")
	r.refuse[":24817@wg0"] = true
	r.refuse["0.0.0.0:24817@wg0"] = true
	if err := r.set(eth, FamilyIPv6, false); err != nil {
		t.Fatalf("a current socket that was never open refused the pending change: %v", err)
	}
	if r.svc.pending == nil {
		t.Fatal("cutting off ipv4 did not wait for a confirmation")
	}
}
