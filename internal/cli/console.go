package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func consoleActor() (string, string) {
	actor := os.Getenv("SUDO_USER")
	if actor == "" {
		if u, err := user.Current(); err == nil {
			actor = u.Username
		}
	}
	ip := ""
	if f := strings.Fields(os.Getenv("SSH_CLIENT")); len(f) > 0 {
		ip = f[0]
	}
	return actor, ip
}

func recordConsole(ctx context.Context, st *store.Store, op string) {
	actor, ip := consoleActor()
	audit.NewRecorder(st).Record(ctx, audit.Entry{
		Source: "cli", Actor: actor, IP: ip, Operation: "console." + op, Status: http.StatusOK,
	})
}

func recordConsoleConfig(ctx context.Context, cfg *config.Config, op string) {
	if _, err := os.Stat(cfg.DatabasePath()); err != nil {
		fmt.Fprintf(os.Stderr, "audit: %v\n", err)
		return
	}
	st, err := store.Open(ctx, cfg.DatabasePath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "audit: %v\n", err)
		return
	}
	defer st.Close()
	recordConsole(ctx, st, op)
}
