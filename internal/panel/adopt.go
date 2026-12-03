package panel

import (
	"context"
	"log/slog"
	"net"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const meshPanelKey = "mesh.panel"

func AdoptMeshPanel(ctx context.Context, st *store.Store, cfg *config.Config) error {
	var ps struct {
		Interface string `json:"interface"`
	}
	if found, err := store.LoadJSON(ctx, st.Q, meshPanelKey, &ps); !found {
		return err
	}
	name := strings.TrimSpace(ps.Interface)
	if name != "" && config.ValidInterface(name) {
		next := *cfg
		if cfg.ListenHostFixed() {
			_, port, _ := net.SplitHostPort(cfg.Listen)
			next.Listen = net.JoinHostPort("", port)
		}
		next.ListenFamily, next.ListenInterfaces = "", []string{name}
		if err := next.Save(cfg.Path()); err != nil {
			return err
		}
		slog.Info("the panel port now listens on the private network interface it was restricted to", "interface", name, "listen", next.Listen, "was", cfg.Listen)
		cfg.Listen, cfg.ListenFamily, cfg.ListenInterfaces = next.Listen, next.ListenFamily, next.ListenInterfaces
	}
	return st.Q.DeleteSetting(ctx, meshPanelKey)
}

func EnsurePublicPath(cfg *config.Config) error {
	if cfg.PublicPath != "" {
		return nil
	}
	next := *cfg
	next.PublicPath = config.NewSecretPath()
	if err := next.Save(cfg.Path()); err != nil {
		return err
	}
	cfg.PublicPath = next.PublicPath
	return nil
}
