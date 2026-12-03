package panel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/server"
)

const (
	ConfirmWindow = 3 * time.Minute
	ConfirmPage   = "/settings#panel"
)

var (
	ErrNoPending    = errors.New("no pending panel access change")
	ErrConfirmFrom  = errors.New("confirm from an address the new setting keeps: open one of the pending URLs")
	ErrConfirmLocal = errors.New("the local socket cannot prove the new setting works: open one of the pending URLs and confirm there")
	ErrPanelDomain  = errors.New("the web server serves the panel domain on 443 to everyone, so limiting the panel port to interfaces leaves it open; turn the web server off for the domain first")
	ErrPendingPort  = errors.New("change the port and the interfaces in separate steps")
	ErrConfirmEdge  = errors.New("confirm on the panel domain through the web server: open the pending URL and confirm there")
	ErrEdgeOnly     = errors.New("the panel port is closed or closing, so the web server at the panel domain is the only way in; open the port first (edge_only false, or cancel the pending change)")
)

type PanelPending struct {
	Listen   PanelListen `json:"listen" doc:"Interfaces and IP versions waiting for confirmation"`
	EdgeOnly bool        `json:"edge_only,omitempty" doc:"The change closes the panel port; confirm on the panel domain through the web server"`
	Expires  time.Time   `json:"expires"`
	URLs     []string    `json:"urls" doc:"Open one of these and confirm there; without confirmation the change is dropped when it expires"`
}

type pendingAccess struct {
	plan    listenPlan
	expires time.Time
	timer   *time.Timer
}

func (s *Service) window() time.Duration {
	if s.d.ConfirmWindow > 0 {
		return s.d.ConfirmWindow
	}
	return ConfirmWindow
}

func (s *Service) startPending(lp listenPlan) {
	s.dropPending()
	s.seq++
	seq := s.seq
	w := s.window()
	s.pending = &pendingAccess{plan: lp, expires: time.Now().Add(w)}
	s.snap.Store(s.pending)
	s.pending.timer = time.AfterFunc(w, func() { s.expire(seq) })
	s.applyBinds()
}

func (s *Service) dropPending() bool {
	if s.pending == nil {
		return false
	}
	s.pending.timer.Stop()
	s.pending = nil
	s.snap.Store(nil)
	return true
}

func (s *Service) expire(seq int) {
	s.mu.Lock()
	if s.seq != seq || s.pending == nil {
		s.mu.Unlock()
		return
	}
	s.pending = nil
	s.snap.Store(nil)
	s.applyBinds()
	s.mu.Unlock()
	s.notifyAccess(context.Background())
}

func (s *Service) bindsFor(lp listenPlan) []string {
	next := *s.d.Config
	next.ListenFamily, next.ListenInterfaces = lp.family, lp.interfaces
	return next.Binds()
}

func (s *Service) wantBinds() []string {
	cur := s.d.Config.Binds()
	if s.pending == nil {
		return cur
	}
	return mergeBinds(cur, s.bindsFor(s.pending.plan))
}

func (s *Service) applyBinds() {
	if s.d.SetBinds != nil {
		s.d.SetBinds(s.wantBinds())
	}
}

type bindSpec struct {
	v4, v6    bool
	dev, port string
	literal   bool
}

func specOf(b string) bindSpec {
	addr, dev, _ := strings.Cut(b, "@")
	host, port, _ := net.SplitHostPort(addr)
	sp := bindSpec{dev: dev, port: port}
	switch host {
	case "":
		sp.v4, sp.v6 = true, true
	case "0.0.0.0":
		sp.v4 = true
	case "::":
		sp.v6 = true
	default:
		sp.literal = true
	}
	return sp
}

func (b bindSpec) empty() bool { return !b.v4 && !b.v6 }

func (b *bindSpec) drop(o bindSpec) {
	b.v4 = b.v4 && !o.v4
	b.v6 = b.v6 && !o.v6
}

func (b bindSpec) String() string {
	host := ""
	switch {
	case b.v4 && !b.v6:
		host = "0.0.0.0"
	case b.v6 && !b.v4:
		host = "::"
	}
	out := net.JoinHostPort(host, b.port)
	if b.dev != "" {
		out += "@" + b.dev
	}
	return out
}

