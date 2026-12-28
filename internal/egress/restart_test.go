package egress

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/geoip"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestPointsAtMatchesWholeAddresses(t *testing.T) {
	for _, c := range []struct {
		conf string
		want bool
	}{
		{resolvedConf("10.253.0.1"), true},
		{resolvedConf("10.253.0.10"), false},
		{"[Resolve]\nDNS=1.1.1.1 10.253.0.1\n", true},
		{"[Resolve]\n#DNS=10.253.0.1\n", false},
		{"[Resolve]\nFallbackDNS=10.253.0.1\n", false},
		{"", false},
	} {
		if got := pointsAt([]byte(c.conf), "10.253.0.1"); got != c.want {
			t.Errorf("%q: %v, want %v", c.conf, got, c.want)
		}
	}
}

func TestRemoveUnitReportsRouteErrors(t *testing.T) {
	w := newWorld(t)
	w.h.runFail = func(call string) error {
		if strings.HasPrefix(call, "ip route del") {
			return errors.New("ip: exit status 2: RTNETLINK answers: No such process")
		}
		return nil
	}
	if err := w.s.removeUnit(t.Context(), subnet); err != nil {
		t.Fatalf("a route that is already gone must not fail: %v", err)
	}
	w.h.runFail = func(call string) error {
		if strings.HasPrefix(call, "ip route del") {
			return errors.New("ip: exit status 2: RTNETLINK answers: Operation not permitted")
		}
		return nil
	}
	if err := w.s.removeUnit(t.Context(), subnet); err == nil {
		t.Fatal("a route left behind must fail the removal")
	}
	w.h.runFail = nil
	if err := w.s.removeUnit(t.Context(), subnet); err != nil {
		t.Fatal(err)
	}
}

func TestRestartStaleRestartsStoppedContainers(t *testing.T) {
	w := newWorld(t)
	w.state(t, func(st *stored) {
		dnsOn(st)
		st.DNS.Stale = map[string]string{runtimeDocker: "1"}
	})
	var restarted []string
	w.s.d.Restart = func(_ context.Context, _, id string) error {
		restarted = append(restarted, id)
		return nil
	}
	stopOnRestart := func(listErr error) {
		w.dockerFail = func(dns []string) error {
			w.docker = dns
			w.list[0].State = "exited"
			w.listErr = listErr
			return nil
		}
	}
	reset := func() {
		w.list[0].State, w.listErr, w.docker, restarted = "running", nil, nil, nil
	}
	logf := func(string) {}

	w.listErr = errors.New("docker is busy")
	if err := w.s.restartStale(t.Context(), logf); err == nil || w.docker != nil {
		t.Fatalf("without the first inventory the daemon must not restart: %v docker %v", err, w.docker)
	}

	reset()
	stopOnRestart(errors.New("docker is starting"))
	if err := w.s.restartStale(t.Context(), logf); err == nil || len(restarted) != 0 {
		t.Fatalf("a failed second inventory must fail the job: %v restarted %v", err, restarted)
	}

	reset()
	stopOnRestart(nil)
	if err := w.s.restartStale(t.Context(), logf); err != nil || !slices.Equal(restarted, []string{"a"}) {
		t.Fatalf("restart: %v restarted %v", err, restarted)
	}
	if !slices.Equal(w.docker, []string{"10.253.0.1"}) {
		t.Fatalf("docker dns %v", w.docker)
	}
}

func TestClearDataWaitsForARunningFlush(t *testing.T) {
	w := newWorld(t)
	w.state(t, dnsOn)
	inside, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.s.d.GeoIP = func(netip.Addr) geoip.Info {
		once.Do(func() {
			close(inside)
			<-release
		})
		return geoip.Info{}
	}
	w.s.buf.addFlow(destKey{workload: "w", ip: netip.MustParseAddr("1.1.1.1"), proto: "tcp"})
	flushed := make(chan struct{})
	go func() {
		w.s.flush(context.Background(), stored{})
		close(flushed)
	}()
	<-inside
	cleared := make(chan error, 1)
	go func() { cleared <- w.s.ClearData(context.Background()) }()
	select {
	case err := <-cleared:
		t.Fatalf("the clear finished while a flush held taken rows: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-flushed
	if err := <-cleared; err != nil {
		t.Fatal(err)
	}
	ips, err := w.s.d.Store.Q.ListEgressIPs(t.Context(), db.ListEgressIPsParams{NodeID: store.LocalNode, Workload: "w"})
	if err != nil || len(ips) != 0 {
		t.Fatalf("rows taken before the clear came back: %v %v", err, ips)
	}
}

func TestStopSavesTheLastConnections(t *testing.T) {
	w := newWorld(t)
	w.s.drainGap, w.s.flushGap = time.Hour, time.Hour
	w.s.buf.addFlow(destKey{workload: "w", ip: netip.MustParseAddr("1.1.1.1"), proto: "tcp"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.s.active(ctx, stored{})
	ips, err := w.s.d.Store.Q.ListEgressIPs(t.Context(), db.ListEgressIPsParams{NodeID: store.LocalNode, Workload: "w"})
	if err != nil || len(ips) != 1 {
		t.Fatalf("saved %v: %v", ips, err)
	}
}
