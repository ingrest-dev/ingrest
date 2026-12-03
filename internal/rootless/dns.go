package rootless

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const maxDaemonFile = 1 << 20

func readDaemon(ctx context.Context, acc *Account) (map[string]json.RawMessage, error) {
	var out bytes.Buffer
	cmd := acc.command(ctx, "sh", "-c", fmt.Sprintf(`f="$HOME/.config/docker/daemon.json"; [ -e "$f" ] && head -c %d "$f"; true`, maxDaemonFile))
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	doc := map[string]json.RawMessage{}
	if out.Len() == 0 {
		return doc, nil
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		return nil, fmt.Errorf("daemon.json of %s: %w", acc.Name, err)
	}
	return doc, nil
}

func (r *Rootless) UserDNS(ctx context.Context, user string) ([]string, error) {
	acc, err := lookupAccount(user)
	if err != nil {
		return nil, err
	}
	doc, err := readDaemon(ctx, acc)
	if err != nil {
		return nil, err
	}
	var dns []string
	if raw, ok := doc["dns"]; ok {
		if err := json.Unmarshal(raw, &dns); err != nil {
			return nil, err
		}
	}
	return dns, nil
}

func (r *Rootless) SetUserDNS(ctx context.Context, user string, dns []string, restart bool) error {
	acc, err := lookupAccount(user)
	if err != nil {
		return err
	}
	doc, err := readDaemon(ctx, acc)
	if err != nil {
		return err
	}
	if len(dns) == 0 {
		delete(doc, "dns")
	} else {
		raw, err := json.Marshal(dns)
		if err != nil {
			return err
		}
		doc["dns"] = raw
	}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	script := `dir="$HOME/.config/docker"; mkdir -p "$dir" && cat > "$dir/.daemon.json.tmp" && mv -f "$dir/.daemon.json.tmp" "$dir/daemon.json"`
	if err := runAs(ctx, acc, string(body)+"\n", "sh", "-c", script); err != nil {
		return err
	}
	if !restart {
		return nil
	}
	if err := run(ctx, "systemctl", append(acc.scope(), "restart", "docker.service")...); err != nil {
		return err
	}
	socket := engine.UserSocket(int(acc.UID))
	return waitFor(ctx, func() bool { return alive(ctx, socket) }, socket, 30*time.Second)
}

func (r *Rootless) DaemonMark(ctx context.Context, user string) (string, error) {
	acc, err := lookupAccount(user)
	if err != nil {
		return "", err
	}
	return engine.UnitMark(ctx, acc.scope())
}
