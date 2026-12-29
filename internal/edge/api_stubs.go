package edge

import (
	"context"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type tuningOut struct {
	Body EdgeTuning
}

type tuningIn struct {
	DryRun bool `query:"dry_run" doc:"Return the configuration diff without applying it"`
	Force  bool `query:"force" doc:"Overwrite hand edits in the configuration file that conflict with the change"`
	Body   EdgeTuning
}

type edgeChangeBody struct {
	DryRun bool   `json:"dry_run"`
	Diff   string `json:"diff,omitempty"`
}

type edgeChangeOut struct {
	Body edgeChangeBody
}

type stubsOut struct {
	Body struct {
		Items     []EdgeStubItem `json:"items"`
		Languages []EdgeStubLang `json:"languages" doc:"Languages a stub can have; the first one is served when no other matches"`
		Variables []string       `json:"variables" doc:"Variables available in stub texts and HTML"`
	}
}

type stubResetIn struct {
	Code string `path:"code" enum:"503,502,404,421,403,pow"`
	Lang string `query:"lang" doc:"Language to return to the built-in text"`
	All  bool   `query:"all" doc:"Reset every language"`
}

type stubIn struct {
	Code   string `path:"code" enum:"503,502,404,421,403,pow"`
	DryRun bool   `query:"dry_run" doc:"Return the configuration diff without applying it"`
	Body   EdgeStub
}

type stubPreviewIn struct {
	Code string `path:"code" enum:"503,502,404,421,403,pow"`
	Body EdgeStub
}

type stubPreviewOut struct {
	Body struct {
		HTML   string `json:"html" doc:"The page with sample values"`
		Source string `json:"source" doc:"The same page with its variables, ready to use as custom HTML"`
	}
}

type usageOut struct {
	Body EdgeUsage
}

func RegisterStubs(r *api.Registry, m *Manager) {
	tag := "Web server"
	api.Register(r, api.Op{
		ID: "getWebServerTuning", Method: http.MethodGet, Path: "/webserver/tuning", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Global web server parameters: workers, connections, keep-alive, TLS session cache, default server",
	}, func(ctx context.Context, _ *empty) (*tuningOut, error) {
		t, err := m.Tuning(ctx)
		if err != nil {
			return nil, err
		}
		return &tuningOut{Body: t}, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerTuning", Method: http.MethodPut, Path: "/webserver/tuning", Tag: tag, Scope: "webserver:write", Idempotent: true, SudoIf: "quic_bpf changes",
		Summary:     "Change global web server parameters",
		Description: "Applies the configuration right away when the web server is running (test, reload, rollback on failure).",
	}, func(ctx context.Context, in *tuningIn) (*edgeChangeOut, error) {
		before, err := m.Tuning(ctx)
		if err != nil {
			return nil, err
		}
		if in.Body.QUICBPF != before.QUICBPF && !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "confirm with a second factor to change quic_bpf: it gives the web server container BPF and NET_ADMIN on the host network")
		}
		diff, err := m.SetTuning(ctx, in.Body, Meta{Actor: auth.ActorOf(ctx), Message: "web server parameters"}, in.DryRun, in.Force)
		if err != nil {
			return nil, apiErr(err)
		}
		if !in.DryRun {
			audit.SetTarget(ctx, ContainerName)
			audit.Detail(ctx, "diff", audit.Diff(before, in.Body))
		}
		return &edgeChangeOut{Body: edgeChangeBody{DryRun: in.DryRun, Diff: diff}}, nil
	})

	api.Register(r, api.Op{
		ID: "listWebServerStubs", Method: http.MethodGet, Path: "/webserver/stubs", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Stub pages: 503 maintenance, 502/504 upstream down, 404, 421 default server, 403, Shield challenge",
	}, func(ctx context.Context, _ *empty) (*stubsOut, error) {
		items, err := m.Stubs(ctx)
		if err != nil {
			return nil, err
		}
		out := &stubsOut{}
		out.Body.Items, out.Body.Languages, out.Body.Variables = items, StubLangs(), []string{"$status", "$request_id", "$time_iso8601"}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "updateWebServerStub", Method: http.MethodPut, Path: "/webserver/stubs/{code}", Tag: tag, Scope: "webserver:write", Idempotent: true, Destructive: true, SudoIf: "mode is html",
		Summary:     "Save one language of a stub page for every site",
		Description: "Replaces the built-in text of the language in the body; other languages stay as they are. Sites with own_error_pages keep their application pages.",
	}, func(ctx context.Context, in *stubIn) (*edgeChangeOut, error) {
		if in.Body.Mode == StubModeHTML && !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "confirm with a second factor to save an own HTML page: every site shows it, scripts included")
		}
		diff, err := m.SetStub(ctx, in.Code, in.Body, Meta{Actor: auth.ActorOf(ctx), Message: "web server stub " + in.Code}, in.DryRun)
		if err != nil {
			return nil, apiErr(err)
		}
		if !in.DryRun {
			audit.SetTarget(ctx, in.Code)
			audit.Detail(ctx, "mode", in.Body.Mode)
			audit.Detail(ctx, "lang", in.Body.Lang)
		}
		return &edgeChangeOut{Body: edgeChangeBody{DryRun: in.DryRun, Diff: diff}}, nil
	})

	api.Register(r, api.Op{
		ID: "resetWebServerStub", Method: http.MethodDelete, Path: "/webserver/stubs/{code}", Tag: tag, Scope: "webserver:write", Idempotent: true, Destructive: true,
		Summary: "Return a stub page to the built-in text",
	}, func(ctx context.Context, in *stubResetIn) (*empty, error) {
		if err := m.ResetStub(ctx, in.Code, in.Lang, in.All, Meta{Actor: auth.ActorOf(ctx), Message: "web server stub " + in.Code + " reset"}); err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, in.Code)
		audit.Detail(ctx, "lang", in.Lang)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "previewWebServerStub", Method: http.MethodPost, Path: "/webserver/stubs/{code}/preview", Tag: tag, Scope: "webserver:read", ReadOnly: true, NoAudit: true, NoMCP: true,
		Summary: "Render a stub page draft with sample variable values",
	}, func(_ context.Context, in *stubPreviewIn) (*stubPreviewOut, error) {
		html, source, err := PreviewStub(in.Code, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &stubPreviewOut{}
		out.Body.HTML, out.Body.Source = html, source
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getWebServerUsage", Method: http.MethodGet, Path: "/webserver/usage", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Live connections and shared memory zones of the web server",
	}, func(ctx context.Context, _ *empty) (*usageOut, error) {
		return &usageOut{Body: m.Usage(ctx)}, nil
	})
}
