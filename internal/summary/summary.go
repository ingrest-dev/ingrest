package summary

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	Path = "/summary"

	StateOnline  = "online"
	StateOffline = "offline"
	StateUnknown = "unknown"
)

type SummaryHost struct {
	Hostname      string `json:"hostname,omitempty"`
	Platform      string `json:"platform,omitempty"`
	Version       string `json:"version,omitempty"`
	UptimeSeconds int64  `json:"uptime_seconds,omitempty"`
}

type SummaryServer struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Fingerprint string       `json:"fingerprint,omitempty" doc:"SHA-256 of the certificate this server identifies itself with to other Ingrest servers"`
	State       string       `json:"state" enum:"online,offline,unknown" doc:"unknown: it has not connected yet"`
	SeenAt      *time.Time   `json:"seen_at,omitempty"`
	Version     string       `json:"version,omitempty"`
	Address     string       `json:"address,omitempty"`
	Host        *SummaryHost `json:"host,omitempty"`
	Severity    string       `json:"severity,omitempty" enum:"info,warning,critical" doc:"The worst open incident that is not muted"`
	Part
}

type Remote struct {
	Online  bool
	Version string
	Node    json.RawMessage
	Part    *Part
}

type Deps struct {
	Store       *store.Store
	Host        func(ctx context.Context) (*SummaryHost, error)
	Address     func() string
	Fingerprint func() string
	Remote      func(id string) (Remote, bool)
	Metrics     func(ctx context.Context) (cpu *float64, memory, disk *SummaryUsage)
	Incidents   func(ctx context.Context) ([]SummaryIncident, error)
	Backup      func(ctx context.Context) (*SummaryBackup, error)
	Devices     func(ctx context.Context) ([]SummaryDevice, error)
}

type Service struct{ d Deps }

func New(d Deps) *Service { return &Service{d: d} }

func (s *Service) Local(ctx context.Context) Part {
	var p Part
	p.CPU, p.Memory, p.Disk = s.d.Metrics(ctx)
	incidents, err := s.d.Incidents(ctx)
	if err != nil {
		slog.Warn("summary: open incidents", "err", err)
	} else {
		p.Incidents = append([]SummaryIncident{}, incidents...)
	}
	if p.Backup, err = s.d.Backup(ctx); err != nil {
		slog.Warn("summary: last backup", "err", err)
	}
	if p.Devices, err = s.d.Devices(ctx); err != nil {
		slog.Warn("summary: computers that keep backups", "err", err)
	}
	p.tidy()
	return p
}

func (p Part) visible(who *auth.Principal) Part {
	if !who.Allows("alerts:read") {
		p.Incidents = nil
	}
	if !who.Allows("metrics:read") {
		p.CPU, p.Memory, p.Disk = nil, nil, nil
	}
	if !who.Allows(auth.ScopeBackupsDevice) {
		p.Devices = nil
	}
	return p
}

func (s *Service) server(ctx context.Context, row db.Node, now time.Time) SummaryServer {
	out := SummaryServer{ID: row.ID, Name: row.Name, Fingerprint: row.Fingerprint, Address: row.Address, State: StateUnknown}
	if row.LastSeen.Valid {
		at := row.LastSeen.Time
		out.SeenAt, out.State = &at, StateOffline
	}
	if row.ID == store.LocalNode {
		out.State, out.SeenAt, out.Version, out.Fingerprint, out.Address = StateOnline, &now, version.Version, s.d.Fingerprint(), s.d.Address()
		host, err := s.d.Host(ctx)
		if err != nil {
			slog.Warn("summary: host", "err", err)
		}
		out.Host, out.Part = host, s.Local(ctx)
		return out
	}
	r, ok := s.d.Remote(row.ID)
	if !ok {
		return out
	}
	if r.Online {
		out.State = StateOnline
	}
	out.Version = r.Version
	var node struct {
		Host SummaryHost `json:"host"`
	}
	if len(r.Node) > 0 && json.Unmarshal(r.Node, &node) == nil && node.Host != (SummaryHost{}) {
		out.Host = &node.Host
	}
	if r.Part != nil {
		out.Part = *r.Part
	}
	return out
}

func (s *Service) Servers(ctx context.Context, who *auth.Principal) ([]SummaryServer, error) {
	rows, err := s.d.Store.Q.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	now := store.Now()
	out := make([]SummaryServer, 0, len(rows))
	for _, row := range rows {
		it := s.server(ctx, row, now)
		it.Part = it.visible(who)
		it.Severity = worst(it.Incidents, now)
		out = append(out, it)
	}
	return out, nil
}

type summaryOut struct {
	Body struct {
		Servers   []SummaryServer `json:"servers"`
		Approvals int             `json:"approvals" doc:"Destructive MCP calls that wait for a decision"`
	}
}

func (s *Service) Register(r *api.Registry) {
	api.Register(r, api.Op{
		ID: "getSummary", Method: http.MethodGet, Path: Path, Tag: "Nodes", Scope: "nodes:read", ReadOnly: true, NoMCP: true,
		Summary:     "State of every server in one reply",
		Description: "For Ingrest Desktop: health, load, open incidents and the last backup of this server and its nodes. Answers from memory and never waits for a node; data of nodes is up to 30 seconds old. A field without the right to read it is left out: alerts:read for incidents, metrics:read for load.",
	}, func(ctx context.Context, _ *struct{}) (*summaryOut, error) {
		servers, err := s.Servers(ctx, auth.PrincipalFrom(ctx))
		if err != nil {
			return nil, err
		}
		waiting, err := s.d.Store.Q.CountWaitingMCPPlans(ctx, store.Now())
		if err != nil {
			return nil, err
		}
		out := &summaryOut{}
		out.Body.Servers, out.Body.Approvals = servers, int(waiting)
		return out, nil
	})
}
