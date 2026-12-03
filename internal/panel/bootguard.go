package panel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const BootGuardUnit = "ingrest-update-guard-boot"

var unitDir = "/etc/systemd/system"

func unitQuote(s string) string {
	return strconv.Quote(strings.ReplaceAll(s, "%", "%%"))
}

func execQuote(s string) string {
	return unitQuote(strings.ReplaceAll(s, "$", "$$"))
}

func bootGuardUnits(runner, bin, config string) (service, timer string) {
	limits, retry := guardRetry()
	service = "[Unit]\nDescription=Ingrest rollback of an unconfirmed update after a reboot\n" + strings.Join(limits, "\n") +
		"\n\n[Service]\nType=oneshot\n" + strings.Join(retry, "\n") + "\n" +
		"Environment=" + unitQuote(RollbackBinaryEnv+"="+bin) + "\n" +
		"ExecStart=" + strings.Join([]string{execQuote(runner), "rollback", "--guard", "--config", execQuote(config)}, " ") + "\n"
	timer = "[Unit]\nDescription=Ingrest rollback of an unconfirmed update after a reboot\n\n[Timer]\nOnBootSec=" +
		seconds(guardDelay) + "\nAccuracySec=10s\n\n[Install]\nWantedBy=timers.target\n"
	return service, timer
}

func armBootGuard(ctx context.Context, runner, bin, config string) error {
	_ = exec.CommandContext(ctx, "systemctl", "stop", BootGuardUnit+".service").Run()
	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", BootGuardUnit+".service").Run()
	service, timer := bootGuardUnits(runner, bin, config)
	if err := fsutil.WriteFileAtomic(filepath.Join(unitDir, BootGuardUnit+".service"), []byte(service), 0o644); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(unitDir, BootGuardUnit+".timer"), []byte(timer), 0o644); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "systemctl", "enable", "--quiet", BootGuardUnit+".timer").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl enable: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

const systemdTimeout = 30 * time.Second

func disarmGuards(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), systemdTimeout)
	defer cancel()
	_ = exec.CommandContext(ctx, "systemctl", "stop", guardUnit+".timer").Run()
	if _, err := os.Stat(filepath.Join(unitDir, BootGuardUnit+".timer")); errors.Is(err, os.ErrNotExist) {
		return
	}
	if err := exec.CommandContext(ctx, "systemctl", "disable", "--now", "--quiet", BootGuardUnit+".timer").Run(); err != nil {
		slog.Error("disable the boot rollback guard", "err", err)
		return
	}
	_ = os.Remove(filepath.Join(unitDir, BootGuardUnit+".timer"))
	_ = os.Remove(filepath.Join(unitDir, BootGuardUnit+".service"))
	_ = exec.CommandContext(ctx, "systemctl", "daemon-reload").Run()
}

func DisarmGuards(ctx context.Context) { disarmGuards(ctx) }
