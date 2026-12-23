//go:build vm

package vm

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/minisign"
)

func TestPanelUpdateUI(t *testing.T) {
	good := buildVersion(t, goodV)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(pub.String())
	h := Ready(t)
	h.Install(t)
	base := strings.TrimSpace(h.Run(t, "/opt/ingrest/bin/ingrest version"))
	h.Run(t, "mkdir -p "+chanDir+" && systemd-run --unit=vmtest-chan --collect python3 -m http.server "+chanPort+" --bind 127.0.0.1 --directory "+chanDir)
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vmtest-chan") })
	session := h.adminEnroll(t)
	h.admin = &session
	h.adminSession(t).want(t, http.StatusOK, "PUT", "/api/v1/mcp/settings", map[string]any{"enabled": true, "confirm": true, "window": true, "read_only": false, "audit_args": true}, nil)
	h.Run(t, `sed -i 's/^dev:$/dev:\n  insecure_skip_2fa: true/' /opt/ingrest/etc/config.yaml && printf 'update:\n  url: http://127.0.0.1:`+chanPort+`\n  public_key: `+lines[len(lines)-1]+`\n' >> /opt/ingrest/etc/config.yaml && systemctl restart ingrest`)
	h.waitAPI(t, time.Minute)
	c := &selfUpdateChannel{h: h, sec: sec, dir: t.TempDir()}
	c.publish(t, goodV, good, time.Now())
	h.API(t, "POST", "/panel/update/check", nil, nil)

	agent := h.MCP(t)
	if out, isErr := tool(t, agent, "panel_restart", nil); isErr || out["approval"] != "pending" {
		t.Fatalf("a destructive call outside a window: %v", out)
	}
	req, isErr := tool(t, agent, "mcp_request_access", map[string]any{"reason": "vm test of the access window", "minutes": 45})
	if isErr || req["status"] != "pending" {
		t.Fatalf("access request %v", req)
	}

	playwrightBoxed(t, session, []string{"INGREST_UPDATE_TO=" + goodV}, "--project=flows", "--grep", "access window|panel update")

	h.waitConfirmed(t, base, goodV)
	agent = h.MCP(t)
	if st, isErr := tool(t, agent, "mcp_get_plan", map[string]any{"plan_id": req["plan_id"]}); isErr || st["status"] != "approved" || st["window_until"] == nil {
		t.Fatalf("the window did not survive the update: %v", st)
	}
	plan, isErr := tool(t, agent, "panel_restart", nil)
	if isErr || plan["approval"] != nil || plan["plan_id"] == nil {
		t.Fatalf("a destructive call inside the window: %v", plan)
	}
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	b := h.adminSession(t)
	b.want(t, http.StatusOK, "GET", "/api/v1/mcp/windows", nil, &list)
	if len(list.Items) != 1 {
		t.Fatalf("windows %v", list)
	}
	b.want(t, http.StatusNoContent, "DELETE", "/api/v1/mcp/windows/"+list.Items[0].ID, nil, nil)
	if out, isErr := tool(t, agent, "panel_restart", map[string]any{"plan_id": plan["plan_id"]}); !isErr {
		t.Fatalf("a plan ran after the window was closed: %v", out)
	}
}
