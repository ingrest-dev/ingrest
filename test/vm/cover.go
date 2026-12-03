//go:build vm

package vm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const coverDir = "/var/lib/ingrest-cover"

var sharedPulls int

func coverRoot() string { return os.Getenv("VM_COVERDIR") }

func coverPrefix() string {
	if coverRoot() == "" {
		return ""
	}
	return "export GOCOVERDIR=" + coverDir + "; "
}

func (h *Host) prepareCover() error {
	if coverRoot() == "" {
		return nil
	}
	out, err := h.Try("mkdir -p " + coverDir + " /etc/systemd/system.conf.d && chmod 1777 " + coverDir + " && " +
		"printf '[Manager]\\nDefaultEnvironment=GOCOVERDIR=" + coverDir + "\\n' > /etc/systemd/system.conf.d/cover.conf && " +
		"systemctl daemon-reexec")
	if err != nil {
		return fmt.Errorf("prepare coverage: %w: %s", err, out)
	}
	return nil
}

func (h *Host) pullCover(name string) {
	root := coverRoot()
	if root == "" {
		return
	}
	if out, err := h.Try("systemctl stop ingrest; test -d " + coverDir); err != nil {
		fmt.Fprintf(os.Stderr, "coverage %s %s: %v %s\n", name, h.IP, err, out)
		return
	}
	dir := filepath.Join(root, strings.ReplaceAll(name, "/", "_"), h.IP)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "coverage %s: %v\n", name, err)
		return
	}
	pull := exec.CommandContext(context.Background(), "sh", "-c", `ssh "$@" | tar -C "$DIR" -xf -`, "ssh")
	pull.Args = append(pull.Args, append(h.sshArgs(), h.Addr, "tar -C "+coverDir+" -cf - .")...)
	pull.Env = append(os.Environ(), "DIR="+dir)
	if out, err := pull.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "coverage %s %s: %v %s\n", name, h.IP, err, out)
		return
	}
	_, _ = h.Try("rm -rf " + coverDir + "/*")
}

func nextSharedName() string {
	sharedPulls++
	return fmt.Sprintf("shared-%d", sharedPulls)
}