func mergeBinds(cur, next []string) []string {
	out := make([]bindSpec, 0, len(cur)+len(next))
	for _, b := range slices.Concat(cur, next) {
		if specOf(b).literal {
			return appendMissing(slices.Clone(cur), next)
		}
	}
	for _, b := range cur {
		out = append(out, specOf(b))
	}
	for _, b := range next {
		p := specOf(b)
		for _, o := range out {
			if o.port == p.port && (o.dev == "" || o.dev == p.dev) {
				p.drop(o)
			}
		}
		if p.empty() {
			continue
		}
		if p.dev == "" {
			for i := range out {
				if out[i].dev != "" && out[i].port == p.port {
					out[i].drop(p)
				}
			}
			out = slices.DeleteFunc(out, bindSpec.empty)
		}
		out = append(out, p)
	}
	binds := make([]string, 0, len(out))
	for _, b := range out {
		binds = append(binds, b.String())
	}
	return binds
}

func lostCurrent(cur, before, open []string) bool {
	if slices.ContainsFunc(cur, func(b string) bool { return specOf(b).literal }) {
		return slices.ContainsFunc(cur, func(b string) bool { return slices.Contains(before, b) && !slices.Contains(open, b) })
	}
	devs := []string{""}
	for _, b := range slices.Concat(cur, before, open) {
		if d := specOf(b).dev; !slices.Contains(devs, d) {
			devs = append(devs, d)
		}
	}
	serves := func(binds []string, dev string, v6 bool) bool {
		return slices.ContainsFunc(binds, func(b string) bool {
			sp := specOf(b)
			return (sp.dev == "" || sp.dev == dev) && (v6 && sp.v6 || !v6 && sp.v4)
		})
	}
	for _, dev := range devs {
		for _, v6 := range []bool{false, true} {
			if serves(cur, dev, v6) && serves(before, dev, v6) && !serves(open, dev, v6) {
				return true
			}
		}
	}
	return false
}

func appendMissing(out, add []string) []string {
	for _, b := range add {
		if !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

func (s *Service) pendingView() *PanelPending {
	p := s.snap.Load()
	if p == nil {
		return nil
	}
	lp := p.plan
	fam := lp.family
	if fam == "" {
		fam = FamilyBoth
	}
	v := &PanelPending{Listen: PanelListen{Family: fam, Interfaces: append([]string{}, lp.interfaces...)}, EdgeOnly: lp.edgeOnly, Expires: p.expires, URLs: []string{}}
	to := "?to=" + url.QueryEscape(ConfirmPage)
	if lp.edgeOnly {
		if lp.edgeURL != "" {
			v.URLs = append(v.URLs, lp.edgeURL+to)
		}
		return v
	}
	for _, host := range s.urlHostsFor(lp.family, lp.interfaces) {
		v.URLs = append(v.URLs, "https://"+net.JoinHostPort(host, strconv.Itoa(s.port()))+s.d.Config.EntryPath+to)
	}
	return v
}

func (s *Service) Confirm(ctx context.Context, local, client netip.Addr) (*PanelAccessView, error) {
	s.mu.Lock()
	if s.pending == nil {
		s.mu.Unlock()
		return nil, ErrNoPending
	}
	lp := s.pending.plan
	if lp.edgeOnly && !server.ViaEdge(ctx) {
		s.mu.Unlock()
		return nil, ErrConfirmEdge
	}
	if !lp.edgeOnly && !local.IsValid() {
		s.mu.Unlock()
		return nil, ErrConfirmLocal
	}
	if !lp.edgeOnly && (server.OnPublic(ctx) || !s.reaches(ctx, lp, local)) {
		s.mu.Unlock()
		return nil, ErrConfirmFrom
	}
	s.dropPending()
	_, err := s.switchListen(lp)
	if err != nil {
		s.applyBinds()
	}
	s.mu.Unlock()
	s.notifyAccess(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	return s.Access(ctx, client)
}

func (s *Service) Cancel(ctx context.Context, client netip.Addr) (*PanelAccessView, error) {
	s.mu.Lock()
	dropped := s.dropPending()
	if dropped {
		s.applyBinds()
	}
	s.mu.Unlock()
	if dropped {
		s.notifyAccess(context.WithoutCancel(ctx))
	}
	return s.Access(ctx, client)
}

func (s *Service) AudienceInterfaces() []string {
	cur := s.d.Config.ListenInterfaces
	if len(cur) == 0 {
		return nil
	}
	out := slices.Clone(cur)
	if p := s.snap.Load(); p != nil {
		if len(p.plan.interfaces) == 0 {
			return nil
		}
		for _, n := range p.plan.interfaces {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (s *Service) narrowed() bool {
	if len(s.d.Config.ListenInterfaces) > 0 {
		return true
	}
	p := s.snap.Load()
	return p != nil && len(p.plan.interfaces) > 0
}
