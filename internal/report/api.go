package report

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Service struct{ src Sources }

func New(src Sources) *Service {
	if src.Now == nil {
		src.Now = time.Now
	}
	return &Service{src: src}
}

func (s *Service) Build(ctx context.Context, since string) (*ServerReport, error) {
	w, err := NewWindow(since, s.src.Now())
	if err != nil {
		return nil, err
	}
	out := &ServerReport{Since: w.Since, From: w.From, To: w.To}
	if s.src.Q != nil {
		if n, err := s.src.Q.GetNode(ctx, store.LocalNode); err == nil {
			out.Node = n.Name
		}
		if h, err := os.Hostname(); out.Node == store.LocalNode && err == nil && h != "" {
			out.Node = textx.Clip(h, 64)
		}
	}
	out.Highlights = run(ctx, s.src.jobs(w, &out.Sections))
	return out, nil
}

type reportIn struct {
	Since string `query:"since" enum:"60s,1h,1d,7d,30d,1y" default:"1d" doc:"Window that ends now"`
}

type reportOut struct {
	Body *ServerReport
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getServerReport", Method: http.MethodGet, Path: "/report", Tag: "Report", Scope: "report:read", ReadOnly: true,
		ProxyTimeout: 30 * time.Second,
		Summary:      "Server report for a window",
		Description: "How the server is doing in one call: host load, disks, sites, certificates, Shield, firewall, SSH, incidents, drift, runtime security, " +
			"vulnerabilities, outbound traffic, databases with sizes, connections and replica lag, backups, cron, jobs, updates with panel and Docker versions, " +
			"error and warning counts from logs kept in VictoriaLogs, crashes, containers, nodes and failed sign-ins. " +
			"Numbers only, lists cut to the top 5. Highlights rank what needs attention and name the tool to look closer. " +
			"A section is skipped when the caller lacks its own read scope; it carries from and partial when its data is kept for less than the window, " +
			"or as_of when it is the current state. Zero counts and empty lists are left out. Nothing is scanned or fetched from outside; each section answers within 5 seconds or reports an error.",
	}, func(ctx context.Context, in *reportIn) (*reportOut, error) {
		rep, err := svc.Build(ctx, in.Since)
		if errors.Is(err, ErrWindow) {
			return nil, api.BadRequest("invalid", err.Error())
		}
		if err != nil {
			return nil, err
		}
		return &reportOut{Body: rep}, nil
	})
}
