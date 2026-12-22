package mcpserver

import (
	"context"
	"log/slog"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const settingsKey = "mcp.settings"

var settingsTTL = 5 * time.Second

type MCPSettings struct {
	Enabled   bool   `json:"enabled" doc:"Serve MCP over HTTP and stdio"`
	ReadOnly  bool   `json:"read_only" doc:"Hide every tool that changes state"`
	Confirm   bool   `json:"confirm" doc:"Destructive plans wait for a person to approve them in the panel"`
	Window    bool   `json:"window,omitempty" doc:"With confirm: one approval opens an access window for that connection. Until it ends, destructive plans need no approval and tools that need sudo answer"`
	AuditArgs bool   `json:"audit_args" doc:"Record every MCP call, reads included, with its arguments in the audit log"`
	Profile   string `json:"profile,omitempty" enum:"compact,full" doc:"compact (default) serves four tools that search and call every operation; full serves one tool per operation. A connection can override it with ?profile="`
}

const (
	ProfileCompact = "compact"
	ProfileFull    = "full"
)

func (s MCPSettings) normalize() MCPSettings {
	if s.Profile != ProfileFull {
		s.Profile = ProfileCompact
	}
	s.Window = s.Window && s.Confirm
	return s
}

func DefaultSettings() MCPSettings { return MCPSettings{Enabled: true, Profile: ProfileCompact} }

func failClosed() MCPSettings {
	return MCPSettings{Enabled: true, ReadOnly: true, Confirm: true, Window: true, AuditArgs: true, Profile: ProfileCompact}
}

func (s *Server) Settings(ctx context.Context) MCPSettings {
	out, _ := s.load(ctx)
	return out
}

func (s *Server) load(ctx context.Context) (MCPSettings, error) {
	s.mu.Lock()
	cached := s.settings
	at := s.settingsAt
	s.mu.Unlock()
	if cached != nil && time.Since(at) < settingsTTL {
		return *cached, nil
	}
	out := DefaultSettings()
	if s.deps.Store == nil {
		return out, nil
	}
	if _, err := store.LoadJSON(ctx, s.deps.Store.Q, settingsKey, &out); err != nil {
		slog.Warn("mcp settings", "err", err)
		return failClosed(), err
	}
	out = out.normalize()
	s.mu.Lock()
	s.settings, s.settingsAt = &out, time.Now()
	s.mu.Unlock()
	return out, nil
}

func (s *Server) SetSettings(ctx context.Context, in MCPSettings) (MCPSettings, error) {
	in = in.normalize()
	s.planMu.Lock()
	defer s.planMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if !in.Window {
			if _, err := q.DeleteMCPWindows(ctx); err != nil {
				return err
			}
		}
		return store.SaveJSON(ctx, q, settingsKey, in)
	})
	if err != nil {
		return in, err
	}
	s.settings, s.settingsAt = &in, time.Now()
	return in, nil
}
