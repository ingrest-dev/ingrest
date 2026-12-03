//go:build vm

package vm

import (
	"embed"
	"regexp"
	"strings"
	"testing"
)

//go:embed edgelua/*.sh
var edgeLua embed.FS

func TestEdgeLua(t *testing.T) {
	h := Shared(t)
	h.Run(t, "mkdir -p /root/edgelua")
	for _, name := range []string{"api.sh", "clean.sh", "fixtures.sh", "check.sh"} {
		data, err := edgeLua.ReadFile("edgelua/" + name)
		if err != nil {
			t.Fatal(err)
		}
		h.WriteFile(t, "/root/edgelua/"+name, string(data))
	}
	h.Run(t, "chmod 755 /root/edgelua/*.sh && docker pull -q "+testImage)
	t.Cleanup(func() { _, _ = h.Try("sh /root/edgelua/clean.sh; rm -rf /root/edgelua") })
	h.Run(t, "sh /root/edgelua/clean.sh")
	t.Log(h.Run(t, "sh /root/edgelua/fixtures.sh"))
	out, err := h.Try("bash /root/edgelua/check.sh 2>&1")
	t.Log(out)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`pass=(\d+) fail=(\d+)`).FindStringSubmatch(out)
	if m == nil || m[2] != "0" || m[1] != "44" {
		t.Fatalf("checks: %v", m)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "FAIL ") {
			t.Error(l)
		}
	}
}
