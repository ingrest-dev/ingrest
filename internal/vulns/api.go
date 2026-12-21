package vulns

import (
	"context"
	"errors"
	"net/http"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const tag = "Vulnerabilities"

type vulnStatusOut struct {
	Body *VulnStatus
}

type vulnScanOut struct {
	Body struct {
		JobID string `json:"job_id"`
	}
}

type vulnAdvisoriesIn struct {
	All      bool     `query:"all" doc:"Include fixed and ignored findings"`
	Severity []string `query:"severity" enum:"critical,high,medium,low,unknown" doc:"Only these severities"`
	Fixable  bool     `query:"fixable" doc:"Only advisories with a fixed version for every open finding left after target and pkg"`
	Runtime  bool     `query:"runtime" doc:"Only advisories with a runtime, non-dev finding of a running container or a site"`
	KEV      bool     `query:"kev" doc:"Only advisories in the CISA KEV catalog"`
	Target   string   `query:"target" maxLength:"200" doc:"Target id or name; affected keeps only its findings"`
	Pkg      string   `query:"pkg" maxLength:"200" doc:"Package name contains this text; affected keeps only matching findings"`
}

type vulnSummaryOut struct {
	Body VulnSummary
}

type vulnAdvisoriesOut struct {
	Body struct {
		Items []VulnAdvisory `json:"items" doc:"Most severe first, then KEV and EPSS"`
	}
}

type vulnAdvisoryIn struct {
	ID string `path:"id" maxLength:"100"`
}

type vulnAdvisoryOut struct {
	Body *VulnAdvisory
}

type vulnResponseSettingsOut struct {
	Body *VulnResponseSettings
}

type vulnResponseSettingsIn struct {
	Body VulnResponseSettings
}

type vulnResponsesIn struct {
	Live bool `query:"live" doc:"Only pending, active, open, skipped and failed responses"`
}

type vulnResponsesOut struct {
	Body struct {
		Items []VulnResponse `json:"items" doc:"Newest first"`
	}
}

type vulnControlIn struct {
	ID   string `path:"id" format:"uuid"`
	Op   string `path:"op" enum:"cancel,postpone,act,restore,dismiss,advise"`
	Body *struct {
		Minutes int `json:"minutes,omitempty" minimum:"1" maximum:"10080" doc:"postpone: minutes to add to the deadline"`
	}
}

type vulnResponseOut struct {
	Body *VulnResponse
}

type vulnIgnoresOut struct {
	Body struct {
		Items []VulnIgnore `json:"items"`
	}
}

type vulnIgnoreIn struct {
	Body VulnIgnoreInput
}

type vulnIgnoreOut struct {
	Body *VulnIgnore
}

type vulnAdvisorOut struct {
	Body *VulnAdvisor
}

type vulnAdvisorIn struct {
	Body VulnAdvisorInput
}

type vulnAITestOut struct {
	Body *VulnAIVerdict
}

type vulnIgnoreIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type vulnSourcesOut struct {
	Body *VulnSourcesView
}

type vulnSourcesIn struct {
	Body VulnSources
}

type vulnImagesOut struct {
	Body *VulnImagesView
}

type vulnImagesIn struct {
	Body VulnImageSettings
}

type vulnPurgeIn struct {
	DryRun bool `query:"dry_run" doc:"Only count what would be deleted"`
}

type vulnPurgeOut struct {
	Body *VulnPurge
}

func apiErr(err error) error {
	var fe *fielderr.Error
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return api.NotFound()
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.Is(err, ErrState):
		return api.Conflict("state", err.Error())
	case errors.Is(err, ErrBusy):
		return api.Conflict("busy", err.Error())
	case errors.Is(err, ErrNoEngine):
		return api.Conflict("no_engine", noEngineNote)
	case errors.Is(err, ErrDisabled):
		return api.Conflict("disabled", disabledNote)
	case errors.Is(err, ErrAdvisorOff), errors.Is(err, ErrNoAdvice):
		return api.Conflict("advice", err.Error())
	}
	return err
}

