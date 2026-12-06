package agent

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	APILevel       = 1
	HeaderAPILevel = "X-Ingrest-Api-Level"
	HeaderVersion  = "X-Ingrest-Version"
	peersKey       = "agent.controller_peers"
	maxAPILevel    = 1 << 16
)

type Compat string

const (
	CompatCurrent     Compat = "current"
	CompatBehind      Compat = "behind"
	CompatUnsupported Compat = "unsupported"
	CompatAhead       Compat = "ahead"
)

func CompatOf(level int) Compat {
	switch {
	case level > APILevel:
		return CompatAhead
	case level == APILevel:
		return CompatCurrent
	case level == APILevel-1:
		return CompatBehind
	}
	return CompatUnsupported
}

type peer struct {
	Level   int    `json:"level"`
	Version string `json:"version,omitempty"`
}

func (p peer) outdated() bool { return p.Level < APILevel }

func peerFrom(h http.Header) peer {
	level, err := strconv.Atoi(h.Get(HeaderAPILevel))
	if err != nil || level < 0 || level > maxAPILevel {
		level = 0
	}
	return peer{Level: level, Version: clipTo(h.Get(HeaderVersion), maxVersion)}
}

func setPeerHeaders(h http.Header, version string) {
	h.Set(HeaderAPILevel, strconv.Itoa(APILevel))
	h.Set(HeaderVersion, version)
}

func (a *Agent) loadPeers(ctx context.Context) map[string]peer {
	if a.peers == nil {
		a.peers = map[string]peer{}
		if _, err := store.LoadJSON(ctx, a.deps.Store.Q, peersKey, &a.peers); err != nil {
			slog.Warn("load controller versions", "err", err)
		}
	}
	return a.peers
}

func (a *Agent) see(ctx context.Context, id string, p peer) {
	a.peersMu.Lock()
	defer a.peersMu.Unlock()
	peers := a.loadPeers(ctx)
	if old, ok := peers[id]; ok && old == p {
		return
	}
	peers[id] = p
	if err := store.SaveJSON(ctx, a.deps.Store.Q, peersKey, peers); err != nil {
		slog.Warn("save controller versions", "err", err)
	}
}

func (a *Agent) forget(ctx context.Context, id string) {
	a.peersMu.Lock()
	defer a.peersMu.Unlock()
	peers := a.loadPeers(ctx)
	if _, ok := peers[id]; !ok {
		return
	}
	delete(peers, id)
	if err := store.SaveJSON(ctx, a.deps.Store.Q, peersKey, peers); err != nil {
		slog.Warn("save controller versions", "err", err)
	}
}

func (a *Agent) peerSnapshot(ctx context.Context) map[string]peer {
	a.peersMu.Lock()
	defer a.peersMu.Unlock()
	return maps.Clone(a.loadPeers(ctx))
}

func (a *Agent) outdatedRefusal(name string, p peer) string {
	runs := "a release"
	if p.Version != "" {
		runs = "Ingrest " + p.Version + ","
	}
	return fmt.Sprintf("controller %s runs %s older than this server (Ingrest %s): update the controller, then change this server", name, runs, a.deps.Version)
}

func refusable(r *http.Request) bool {
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
	return !safe && !strings.HasPrefix(r.URL.Path, "/hooks/")
}

func (a *Agent) Outdated(ctx context.Context) ([]ControllerItem, error) {
	st, err := a.Status(ctx)
	if err != nil {
		return nil, err
	}
	var out []ControllerItem
	for _, c := range st.Controllers {
		if c.Outdated {
			out = append(out, c)
		}
	}
	return out, nil
}

func (a *Agent) HeldBy(ctx context.Context, candidate string) (*ControllerItem, error) {
	st, err := a.Status(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range st.Controllers {
		if c.Outdated || c.Version != "" && relchan.Newer(candidate, c.Version) {
			return &c, nil
		}
	}
	return nil, nil
}
