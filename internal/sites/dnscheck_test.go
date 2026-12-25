package sites

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestDNSCheckWarnsAboutTheFirewall(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	hint := ""
	s.SetInboundHint(func(context.Context) string { return hint })
	for _, step := range []string{"", "the firewall geo_block drops US", ""} {
		hint = step
		res, err := s.CheckDNS(ctx, []string{"web.invalid"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 1 || res.Items[0].Status != "missing" {
			t.Fatalf("%q: items %+v", step, res.Items)
		}
		want := []string(nil)
		if step != "" {
			want = []string{step}
		}
		if !slices.Equal(res.Warnings, want) {
			t.Fatalf("%q: warnings %v", step, res.Warnings)
		}
		if strings.Contains(strings.Join(res.Warnings, ""), "geo_block") != (step != "") {
			t.Fatalf("%q: %v", step, res.Warnings)
		}
	}
}

func TestDNSCheckKnowsTheExternalAddress(t *testing.T) {
	s := newService(t)
	plain, err := s.CheckDNS(t.Context(), []string{"web.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{"9.9.9.9", ""} {
		s.SetExternal(func() string { return ext })
		res, err := s.CheckDNS(t.Context(), []string{"web.invalid"})
		if err != nil {
			t.Fatal(err)
		}
		want := plain.Local
		if ext != "" {
			want = append([]string{ext}, plain.Local...)
		}
		if !slices.Equal(res.Local, want) {
			t.Fatalf("%q: local %v, want %v", ext, res.Local, want)
		}
	}
}