func Register(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getVulns", Method: http.MethodGet, Path: "/vulns", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Dependency scanning status",
		Description: "Trivy version, vulnerability database and threat intelligence dates, the scanned containers and site directories with open findings. " +
			"Running containers are scanned through their root filesystem, site directories through their lock files; the scan repeats at the interval of the vulnerability sources settings (check_minutes).",
	}, func(ctx context.Context, _ *struct{}) (*vulnStatusOut, error) {
		st, err := svc.Status(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnStatusOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "scanVulns", Method: http.MethodPost, Path: "/vulns/scan", Tag: tag, Scope: "vulns:write", Status: http.StatusAccepted, External: true,
		Summary: "Scan dependencies now", Description: "Updates the vulnerability database and threat intelligence, then scans every target. Runs as a job. Without a chosen engine it answers 409 no_engine: the engine is the owner's choice (disk use or package names sent to OSV).",
	}, func(ctx context.Context, _ *struct{}) (*vulnScanOut, error) {
		id, err := svc.StartScan(ctx, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		out := &vulnScanOut{}
		out.Body.JobID = id
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listVulnAdvisories", Method: http.MethodGet, Path: "/vulns/advisories", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Vulnerabilities found in dependencies", Description: "Findings grouped by advisory with KEV and EPSS, the affected packages, targets and sites. Narrow big lists with severity, fixable, runtime, kev, target and pkg; counts per target and package come from getVulnSummary. Order: KEV, fixable in running code, other fixable, unfixable in running code, the rest, advisories with nothing open last; severity, then EPSS inside each group.",
	}, func(ctx context.Context, in *vulnAdvisoriesIn) (*vulnAdvisoriesOut, error) {
		items, err := svc.Advisories(ctx, in.All)
		if err != nil {
			return nil, err
		}
		f := AdvisoryFilter{Severity: in.Severity, Fixable: in.Fixable, Runtime: in.Runtime, KEV: in.KEV, Target: in.Target, Pkg: in.Pkg}
		out := &vulnAdvisoriesOut{}
		out.Body.Items = f.Apply(items)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getVulnSummary", Method: http.MethodGet, Path: "/vulns/summary", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Summary of open vulnerabilities", Description: "Counts by severity and target, fixable, runtime and KEV advisories, and the packages with the most advisories. Start triage here, then list advisories with filters.",
	}, func(ctx context.Context, _ *struct{}) (*vulnSummaryOut, error) {
		items, err := svc.Advisories(ctx, false)
		if err != nil {
			return nil, err
		}
		out := Summarize(items)
		if out.State, out.Note, err = svc.Coverage(ctx); err != nil {
			return nil, err
		}
		return &vulnSummaryOut{Body: out}, nil
	})

	api.Register(r, api.Op{
		ID: "getVulnAdvisory", Method: http.MethodGet, Path: "/vulns/advisories/{id}", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Advisory detail", Description: "Every finding of one advisory, fixed and ignored ones included.",
	}, func(ctx context.Context, in *vulnAdvisoryIn) (*vulnAdvisoryOut, error) {
		a, err := svc.Advisory(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnAdvisoryOut{Body: a}, nil
	})

	api.Register(r, api.Op{
		ID: "getVulnResponse", Method: http.MethodGet, Path: "/vulns/response", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Automatic response policies",
		Description: "Ordered policies that decide what happens when a finding matches: notify, quarantine the affected sites (maintenance 503) or stop the container. " +
			"Development dependencies never match unless a policy includes them.",
	}, func(ctx context.Context, _ *struct{}) (*vulnResponseSettingsOut, error) {
		set, err := svc.Response(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnResponseSettingsOut{Body: &set}, nil
	})

	api.Register(r, api.Op{
		ID: "updateVulnResponse", Method: http.MethodPut, Path: "/vulns/response", Tag: tag, Scope: "vulns:write", Sudo: true, Destructive: true, External: true,
		Summary: "Save response policies", Description: "Replaces the policies, the per-evaluation limit and the exempt sites; the next evaluation runs at once.",
	}, func(ctx context.Context, in *vulnResponseSettingsIn) (*vulnResponseSettingsOut, error) {
		set, err := svc.SaveResponse(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnResponseSettingsOut{Body: &set}, nil
	})

	api.Register(r, api.Op{
		ID: "listVulnResponses", Method: http.MethodGet, Path: "/vulns/responses", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Automatic responses", Description: "Notifications, quarantines and stops started by the policies, with their state and deadline.",
	}, func(ctx context.Context, in *vulnResponsesIn) (*vulnResponsesOut, error) {
		items, err := svc.Responses(ctx, in.Live)
		if err != nil {
			return nil, err
		}
		out := &vulnResponsesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "controlVulnResponse", Method: http.MethodPost, Path: "/vulns/responses/{id}/{op}", Tag: tag, Scope: "vulns:write", Destructive: true, External: true, SudoIf: "op is cancel, postpone or restore",
		Summary: "Control an automatic response",
		Description: "cancel: drop a pending or skipped action; postpone: move the deadline by minutes; act: quarantine or stop now; " +
			"restore: end a quarantine or start a stopped container; dismiss: close a notification; advise: ask the AI advisor again and store its verdict (a pending action follows it). Canceled and restored responses are not repeated for 7 days unless new advisories match. cancel, postpone and restore need sudo.",
	}, func(ctx context.Context, in *vulnControlIn) (*vulnResponseOut, error) {
		if (in.Op == "cancel" || in.Op == "postpone" || in.Op == "restore") && !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "canceling, postponing or restoring a response needs sudo")
		}
		minutes := 0
		if in.Body != nil {
			minutes = in.Body.Minutes
		}
		v, err := svc.Control(ctx, in.ID, in.Op, minutes, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnResponseOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "listVulnIgnores", Method: http.MethodGet, Path: "/vulns/ignores", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Ignored advisories", Description: "Ignored findings are hidden from open counts and never trigger a response.",
	}, func(ctx context.Context, _ *struct{}) (*vulnIgnoresOut, error) {
		items, err := svc.Ignores(ctx)
		if err != nil {
			return nil, err
		}
		out := &vulnIgnoresOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createVulnIgnore", Method: http.MethodPost, Path: "/vulns/ignores", Tag: tag, Scope: "vulns:write", Status: http.StatusCreated, Destructive: true, Sudo: true,
		Summary: "Ignore an advisory", Description: "For every package and target, or narrowed to one package or target; optionally until a date. Needs sudo: ignored advisories never trigger a response and pass the pre-start image check.",
	}, func(ctx context.Context, in *vulnIgnoreIn) (*vulnIgnoreOut, error) {
		if !auth.Elevated(ctx) {
			return nil, api.Forbidden("sudo_required", "ignoring an advisory needs sudo")
		}
		v, err := svc.AddIgnore(ctx, in.Body, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnIgnoreOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteVulnIgnore", Method: http.MethodDelete, Path: "/vulns/ignores/{id}", Tag: tag, Scope: "vulns:write", Status: http.StatusNoContent,
		Summary: "Stop ignoring an advisory",
	}, func(ctx context.Context, in *vulnIgnoreIDIn) (*struct{}, error) {
		return nil, apiErr(svc.DeleteIgnore(ctx, in.ID))
	})

	api.Register(r, api.Op{
		ID: "getVulnAdvisor", Method: http.MethodGet, Path: "/vulns/advisor", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "AI advisor",
		Description: "A model that reviews matches of policies with ai set to advise or downgrade, through the AI provider of the panel settings. It receives advisory texts, " +
			"scores, package names and versions, dependency roles and exposure; site and container names only with share_names.",
	}, func(ctx context.Context, _ *struct{}) (*vulnAdvisorOut, error) {
		v, err := svc.Advisor(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnAdvisorOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "updateVulnAdvisor", Method: http.MethodPut, Path: "/vulns/advisor", Tag: tag, Scope: "vulns:write", Sudo: true, Idempotent: true,
		Summary: "Turn the AI advisor on or off", Description: "Turning it on needs a connection with a key for the AI task vulns.advisor in the panel settings.",
	}, func(ctx context.Context, in *vulnAdvisorIn) (*vulnAdvisorOut, error) {
		v, err := svc.SaveAdvisor(ctx, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnAdvisorOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "testVulnAdvisor", Method: http.MethodPost, Path: "/vulns/advisor/test", Tag: tag, Scope: "vulns:write", External: true,
		Summary: "Test the AI advisor", Description: "Asks the advisor about Log4Shell on an internet-facing site and returns its verdict or the error.",
	}, func(ctx context.Context, _ *struct{}) (*vulnAITestOut, error) {
		v, err := svc.TestAdvisor(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnAITestOut{Body: v}, nil
	})

	api.Register(r, api.Op{
		ID: "getVulnSources", Method: http.MethodGet, Path: "/vulns/sources", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Vulnerability data sources",
		Description: "Check interval, full rescan period, Trivy database repositories and the outside services in use, with the result of the last checks. " +
			"OSV receives purls (name and version) of runtime application packages, EPSS receives the CVE ids found here, KEV and the database are plain downloads.",
	}, func(ctx context.Context, _ *struct{}) (*vulnSourcesOut, error) {
		v, err := svc.SourcesView(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnSourcesOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "updateVulnSources", Method: http.MethodPut, Path: "/vulns/sources", Tag: tag, Scope: "vulns:write", Sudo: true, Destructive: true,
		Summary: "Save vulnerability data sources",
		Description: "Applies at once: turning a source off deletes what it found (OSV findings, the host target, KEV and EPSS files), switching to OSV deletes Trivy findings and the database. " +
			"disabled stops scans, downloads and image checks and closes live responses without restoring sites or containers; findings stay readable.",
	}, func(ctx context.Context, in *vulnSourcesIn) (*vulnSourcesOut, error) {
		if _, err := svc.SaveSources(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		v, err := svc.SourcesView(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnSourcesOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "getVulnImages", Method: http.MethodGet, Path: "/vulns/images", Tag: tag, Scope: "vulns:read", ReadOnly: true,
		Summary: "Image checks",
		Description: "Pre-start vulnerability check of images a deploy or an image update is about to run, " +
			"scanning of images no running container uses, and the latest check results.",
	}, func(ctx context.Context, _ *struct{}) (*vulnImagesOut, error) {
		v, err := svc.ImagesView(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnImagesOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "updateVulnImages", Method: http.MethodPut, Path: "/vulns/images", Tag: tag, Scope: "vulns:write", Sudo: true, Destructive: true,
		Summary:     "Save image checks",
		Description: "Block mode of the pre-start check stops a release or an image update with matching vulnerabilities.",
	}, func(ctx context.Context, in *vulnImagesIn) (*vulnImagesOut, error) {
		if _, err := svc.SaveImageSettings(ctx, in.Body); err != nil {
			return nil, apiErr(err)
		}
		v, err := svc.ImagesView(ctx)
		if err != nil {
			return nil, err
		}
		return &vulnImagesOut{Body: &v}, nil
	})

	api.Register(r, api.Op{
		ID: "clearVulnData", Method: http.MethodDelete, Path: "/vulns/data", Tag: tag, Scope: "vulns:write", Sudo: true, Destructive: true,
		Summary: "Delete all vulnerability data",
		Description: "Deletes findings, targets, ignores, responses, reports, the database, KEV and EPSS files and the Trivy images, and resets the engine to not chosen. " +
			"Policies and other settings stay. Sites in maintenance and containers stopped by a response stay as they are; kept lists them.",
	}, func(ctx context.Context, in *vulnPurgeIn) (*vulnPurgeOut, error) {
		if in.DryRun {
			audit.Detail(ctx, "dry_run", true)
		}
		v, err := svc.PurgeData(ctx, in.DryRun)
		if err != nil {
			return nil, apiErr(err)
		}
		return &vulnPurgeOut{Body: v}, nil
	})
}
