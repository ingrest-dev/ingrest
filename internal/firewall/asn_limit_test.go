package firewall

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestASNLimitCountsOutboundDestinations(t *testing.T) {
	var sources []string
	for i := range maxASNs {
		sources = append(sources, fmt.Sprintf("@asn:%d", 64600+i))
	}
	c := Config{
		Rules:    []Rule{{Action: "accept", Ports: "443", Sources: sources}},
		Outbound: []OutboundDeny{{Target: DenyTarget{Kind: TargetAll}, Destinations: []string{"@asn:AS64533"}}},
	}
	err := normalize(&c)
	if fe, ok := errors.AsType[*fielderr.Error](err); !ok || fe.Field != "rules" {
		t.Fatalf("33 AS numbers saved: %v %v", err, c.Outbound)
	}
	c = Config{Outbound: []OutboundDeny{{Target: DenyTarget{Kind: TargetAll}, Destinations: []string{"@asn:AS64533"}}}}
	if err := normalize(&c); err != nil {
		t.Fatal(err)
	}
	again := c
	if err := normalize(&again); err != nil {
		t.Fatalf("a saved config does not normalize again: %v", err)
	}
}
