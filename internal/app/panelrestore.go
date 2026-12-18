package app

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/firewall"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/server"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func (a *App) restoreLockouts(ctx context.Context, db string, allowIPs []string, ports []int, edge bool, backup *backups.BackupListen) ([]backups.PanelRestoreLockout, error) {
	if a.FW == nil {
		return nil, nil
	}
	st, err := store.Open(ctx, db)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	var listen *firewall.PanelListen
	if backup != nil {
		trusted, _ := config.ParsePrefixes(backup.Trusted)
		listen = &firewall.PanelListen{Port: backup.PanelPort, Interfaces: backup.Interfaces, Closed: backup.Closed, PublicPort: backup.PublicPort, PublicInterfaces: backup.PublicInterfaces, Trusted: trusted}
	}
	locks, err := a.FW.LockoutsIn(ctx, st, allowIPs, ports, edge, listen)
	if err != nil {
		return nil, err
	}
	out := make([]backups.PanelRestoreLockout, 0, len(locks))
	for _, l := range locks {
		out = append(out, backups.PanelRestoreLockout(l))
	}
	if backup == nil {
		if cur, was := panel.EdgeDomain(ctx, a.Store), panel.EdgeDomain(ctx, st); cur != "" && cur != was {
			out = append(out, domainLockout(cur, was))
		}
	}
	return out, nil
}

func domainLockout(cur, was string) backups.PanelRestoreLockout {
	msg := fmt.Sprintf("this panel answers at %s through the web server, the backup has no panel domain: that address stops working until you set the domain again", cur)
	if was != "" {
		msg = fmt.Sprintf("this panel answers at %s through the web server, the backup at %s: %s stops working until you set it again", cur, was, cur)
	}
	return backups.PanelRestoreLockout{Field: "domain", Address: cur, Message: msg}
}

func (a *App) restoreSwapStarter() func(context.Context) error {
	if os.Getenv("INVOCATION_ID") == "" {
		return nil
	}
	return func(ctx context.Context) error {
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		if bin, err = filepath.EvalSymlinks(bin); err != nil {
			return err
		}
		return backups.StartSwapHelper(ctx, bin, a.Config.Path(), 0)
	}
}

func restoredEntryCookie(key []byte, entryPath string) (*http.Cookie, error) {
	box, err := secrets.New(key)
	if err != nil {
		return nil, err
	}
	c := server.NextEntryCookie(box, entryPath)
	return &c, nil
}
