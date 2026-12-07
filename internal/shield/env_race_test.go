package shield

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

func TestEditDuringTrustedSwitchLeavesFreshRender(t *testing.T) {
	m := newShMachine(t)
	opts := Options{Actor: "test"}
	if _, err := m.sh.SetSiteMode(m.ctx, opts, m.siteIDs["app"], ModeChallenge); err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	reading, resume := make(chan struct{}), make(chan struct{})
	m.sh.deps.TrustedBots = func(context.Context) bool {
		v := m.trusted.Load()
		if armed.CompareAndSwap(true, false) {
			close(reading)
			<-resume
		}
		return v
	}
	armed.Store(true)
	edited := make(chan error, 1)
	go func() {
		_, err := m.sh.SetChallenge(m.ctx, opts, Challenge{Bits: 17, TTL: 600})
		edited <- err
	}()
	<-reading
	m.trusted.Store(false)
	switched := make(chan error, 1)
	go func() { switched <- m.refresh() }()
	select {
	case err := <-switched:
		switched <- err
	case <-time.After(200 * time.Millisecond):
	}
	close(resume)
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	res, err := m.sh.mutate(m.ctx, Options{Actor: "test", DryRun: true}, "check", func(*Config) (*ShieldRule, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatalf("an edit that read the switch before it flipped left a stale render:\n%s", res.Diff)
	}
}

func (m *shMachine) refresh() error {
	_, err := m.sites.ApplyGuard(m.ctx, sites.Options{Actor: "system"}, "refresh", m.sh.SitesGuard, nil)
	return err
}

type racySites struct {
	*sites.Service
	before func()
}

func (r *racySites) ApplyGuard(ctx context.Context, opts sites.Options, message string, build func(context.Context) (sites.Guard, error), commit edge.Commit) (*sites.Result, error) {
	if f := r.before; f != nil {
		r.before = nil
		f()
	}
	return r.Service.ApplyGuard(ctx, opts, message, build, commit)
}

func TestEditRacingSiteDeleteMatchesSerialOrder(t *testing.T) {
	edits := map[string]func(m *shMachine, id string) error{
		"mode": func(m *shMachine, id string) error {
			_, err := m.sh.SetSiteMode(m.ctx, Options{Actor: "test"}, id, ModeChallenge)
			return err
		},
		"rule": func(m *shMachine, id string) error {
			_, err := m.sh.CreateRule(m.ctx, Options{Actor: "test"}, ShieldRule{
				Name: "r", Action: ActionBlock, Sites: []string{id},
				Conditions: []ShieldCondition{{Field: "path", Op: "starts", Values: []string{"/admin"}}},
			})
			return err
		},
	}
	for name, edit := range edits {
		for _, racy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/racy=%v", name, racy), func(t *testing.T) {
				m := newShMachine(t)
				id := m.siteIDs["app"]
				del := func() {
					if _, err := m.sites.Delete(m.ctx, id, sudo); err != nil {
						t.Fatal(err)
					}
				}
				if racy {
					m.sh.deps.Sites = &racySites{Service: m.sites, before: del}
				}
				if err := edit(m, id); err != nil {
					t.Fatalf("edit: %v", err)
				}
				if !racy {
					del()
				}
				rapid.Check(t, func(rt *rapid.T) {
					m.resync(rt)
					m.check(rt)
				})
			})
		}
	}
}
