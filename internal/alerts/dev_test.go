package alerts

import (
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
)

func TestDevSettingsSequence(t *testing.T) {
	h := &hook{}
	srv := httptest.NewServer(h)
	defer srv.Close()
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	var on []string
	s := newTestService(t, Deps{DevSettings: func() []string { return on }})
	s.now = func() time.Time { return now }
	ctx := t.Context()
	ch, _ := s.CreateChannel(ctx, hookInput(srv.URL))
	if _, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindDevSettings, Severity: SeverityCrit, Channels: []string{ch.ID}}); err != nil {
		t.Fatal(err)
	}
	step := func(name string, wantTitles []string, wantSent int) {
		t.Helper()
		now = now.Add(time.Minute)
		s.Evaluate(ctx)
		f, _, _ := s.Incidents(ctx, 20)
		var titles []string
		for _, i := range f {
			titles = append(titles, i.Title)
			if i.Detail[0] == '.' {
				t.Fatalf("%s: detail %q", name, i.Detail)
			}
		}
		slices.Sort(titles)
		if !slices.Equal(titles, wantTitles) {
			t.Fatalf("%s: firing %q, want %q", name, titles, wantTitles)
		}
		if got := h.events(); len(got) != wantSent {
			t.Fatalf("%s: sent %d, want %d", name, len(got), wantSent)
		}
	}
	flush := "Test setting dev.outbound_flush is on"
	twoFA := "Test setting dev.insecure_skip_2fa is on"
	step("no test settings", nil, 0)
	on = []string{"outbound_flush"}
	step("timer on", []string{flush}, 1)
	f, _, _ := s.Incidents(ctx, 20)
	if want := "Outbound connection data is flushed on a test timer. It is only for tests: remove it from the panel config (/opt/ingrest/etc/config.yaml by default) and restart the panel"; f[0].Detail != want {
		t.Fatalf("detail %q", f[0].Detail)
	}
	step("still on", []string{flush}, 1)
	on = []string{"insecure_skip_2fa", "outbound_flush"}
	step("second factor off as well", []string{twoFA, flush}, 2)
	on = []string{"insecure_skip_2fa"}
	step("timer removed", []string{twoFA}, 3)
	on = nil
	step("all removed", nil, 4)
	on = []string{"insecure_skip_2fa", "rate_limit_exempt", "firewall_confirm", "outbound_flush"}
	step("every setting", []string{"Test setting dev.firewall_confirm is on", twoFA, flush, "Test setting dev.rate_limit_exempt is on"}, 8)
}

func allDev() config.Dev {
	var d config.Dev
	v := reflect.ValueOf(&d).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int64:
			f.SetInt(int64(time.Second))
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"10.0.0.1"}))
		}
	}
	return d
}

func TestDevSettingsMessages(t *testing.T) {
	if n := len(allDev().Set()); n != reflect.TypeFor[config.Dev]().NumField() {
		t.Fatalf("Set lists %d of %d dev settings", n, reflect.TypeFor[config.Dev]().NumField())
	}
	for _, lang := range []string{"en", "ru"} {
		for _, name := range allDev().Set() {
			if key := "dev_settings." + name; catalog[lang][key] == "" {
				t.Errorf("%s: no text for %s", lang, key)
			}
		}
	}
}
