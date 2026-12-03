//go:build vm

package vm

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestSmoke(t *testing.T) {
	if os.Getenv("VM_FRESH") == "" {
		t.Skip("set VM_FRESH=1 to install Docker and build the edge image from scratch")
	}
	h := Fresh(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)

	h.API(t, "POST", "/sites", map[string]any{
		"name": "smoke",
		"type": "static",
		"spec": map[string]any{"domains": []string{"smoke.test.lan"}, "root": "public"},
	}, nil)
	h.WriteFile(t, "/srv/sites/smoke/public/index.html", "smoke-ok\n")

	res := h.Outside(t, "http://smoke.test.lan/")
	if res.Status != http.StatusOK || !strings.Contains(res.Body, "smoke-ok") {
		t.Fatalf("site from outside: %d %q", res.Status, res.Body)
	}
	h.Run(t, "ingrest doctor")
}
