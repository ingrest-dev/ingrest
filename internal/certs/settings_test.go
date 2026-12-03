package certs

import "testing"

func TestApplySettings(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	in := certSettingsBody{Email: "a@example.com", EAB: []eabItem{{CA: "zerossl", KID: "k", HMAC: "c2VjcmV0"}}}
	if err := s.applySettings(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.EAB[0].HMAC = ""
	if err := s.applySettings(ctx, in); err != nil {
		t.Fatalf("keep hmac: %v", err)
	}
	st, _ := s.Settings(ctx)
	h, err := s.openHMAC(st.EAB[0].HMAC)
	if err != nil || h != "c2VjcmV0" {
		t.Fatalf("hmac %q %v", h, err)
	}
	in.EAB[0].KID = "other"
	if err := s.applySettings(ctx, in); err == nil {
		t.Fatal("new kid without hmac accepted")
	}
}
