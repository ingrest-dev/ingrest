package minisign

import "testing"

func TestRoundTrip(t *testing.T) {
	pub, sec, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	sk, err := ParseSecretKey(sec.String())
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ParsePublicKey(pub.String())
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("release manifest")
	sig := sk.Sign(msg, "timestamp:1 file:stable.json")
	trusted, err := pk.VerifyTrusted(msg, sig)
	if err != nil || trusted != "timestamp:1 file:stable.json" {
		t.Fatalf("verify: %q %v", trusted, err)
	}
	if err := pk.Verify([]byte("tampered"), sig); err == nil {
		t.Fatal("tampered message verified")
	}
	other, _, _ := GenerateKey()
	if err := other.Verify(msg, sig); err == nil {
		t.Fatal("verified with another key")
	}
}
