package apps

import "testing"

func TestTLSNormalizeAndPreview(t *testing.T) {
	sp := validSpec()
	sp.Run.Domain, sp.Run.TLS, sp.Run.Certificate = "", true, "c1"
	if err := sp.normalize(); err != nil || sp.Run.TLS || sp.Run.Certificate != "" {
		t.Fatalf("tls without a domain kept: %v %+v", err, sp.Run)
	}
	sp = validSpec()
	sp.Run.Certificate = " c1 "
	if err := sp.normalize(); err != nil || !sp.Run.TLS || sp.Run.Certificate != "c1" {
		t.Fatalf("a certificate implies tls: %v %+v", err, sp.Run)
	}
	sp = validSpec()
	sp.Run.TLS, sp.Run.Certificate = true, "own"
	sp.Preview = &AppPreview{Enabled: true, Domain: "p.example.com"}
	pv := previewSpec(sp, PreviewInfo{Ref: "x", Domain: "shop-pr-1.p.example.com"})
	if pv.Run.TLS || pv.Run.Certificate != "" {
		t.Fatalf("preview took the parent certificate: %+v", pv.Run)
	}
	sp.Preview.Certificate = "wild"
	pv = previewSpec(sp, PreviewInfo{Ref: "x", Domain: "shop-pr-1.p.example.com"})
	if !pv.Run.TLS || pv.Run.Certificate != "wild" {
		t.Fatalf("preview without the wildcard: %+v", pv.Run)
	}
}
