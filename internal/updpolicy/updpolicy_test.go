package updpolicy

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestLoadDerivesUntilSaved(t *testing.T) {
	st := storetest.Open(t)
	set := func(k, v string) {
		if err := st.Q.SetSetting(t.Context(), db.SetSettingParams{Key: k, Value: v, UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	load := func() UpdatePolicy {
		p, err := Load(t.Context(), st)
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(p); err != nil {
			t.Fatalf("loaded policy invalid: %v", err)
		}
		return p
	}
	p := load()
	if p.Panel.When != WhenNotify || p.OS.When != WhenNotify || !p.RemoveUnused || p.Window != relchan.DefaultWindow {
		t.Fatalf("defaults %+v", p)
	}
	for _, step := range []struct {
		auto string
		want KindPolicy
	}{
		{"off", KindPolicy{relchan.WhatMinor, WhenNotify}},
		{"security", KindPolicy{relchan.WhatSecurity, WhenNow}},
		{"window", KindPolicy{relchan.WhatMinor, WhenWindow}},
	} {
		set(panelKey, `{"channel":"stable","auto":"`+step.auto+`"}`)
		if p := load(); p.Panel != step.want || p.Deps != step.want || p.Tools != step.want || PanelAuto(p.Panel) != step.auto {
			t.Fatalf("%s: %+v", step.auto, p)
		}
	}
	set(osKey, `{"enabled":true,"reboot":true,"remove_unused":false}`)
	if p := load(); p.OS.When != WhenNow || !p.Reboot || p.RemoveUnused {
		t.Fatalf("os %+v", p)
	}
	p = load()
	p.Panel = KindPolicy{relchan.WhatMinor, WhenNow}
	p.Window = "22:15"
	if err := Save(t.Context(), st, p); err != nil {
		t.Fatal(err)
	}
	set(panelKey, `{"channel":"stable","auto":"off"}`)
	if got := load(); got != p {
		t.Fatalf("stored policy lost: %+v", got)
	}
	set(Key, `{"window":"03:00","panel":{"what":"all","when":"notify"},"deps":{"what":"patch","when":"window"},"os":{"what":"security","when":"notify"},"docker":{"what":"patch","when":"notify"}}`)
	if got := load(); got.Tools != got.Deps || got.Tools != (KindPolicy{relchan.WhatPatch, WhenWindow}) {
		t.Fatalf("a policy saved before tools existed: tools %+v deps %+v", got.Tools, got.Deps)
	}
	p.Tools = KindPolicy{relchan.WhatSecurity, WhenNow}
	if err := Save(t.Context(), st, p); err != nil {
		t.Fatal(err)
	}
	if got := load(); got != p || got.Tools == got.Deps {
		t.Fatalf("tools policy lost: %+v", got)
	}
	p.Deps.When = WhenNotify
	if err := Save(t.Context(), st, p); err != nil {
		t.Fatal(err)
	}
	if got := load(); got.Tools != (KindPolicy{relchan.WhatSecurity, WhenNow}) {
		t.Fatalf("a deps edit moved tools: %+v", got.Tools)
	}
	bad := p
	bad.Tools.When = "soon"
	if err := Save(t.Context(), st, bad); err == nil {
		t.Fatal("invalid tools policy saved")
	}
	p.Docker.When = WhenNow
	if err := Save(t.Context(), st, p); err == nil {
		t.Fatal("docker now saved")
	}
	if !(KindPolicy{relchan.WhatPatch, WhenWindow}).Takes("29.1.2", "29.1.3", false) || (KindPolicy{relchan.WhatPatch, WhenWindow}).Takes("29.1.2", "29.2.0", false) {
		t.Fatal("takes")
	}
}

func TestTakesNeverDowngrades(t *testing.T) {
	for _, what := range []string{relchan.WhatAll, relchan.WhatMinor, relchan.WhatPatch, relchan.WhatSecurity} {
		k := KindPolicy{What: what, When: WhenNow}
		for _, c := range [][2]string{{"1.31.12.1", "1.31.11.3"}, {"1.31.12.1", "1.31.12"}, {"0.2.0", "0.1.9"}, {"18.7", "18.6"}} {
			if k.Takes(c[0], c[1], true) {
				t.Errorf("%s takes %s → %s", what, c[0], c[1])
			}
		}
		if !k.Takes("1.31.11.3", "1.31.11.3", true) || !k.Takes("1.31.11.3", "1.31.11.4", true) {
			t.Errorf("%s refuses a rebuild or an upgrade", what)
		}
	}
}
