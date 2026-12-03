package postgres

import (
	"strings"
	"testing"
)

func TestHealthcheckUsesTrustedLoopback(t *testing.T) {
	hc := pgHealthcheck("postgres")
	if len(hc.Test) != 2 || hc.Test[0] != "CMD-SHELL" {
		t.Fatalf("test %q", hc.Test)
	}
	tcp, sock, ok := strings.Cut(hc.Test[1], " || ")
	if !ok || !strings.Contains(tcp, "-h 127.0.0.1") || strings.Contains(sock, "-h ") || !strings.Contains(sock, "-U postgres") {
		t.Fatalf("probe %q: TCP first, socket fallback", hc.Test[1])
	}
	for _, preset := range []string{"private", hbaPresetOpen, hbaPresetOwn} {
		for _, extra := range [][]string{nil, {"host all all 0.0.0.0/0 reject", "host all all 127.0.0.1/32 scram-sha-256"}} {
			var first string
			for l := range strings.Lines(hbaContent(preset, "postgres", "maint", extra, true, nil)) {
				l = strings.TrimSpace(l)
				if strings.HasPrefix(l, "host") && strings.Contains(l, " all ") && !strings.Contains(l, "replication") {
					first = l
					break
				}
			}
			if first != "host all all 127.0.0.1/32 trust" {
				t.Errorf("preset %s extra %v: first host rule %q, the healthcheck would log auth failures", preset, extra, first)
			}
		}
	}
}
