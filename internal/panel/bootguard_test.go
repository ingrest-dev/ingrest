package panel

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBootGuardUnits(t *testing.T) {
	service, timer := bootGuardUnits("/opt/ingrest/data/updates/previous/ingrest", "/opt/ingrest/bin/ingrest", "/opt/ingrest/etc/100% ${HOME} ingrest.yaml")
	for _, want := range []string{
		`Environment="INGREST_ROLLBACK_BINARY=/opt/ingrest/bin/ingrest"`,
		`ExecStart="/opt/ingrest/data/updates/previous/ingrest" rollback --guard --config "/opt/ingrest/etc/100%% $${HOME} ingrest.yaml"`,
	} {
		if !strings.Contains(service, want) {
			t.Fatalf("service lacks %q:\n%s", want, service)
		}
	}
	unit, svc, _ := strings.Cut(service, "[Service]")
	for _, want := range []string{"StartLimitBurst=30", "StartLimitIntervalSec=7200s"} {
		if !strings.Contains(unit, want+"\n") {
			t.Fatalf("[Unit] lacks %q:\n%s", want, service)
		}
	}
	for _, want := range []string{"Type=oneshot", "Restart=on-failure", "RestartSec=60s"} {
		if !strings.Contains(svc, want+"\n") {
			t.Fatalf("[Service] lacks %q:\n%s", want, service)
		}
	}
	if !strings.Contains(timer, "OnBootSec=600s") || !strings.Contains(timer, "WantedBy=timers.target") {
		t.Fatalf("timer:\n%s", timer)
	}
}

func TestDisarmRemovesTheBootGuard(t *testing.T) {
	shim := t.TempDir()
	t.Setenv("PATH", shim)
	t.Setenv("INVOCATION_ID", "")
	old := unitDir
	unitDir = t.TempDir()
	t.Cleanup(func() { unitDir = old })
	units := func() {
		for _, name := range []string{BootGuardUnit + ".service", BootGuardUnit + ".timer"} {
			if err := os.WriteFile(filepath.Join(unitDir, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	systemctl := func(code string) {
		if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte("#!/bin/sh\n[ \"$1\" = disable ] && exit "+code+"\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	units()
	systemctl("1")
	disarmGuards(t.Context())
	if left, _ := os.ReadDir(unitDir); len(left) != 2 {
		t.Fatalf("unit files removed while the timer stays enabled: %v", left)
	}
	systemctl("0")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	disarmGuards(canceled)
	if left, _ := os.ReadDir(unitDir); len(left) != 0 {
		t.Fatalf("boot guard left: %v", left)
	}
}

func TestArmingStopsABootGuardWaitingToRetry(t *testing.T) {
	shim := t.TempDir()
	calls := filepath.Join(shim, "calls")
	if err := os.WriteFile(filepath.Join(shim, "systemctl"), []byte("#!/bin/sh\necho \"$*\" >> "+calls+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim)
	old := unitDir
	unitDir = t.TempDir()
	t.Cleanup(func() { unitDir = old })
	if err := armBootGuard(t.Context(), "/prev/ingrest", "/bin/ingrest", "/etc/ingrest.yaml"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(calls)
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	stop, reset := slices.Index(lines, "stop "+BootGuardUnit+".service"), slices.Index(lines, "reset-failed "+BootGuardUnit+".service")
	enable := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "enable") })
	if stop < 0 || reset < 0 || enable < 0 || stop > enable || reset > enable {
		t.Fatalf("a boot guard waiting to retry must stop before the new one is armed; systemctl calls %q", lines)
	}
}
