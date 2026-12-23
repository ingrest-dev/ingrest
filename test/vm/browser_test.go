//go:build vm

package vm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBrowserSmoke(t *testing.T) {
	h := Ready(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	playwright(t, h.adminEnroll(t), nil, "--project=smoke")
}

func TestBrowserFlows(t *testing.T) {
	h := Ready(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	session := h.adminEnroll(t)
	h.Run(t, `sed -i 's/^dev:$/dev:\n  insecure_skip_2fa: true/' /opt/ingrest/etc/config.yaml && systemctl restart ingrest`)
	h.waitAPI(t, time.Minute)
	h.Forgejo(t)
	hold := os.Getenv("VM_UI_HOLD") != ""
	node := append(joinSecondNode(t, h, hold), "INGREST_PUBLIC_URL="+h.publicBase(t))
	if hold {
		h.armTimer(t, 2*time.Hour)
		content := strings.Join(playwrightEnv(session, node), "\n") + "\n"
		if err := os.WriteFile(filepath.Join("..", "..", ".vmtest", "ui.env"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	h.Arm(t, 15*time.Minute)
	args := []string{"--project=flows"}
	if area := os.Getenv("VM_UI"); area != "" {
		args = append(args, "--grep", area)
	}
	playwright(t, session, node, args...)
}

func joinSecondNode(t *testing.T, a *Host, hold bool) []string {
	t.Helper()
	addr := os.Getenv("VM_HOST2")
	if addr == "" {
		return nil
	}
	b := secondHost(t)
	joinNode(t, a, b, "second", hold)
	return []string{"INGREST_HOST2=" + addr, "INGREST_NODE2=second"}
}

func playwrightEnv(session adminLogin, extra []string) []string {
	return append([]string{
		"INGREST_URL=" + session.base, "INGREST_ENTRY=" + session.entry, "INGREST_USER=admin", "INGREST_PASSWORD=" + adminPassword,
		"INGREST_TOTP=" + session.secret, fmt.Sprintf("INGREST_TOTP_STEP=%d", session.step),
	}, extra...)
}

func playwright(t *testing.T, session adminLogin, extra []string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("bunx"); err != nil {
		t.Skip("bunx is not installed")
	}
	web, err := filepath.Abs(filepath.Join("..", "..", "web"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), "bunx", append([]string{"playwright", "test", "-c", "playwright.smoke.config.ts"}, args...)...)
	cmd.Dir = web
	cmd.Env = append(os.Environ(), playwrightEnv(session, extra)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser: %v\n%s", err, out)
	}
}

func playwrightBoxed(t *testing.T, session adminLogin, extra []string, args ...string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "web.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), script, append([]string{"--net", "bunx", "playwright", "test", "-c", "playwright.smoke.config.ts"}, args...)...)
	cmd.Env = append(os.Environ(), playwrightEnv(session, extra)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser: %v\n%s", err, out)
	}
}
