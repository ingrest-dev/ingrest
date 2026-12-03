package edge

import (
	"strings"
	"testing"
)

func TestRedactPowKey(t *testing.T) {
	in := "geo $sh_pow_key { default \"s3cr\\\"et\"; }\ngeo $sh_pow_bits { default 18; }\n"
	out := string(Redact("http.d/_shield.conf", []byte(in)))
	if strings.Contains(out, "s3cr") || !strings.Contains(out, `geo $sh_pow_key { default "<hidden>"; }`) || !strings.Contains(out, "default 18;") {
		t.Fatalf("redacted %q", out)
	}
	if got := string(Redact("http.d/site.conf", []byte("server {}\n"))); got != "server {}\n" {
		t.Fatalf("plain file changed: %q", got)
	}
}
