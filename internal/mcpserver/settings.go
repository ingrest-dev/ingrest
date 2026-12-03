package mcpserver

import (
	"context"
	"log/slog"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

const settingsKey = "mcp.settings"

var settingsTTL = 5 * time.Second

type MCPSettings struct {
	Enabled   bool   `json:"enabled" doc:"Serve MCP over HTTP and stdio"`
	ReadOnly  bool   `json:"read_only" doc:"Hide every tool that changes state"`
	Confirm   bool   `json:"confirm" doc:"Destructive plans wait for a person to approve them in the panel"`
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
	return s
}

func DefaultSettings() MCPSettings { return MCPSettings{Enabled: true, Profile: ProfileCompact} }

func failClosed() MCPSettings {
	return MCPSettings{Enabled: true, ReadOnly: true, Confirm: true, AuditArgs: true, Profile: ProfileCompact}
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := store.SaveJSON(ctx, s.deps.Store.Q, settingsKey, in); err != nil {
		return in, err
	}
	s.settings, s.settingsAt = &in, time.Now()
	return in, nil
}
