package maint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
)

const JournalConfPath = "/etc/systemd/journald.conf.d/60-ingrest.conf"

var JournalDirs = []string{"/var/log/journal", "/run/log/journal"}

type Host interface {
	WriteJournalConf(ctx context.Context, content []byte) error
	JournalVacuum(ctx context.Context, size string, ageDays int, out io.Writer) error
	AptClean(ctx context.Context) error
	ManagedDisk(path string) int64
}

type OSHost struct{}

func (OSHost) ManagedDisk(path string) int64 {
	if os.Geteuid() != 0 {
		return 0
	}
	return hostres.TotalBytes(path)
}

func journalConf(j JournalSettings) []byte {
	if j.MaxUse == "" && j.MaxAgeDays == 0 {
		return nil
	}
	var b bytes.Buffer
	b.WriteString("[Journal]\n")
	if j.MaxUse != "" {
		fmt.Fprintf(&b, "SystemMaxUse=%s\n", j.MaxUse)
	}
	if j.MaxAgeDays > 0 {
		fmt.Fprintf(&b, "MaxRetentionSec=%dday\n", j.MaxAgeDays)
	}
	return b.Bytes()
}

func (OSHost) WriteJournalConf(ctx context.Context, content []byte) error {
	if content == nil {
		if err := os.Remove(JournalConfPath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(JournalConfPath), 0o755); err != nil {
			return err
		}
		if err := fsutil.WriteFileAtomic(JournalConfPath, content, 0o644); err != nil {
			return err
		}
	}
	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", "systemd-journald").Run()
	out, err := exec.CommandContext(ctx, "systemctl", "restart", "systemd-journald").CombinedOutput()
	if err != nil {
		return fmt.Errorf("restart journald: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func (OSHost) JournalVacuum(ctx context.Context, size string, ageDays int, out io.Writer) error {
	args := []string{"--vacuum-size=" + size}
	if ageDays > 0 {
		args = append(args, "--vacuum-time="+strconv.Itoa(ageDays)+"d")
	}
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

func (OSHost) AptClean(ctx context.Context) error {
	if !hasCommand("apt-get") {
		return nil
	}
	out, err := exec.CommandContext(ctx, "apt-get", "clean").CombinedOutput()
	if err != nil {
		return fmt.Errorf("apt-get clean: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func hasCommand(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}
