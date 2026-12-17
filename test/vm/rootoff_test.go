//go:build vm

package vm

import (
	"context"
	"maps"
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

func TestRootOffNeedsRealAdmin(t *testing.T) {
	h := Shared(t)
	start := h.sshSettings(t)
	settings := func(root string) map[string]any {
		st := maps.Clone(start)
		st["password_auth"], st["permit_root_login"] = false, root
		return st
	}
	var ids []string
	t.Cleanup(func() {
		h.API(t, "PUT", "/ssh", start, nil)
		for _, id := range ids {
			_, _, _ = h.Request("DELETE", "/terminal/users/"+id, nil)
		}
		if out, err := h.Try("pkill -KILL -u rootoff-ops; userdel -f -r rootoff-pw; userdel -f -r rootoff-ops; rm -f /etc/sudoers.d/rootoff-ops /root/rootoff_key /root/rootoff_key.pub /root/rootoff_pw /root/rootoff_pw.pub; ! id rootoff-ops"); err != nil {
			t.Errorf("cleanup: %v %s", err, out)
		}
	})
	h.API(t, "PUT", "/ssh", settings("prohibit-password"), nil)

	var pw struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	h.API(t, "POST", "/terminal/users", map[string]any{"name": "rootoff-pw", "login": "password", "password": "Tr0ub4dor-horse-9", "sudo": true}, &pw)
	ids = append(ids, pw.User.ID)
	status, data, err := h.Request("PUT", "/ssh", settings("no"))
	if err != nil || status != http.StatusUnprocessableEntity || !strings.Contains(string(data), "rootoff-pw: SSH password login is off and the user has no usable key") {
		t.Fatalf("root off with only a password admin and SSH passwords off: %d %s %v", status, data, err)
	}

	h.Run(t, `ssh-keygen -q -t ed25519 -N "" -f /root/rootoff_pw && install -d -m 700 -o rootoff-pw -g rootoff-pw /home/rootoff-pw/.ssh &&
install -m 600 -o rootoff-pw -g rootoff-pw /root/rootoff_pw.pub /home/rootoff-pw/.ssh/authorized_keys`)
	h.API(t, "PUT", "/ssh", settings("no"), nil)
	if got := strings.TrimSpace(h.Run(t, "ssh -i /root/rootoff_pw -o BatchMode=yes -o StrictHostKeyChecking=accept-new rootoff-pw@127.0.0.1 'echo Tr0ub4dor-horse-9 | sudo -S -p \"\" id -u'")); got != "0" {
		t.Fatalf("the password admin that made root off safe cannot gain root: %q", got)
	}
	h.API(t, "PUT", "/ssh", settings("prohibit-password"), nil)

	h.Run(t, `useradd -m -s /bin/bash rootoff-ops && ssh-keygen -q -t ed25519 -N "" -f /root/rootoff_key &&
install -d -m 700 -o rootoff-ops -g rootoff-ops /home/rootoff-ops/.ssh &&
install -m 600 -o rootoff-ops -g rootoff-ops /root/rootoff_key.pub /home/rootoff-ops/.ssh/authorized_keys &&
echo 'rootoff-ops ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/rootoff-ops && chmod 440 /etc/sudoers.d/rootoff-ops`)
	var ops struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/terminal/users/connect", map[string]any{"name": "rootoff-ops", "sudo": false}, &ops)
	ids = append(ids, ops.ID)

	h.API(t, "PUT", "/ssh", settings("no"), nil)
	if got := strings.TrimSpace(h.Run(t, "ssh -i /root/rootoff_key -o BatchMode=yes -o StrictHostKeyChecking=accept-new rootoff-ops@127.0.0.1 sudo -n id -u")); got != "0" {
		t.Fatalf("the admin that made root off safe cannot gain root: %q", got)
	}
	fresh := exec.CommandContext(context.Background(), "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=accept-new", "-o", "ControlPath=none", h.Addr, "true")
	if out, err := fresh.CombinedOutput(); err == nil || !strings.Contains(string(out), "Permission denied") {
		t.Fatalf("root still logs in after root off: %v %s", err, out)
	}
}
