package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/server"
)

func init() {
	register("node join", "let a controller manage this server: ingrest node join <code from its Nodes page>", runNodeJoin)
}

func runNodeJoin(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: ingrest node join <code>")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"code": strings.TrimSpace(fs.Arg(0))})
	status, out, err := socketCall(ctx, server.SocketPath(cfg.Paths.Run), http.MethodPost, "/agent/controllers", body)
	if err != nil {
		return fmt.Errorf("the panel is not running: %w", err)
	}
	if status != http.StatusOK {
		var p struct {
			Detail string `json:"detail"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(out, &p)
		msg := p.Detail
		for _, e := range p.Errors {
			msg += "; " + e.Message
		}
		return fmt.Errorf("join failed: %s", strings.TrimPrefix(msg, "; "))
	}
	var ctl struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	}
	_ = json.Unmarshal(out, &ctl)
	fmt.Printf("Joined controller %s at %s. This server connects to it on its own; no port needs to be open here.\n", ctl.Name, ctl.Address)
	return nil
}
