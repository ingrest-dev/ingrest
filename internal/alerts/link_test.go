package alerts

import "testing"

func TestEgressLinkFollowsThePage(t *testing.T) {
	for kind, want := range map[string]string{
		KindEgressNew:   "/outbound",
		KindEgressNoDNS: "/outbound",
		KindEgressBlock: "/outbound",
		KindDNSNXDomain: "/dns#names",
		KindDNSEntropy:  "/dns#names",
	} {
		if got := egressLink(kind); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
	}
}
