package updates

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

type fakePanelSettings struct {
	us    panel.UpdateSettings
	saves int
}

func (f *fakePanelSettings) UpdateSettings(context.Context) (panel.UpdateSettings, error) {
	return f.us, nil
}

func (f *fakePanelSettings) SaveUpdateSettings(_ context.Context, in panel.UpdateSettings) error {
	f.us = in
	f.saves++
	return nil
}

func TestPolicyEditSequence(t *testing.T) {
	st := newStore(t)
	osu := &fakeOS{}
	ps := &fakePanelSettings{us: panel.UpdateSettings{Channel: "beta", Auto: "off"}}
	changes := 0
	svc := New(Deps{Store: st, OS: osu, PanelSettings: ps, OnChange: func() { changes++ }})
	ctx := t.Context()

	v, err := svc.PolicyView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v.Stored || v.Policy.Window != relchan.DefaultWindow || v.Policy.Panel.When != updpolicy.WhenNotify || v.Policy.OS.When != updpolicy.WhenNotify || !v.OSSupported {
		t.Fatalf("derived %+v", v)
	}

	edit := func(f func(p *updpolicy.UpdatePolicy)) updpolicy.UpdatePolicy {
		p, err := svc.Policy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f(&p)
		return p
	}
	steps := []struct {
		name     string
		edit     func(p *updpolicy.UpdatePolicy)
		err      string
		osSaves  int
		panelSet int
	}{
		{"panel in the window", func(p *updpolicy.UpdatePolicy) {
			p.Panel = updpolicy.KindPolicy{What: relchan.WhatMinor, When: updpolicy.WhenWindow}
		}, "", 0, 1},
		{"panel only widens what", func(p *updpolicy.UpdatePolicy) { p.Panel.What = relchan.WhatAll }, "", 0, 2},
		{"os in the window", func(p *updpolicy.UpdatePolicy) { p.OS.When = updpolicy.WhenWindow; p.Window = "23:30" }, "", 1, 2},
		{"reboot on", func(p *updpolicy.UpdatePolicy) { p.Reboot = true }, "", 2, 2},
		{"web server now", func(p *updpolicy.UpdatePolicy) { p.Deps.When = updpolicy.WhenNow }, "", 2, 2},
		{"docker now refused", func(p *updpolicy.UpdatePolicy) { p.Docker.When = updpolicy.WhenNow }, "docker.when", 2, 2},
		{"os patch refused", func(p *updpolicy.UpdatePolicy) { p.OS.What = relchan.WhatPatch }, "os.what", 2, 2},
		{"bad window refused", func(p *updpolicy.UpdatePolicy) { p.Window = "24:00" }, "window", 2, 2},
		{"os off", func(p *updpolicy.UpdatePolicy) { p.OS.When = updpolicy.WhenNotify }, "", 3, 2},
		{"reboot change while os off", func(p *updpolicy.UpdatePolicy) { p.Reboot = false }, "", 3, 2},
		{"panel back to notify", func(p *updpolicy.UpdatePolicy) { p.Panel.When = updpolicy.WhenNotify }, "", 3, 3},
		{"os now again", func(p *updpolicy.UpdatePolicy) { p.OS.When = updpolicy.WhenNow }, "", 4, 3},
		{"file edited outside, same policy", func(*updpolicy.UpdatePolicy) { osu.changed = true }, "", 5, 3},
		{"window moves the reboot time", func(p *updpolicy.UpdatePolicy) { p.Window = "02:00"; p.Reboot = true }, "", 6, 3},
		{"window moves again", func(p *updpolicy.UpdatePolicy) { p.Window = "03:00" }, "", 7, 3},
		{"no reboot, window moves", func(p *updpolicy.UpdatePolicy) { p.Reboot = false }, "", 8, 3},
		{"window alone changes nothing on the OS", func(p *updpolicy.UpdatePolicy) { p.Window = "01:00" }, "", 8, 3},
		{"os distro updates", func(p *updpolicy.UpdatePolicy) { p.OS.What = osupdates.ScopeDistro }, "", 9, 3},
		{"os every repository", func(p *updpolicy.UpdatePolicy) { p.OS.What = osupdates.ScopeAll }, "", 10, 3},
		{"os minor refused", func(p *updpolicy.UpdatePolicy) { p.OS.What = relchan.WhatMinor }, "os.what", 10, 3},
		{"os off keeps the scope", func(p *updpolicy.UpdatePolicy) { p.OS.When = updpolicy.WhenNotify }, "", 11, 3},
		{"scope change while os off", func(p *updpolicy.UpdatePolicy) { p.OS.What = osupdates.ScopeDistro }, "", 11, 3},
		{"os on with distro", func(p *updpolicy.UpdatePolicy) { p.OS.When = updpolicy.WhenNow }, "", 12, 3},
		{"os back to security", func(p *updpolicy.UpdatePolicy) { p.OS.What = osupdates.ScopeSecurity }, "", 13, 3},
	}
	var want updpolicy.UpdatePolicy
	saved := 0
	for _, s := range steps {
		p := edit(s.edit)
		if s.name == "file edited outside, same policy" {
			if v, err := svc.PolicyView(ctx); err != nil || !v.OSPending {
				t.Fatalf("%s: edited file not pending (%v)", s.name, err)
			}
		}
		err := svc.SavePolicy(ctx, io.Discard, p)
		var fe *fielderr.Error
		switch {
		case s.err == "" && err != nil:
			t.Fatalf("%s: %v", s.name, err)
		case s.err != "" && (!errors.As(err, &fe) || fe.Field != s.err):
			t.Fatalf("%s: want %s error, got %v", s.name, s.err, err)
		case s.err == "":
			want = p
			saved++
		}
		got, err := svc.Policy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: stored %+v, want %+v", s.name, got, want)
		}
		if len(osu.saved) != s.osSaves || ps.saves != s.panelSet || changes != saved {
			t.Fatalf("%s: os saves %d panel saves %d changes %d", s.name, len(osu.saved), ps.saves, changes)
		}
		if ps.us.Channel != "beta" || ps.us.Auto != updpolicy.PanelAuto(got.Panel) {
			t.Fatalf("%s: panel settings %+v", s.name, ps.us)
		}
		if n := len(osu.saved); n > 0 {
			last := osu.saved[n-1]
			if last.Reboot && last.RebootTime != got.Win().End() && got.OS.When != updpolicy.WhenNotify {
				t.Fatalf("%s: reboot at %s, window ends %s", s.name, last.RebootTime, got.Win().End())
			}
			if last.Enabled != (got.OS.When != updpolicy.WhenNotify) || last.Window != (got.OS.When == updpolicy.WhenWindow) || (last.Enabled && osupdates.ScopeOf(last.Scope) != got.OS.What) {
				t.Fatalf("%s: os settings %+v for %+v", s.name, last, got.OS)
			}
		}
	}
	if osu.saved[1].RebootTime != "00:30" || !osu.saved[1].Reboot {
		t.Fatalf("reboot settings %+v", osu.saved[1])
	}

	v, err = svc.PolicyView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Stored || v.OSPending || v.WindowEnd != "02:00" || v.NextWindow.Hour() != 1 || v.NextWindow.Before(time.Now()) {
		t.Fatalf("view %+v", v)
	}

	osu.unsupported = true
	p := edit(func(p *updpolicy.UpdatePolicy) { p.OS.When = updpolicy.WhenWindow })
	var fe *fielderr.Error
	if err := svc.SavePolicy(ctx, io.Discard, p); !errors.As(err, &fe) || fe.Field != "os.when" {
		t.Fatalf("unsupported OS: %v", err)
	}
	if got, _ := svc.Policy(ctx); got != want {
		t.Fatal("refused policy was stored")
	}
}
