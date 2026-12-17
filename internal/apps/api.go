package apps

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type appBuildCacheOut struct {
	Body BuildCache
}

type appBuildCachePruneIn struct {
	Body struct {
		KeepDays int `json:"keep_days" minimum:"0" maximum:"365"`
	}
}

type appBuildCachePruneOut struct {
	Body struct {
		Freed int64 `json:"freed"`
	}
}

type appDetectIn struct {
	Body SourceDetect
}

type appDetectOut struct {
	Body struct {
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
		Detection
	}
}

type appIDIn struct {
	ID string `path:"id" format:"uuid"`
}

type appOut struct {
	Body App
}

type appListOut struct {
	Body struct {
		Items    []App  `json:"items"`
		Builder  string `json:"builder" doc:"BuildKit version used for builds"`
		Railpack string `json:"railpack"`
	}
}

type appCreateIn struct {
	Body struct {
		AppInput
		Deploy bool `json:"deploy,omitempty" doc:"Start the first deploy right away (returned job_id)"`
	}
}

type appCreateOut struct {
	Body struct {
		App   App    `json:"app"`
		JobID string `json:"job_id,omitempty"`
	}
}

type appUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Body AppInput
}

type appDeleteIn struct {
	ID      string `path:"id" format:"uuid"`
	Site    bool   `query:"site" doc:"Also remove the site created for the app"`
	Force   bool   `query:"force" doc:"Delete even if the container runtime is unavailable; containers and images stay on the server"`
	Volumes bool   `query:"volumes" doc:"Also remove the app volumes and their data"`
}

type appKeyOut struct {
	Body struct {
		KeyID     string `json:"key_id"`
		PublicKey string `json:"public_key"`
	}
}

type appCheckIn struct {
	Body SourceCheck
}

type appCheckOut struct {
	Body struct {
		OK             bool   `json:"ok"`
		Error          string `json:"error,omitempty"`
		HostKeyChanged bool   `json:"host_key_changed,omitempty" doc:"The server answered with another key than the pinned one; host_key holds what it offered"`
		SourceRefs
	}
}

type appDeployIn struct {
	ID     string `path:"id" format:"uuid"`
	DryRun bool   `query:"dry_run" doc:"Return the deploy plan (current and target commit, strategy, health check, release command) without deploying"`
	Body   *struct {
		Ref string `json:"ref,omitempty" maxLength:"200" doc:"Branch or tag to deploy instead of the configured one"`
	}
}

type appDeployOut struct {
	Body struct {
		api.AcceptedBody
		Plan *AppDeployPlan `json:"plan,omitempty" doc:"Set on dry runs; no job is started"`
	}
}

type appReleasesIn struct {
	ID    string `path:"id" format:"uuid"`
	Limit int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
}

type appReleasesOut struct {
	Body struct {
		Items []AppRelease `json:"items"`
	}
}

type appRollbackIn struct {
	ID      string `path:"id" format:"uuid"`
	Release string `path:"release" format:"uuid"`
}

type appWebhookOut struct {
	Body struct {
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
}

type hookDeliveriesIn struct {
	ID    string `path:"id" format:"uuid"`
	Limit int    `query:"limit" minimum:"0" maximum:"50" doc:"At most this many, default 50"`
}

type hookDeliveriesOut struct {
	Body struct {
		Items []HookDelivery `json:"items"`
	}
}

type hookTestIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		URL string `json:"url" minLength:"1" maxLength:"2048" doc:"Full webhook URL: public_url from getPanelAccess, /hooks/node/<node> for another node, webhook_url from getApp"`
	}
}

type hookTestOut struct {
	Body *HookTest
}

type appPausedIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		Paused bool `json:"paused"`
	}
}

func apiErr(err error) error {
	var fe *fielderr.Error
	var se *SourceError
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrGitHubNotFound):
		return api.NotFound()
	case errors.Is(err, ErrExists):
		return api.Conflict("exists", err.Error())
	case errors.Is(err, ErrHookTestUnavailable):
		return api.Conflict("no_webhook", err.Error())
	case errors.Is(err, ErrStale):
		return api.Conflict("stale", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.As(err, &se):
		return api.NewError(http.StatusBadRequest, "source", se.Error())
	case errors.Is(err, ErrGitHubNotConfigured), errors.Is(err, ErrGitHubNoInstall):
		return api.Conflict("github_app", err.Error())
	case errors.Is(err, ErrGitHubState):
		return api.NewError(http.StatusBadRequest, "github_state", err.Error())
	}
	return err
}

type githubAppOut struct {
	Body GitHubApp
}

type githubManifestIn struct {
	Body struct {
		Origin      string `json:"origin" maxLength:"512" doc:"Panel URL in the browser, with the entry path; GitHub returns there"`
		Org         string `json:"org,omitempty" maxLength:"39" doc:"Create the app in this organization instead of the personal account"`
		WebhookBase string `json:"webhook_base,omitempty" maxLength:"512" doc:"Public base URL GitHub sends webhooks to; default the origin host"`
	}
}

type githubManifestOut struct {
	Body GitHubManifest
}

type githubConvertIn struct {
	Body struct {
		Code  string `json:"code" minLength:"1" maxLength:"128"`
		State string `json:"state" minLength:"1" maxLength:"128"`
	}
}

type githubReposOut struct {
	Body struct {
		Items []GitHubRepo `json:"items"`
	}
}

func registerGitHub(r *api.Registry, svc *Service, tag string) {
	api.Register(r, api.Op{
		ID: "getGitHubApp", Method: http.MethodGet, Path: "/apps/github-app", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "The panel GitHub App",
	}, func(ctx context.Context, _ *struct{}) (*githubAppOut, error) {
		g, err := svc.GitHubApp(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		return &githubAppOut{Body: *g}, nil
	})
	api.Register(r, api.Op{
		ID: "createGitHubAppManifest", Method: http.MethodPost, Path: "/apps/github-app/manifest", Tag: tag, Scope: "deploy:write", Sudo: true, NoMCP: true,
		Summary:     "Start creating the panel GitHub App",
		Description: "Returns a GitHub App manifest; the browser posts it to the returned URL, GitHub creates the app and redirects back with a code for convertGitHubApp.",
	}, func(ctx context.Context, in *githubManifestIn) (*githubManifestOut, error) {
		m, err := svc.GitHubManifest(ctx, in.Body.Origin, in.Body.Org, in.Body.WebhookBase)
		if err != nil {
			return nil, apiErr(err)
		}
		return &githubManifestOut{Body: *m}, nil
	})
	api.Register(r, api.Op{
		ID: "convertGitHubApp", Method: http.MethodPost, Path: "/apps/github-app/convert", Tag: tag, Scope: "deploy:write", Sudo: true, Destructive: true, External: true, NoMCP: true,
		Summary: "Finish creating the panel GitHub App and store its credentials",
	}, func(ctx context.Context, in *githubConvertIn) (*githubAppOut, error) {
		g, err := svc.GitHubConvert(ctx, in.Body.Code, in.Body.State)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, g.Slug)
		return &githubAppOut{Body: *g}, nil
	})
	api.Register(r, api.Op{
		ID: "deleteGitHubApp", Method: http.MethodDelete, Path: "/apps/github-app", Tag: tag, Scope: "deploy:write", Sudo: true, Destructive: true, Idempotent: true,
		Summary:     "Forget the panel GitHub App",
		Description: "Removes the stored credentials; delete the app on GitHub as well. Apps using it stop fetching code.",
	}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
		return nil, apiErr(svc.DeleteGitHubApp(ctx))
	})
	api.Register(r, api.Op{
		ID: "listGitHubRepos", Method: http.MethodGet, Path: "/apps/github-app/repos", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "Repositories the panel GitHub App is installed on",
	}, func(ctx context.Context, _ *struct{}) (*githubReposOut, error) {
		items, err := svc.GitHubRepos(ctx)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &githubReposOut{}
		out.Body.Items = items
		return out, nil
	})
	api.Register(r, api.Op{
		ID: "listGitHubBranches", Method: http.MethodGet, Path: "/apps/github-app/branches", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "Branches of a repository the panel GitHub App is installed on",
	}, func(ctx context.Context, in *githubBranchesIn) (*githubBranchesOut, error) {
		items, err := svc.GitHubBranches(ctx, in.Repo)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &githubBranchesOut{}
		out.Body.Items = items
		return out, nil
	})
}

type githubBranchesIn struct {
	Repo string `query:"repo" required:"true" maxLength:"140" doc:"owner/name"`
}

type githubBranchesOut struct {
	Body struct {
		Items []string `json:"items"`
	}
}

func (s *Service) deployCanceled(ctx context.Context, j *jobs.Job) {
	var p DeployParams
	if err := json.Unmarshal(j.Params, &p); err != nil {
		return
	}
	rel, err := s.deps.Store.Q.GetAppRelease(ctx, p.ReleaseID)
	if err != nil || !activeStatus(rel.Status) {
		return
	}
	s.finishRelease(ctx, db.FinishAppReleaseParams{Status: "canceled", Error: "canceled", FinishedAt: nullTime(store.Now()), ID: rel.ID})
	s.publish(rel.AppID, "release")
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) func(http.ResponseWriter, *http.Request) {
	tag := "Apps"
	runner.Register(jobs.Kind{Name: JobDeploy, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p DeployParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.RunDeploy(ctx, run, p)
	}, Canceled: svc.deployCanceled})
	runner.Register(jobs.Kind{Name: JobDelete, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p DeleteParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return nil, svc.RunDelete(ctx, run, p)
	}})

	svc.runner = runner
	registerGitHub(r, svc, tag)
	submit := func(ctx context.Context, app *App, req ReleaseRequest) (string, error) {
		rel, err := svc.NewRelease(ctx, app.ID, req)
		if err != nil {
			return "", err
		}
		return svc.submitDeploy(ctx, app.ID, rel.ID, req.Actor)
	}

	api.Register(r, api.Op{
		ID: "listApps", Method: http.MethodGet, Path: "/apps", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "List git-deployed apps",
	}, func(ctx context.Context, _ *struct{}) (*appListOut, error) {
		items, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &appListOut{}
		out.Body.Items, out.Body.Builder, out.Body.Railpack = items, BuildkitVersion(), RailpackVersion()
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getAppBuildCache", Method: http.MethodGet, Path: "/apps/build-cache", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "BuildKit cache usage", Description: "present is false until the first build creates the BuildKit container.",
	}, func(ctx context.Context, _ *struct{}) (*appBuildCacheOut, error) {
		u, err := svc.BuildCacheUsage(ctx)
		if err != nil {
			return nil, err
		}
		return &appBuildCacheOut{Body: u}, nil
	})

	api.Register(r, api.Op{
		ID: "pruneAppBuildCache", Method: http.MethodPost, Path: "/apps/build-cache/prune", Tag: tag, Scope: "deploy:write", External: true,
		Summary: "Clean the BuildKit cache", Description: "Removes cache records not used by a running build. keep_days keeps records used within that many days; 0 removes all of them, so the next builds start cold.",
	}, func(ctx context.Context, in *appBuildCachePruneIn) (*appBuildCachePruneOut, error) {
		freed, err := svc.PruneBuildCache(ctx, time.Duration(in.Body.KeepDays)*24*time.Hour)
		if err != nil {
			return nil, err
		}
		audit.Detail(ctx, "freed", freed)
		out := &appBuildCachePruneOut{}
		out.Body.Freed = freed
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createAppKey", Method: http.MethodPost, Path: "/apps/keys", Tag: tag, Scope: "deploy:write", Status: http.StatusCreated,
		Summary:     "Generate a deploy key",
		Description: "Creates an ed25519 key pair for a new app. Add the public key to the repository as a read-only deploy key, then pass key_id when creating the app. Unused keys are removed after a day.",
	}, func(ctx context.Context, _ *struct{}) (*appKeyOut, error) {
		id, pub, err := svc.CreateKey(ctx)
		if err != nil {
			return nil, err
		}
		out := &appKeyOut{}
		out.Body.KeyID, out.Body.PublicKey = id, pub
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "checkAppSource", Method: http.MethodPost, Path: "/apps/source/check", Tag: tag, Scope: "deploy:write", Idempotent: true, External: true,
		Summary:     "Check repository access",
		Description: "Connects to the repository with the deploy key or token and lists its branches and tags. ok is false with an error when the repository cannot be read.",
	}, func(ctx context.Context, in *appCheckIn) (*appCheckOut, error) {
		refs, err := svc.CheckSource(ctx, in.Body)
		out := &appCheckOut{}
		var se *SourceError
		switch {
		case errors.As(err, &se):
			out.Body.Error = se.Error()
			out.Body.HostKey = se.HostKey
			out.Body.HostKeyChanged = errors.Is(err, errHostKeyChanged)
			out.Body.Branches, out.Body.Tags = []string{}, []string{}
			return out, nil
		case err != nil:
			return nil, apiErr(err)
		}
		out.Body.OK = true
		out.Body.SourceRefs = *refs
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "detectAppSource", Method: http.MethodPost, Path: "/apps/source/detect", Tag: tag, Scope: "deploy:write", Idempotent: true, External: true,
		Summary:     "Detect the framework of a repository",
		Description: "Clones the branch shallowly and reports frameworks, runtimes and package managers with suggested build and run settings, Git LFS use and compose files. ok is false with an error when the repository cannot be cloned.",
	}, func(ctx context.Context, in *appDetectIn) (*appDetectOut, error) {
		d, err := svc.DetectSource(ctx, in.Body)
		out := &appDetectOut{}
		var se *SourceError
		switch {
		case errors.As(err, &se):
			out.Body.Error = se.Error()
			out.Body.Items = []DetectedItem{}
			return out, nil
		case err != nil:
			return nil, apiErr(err)
		}
		out.Body.OK = true
		out.Body.Detection = *d
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createApp", Method: http.MethodPost, Path: "/apps", Tag: tag, Scope: "deploy:write", Sudo: true, Destructive: true, Status: http.StatusCreated, External: true,
		Summary:     "Create an app",
		Description: "Saves the source, build and run settings. With deploy the first release is built right away.",
	}, func(ctx context.Context, in *appCreateIn) (*appCreateOut, error) {
		a, err := svc.Create(ctx, in.Body.AppInput)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Name)
		out := &appCreateOut{}
		if in.Body.Deploy {
			if out.Body.JobID, err = submit(ctx, a, ReleaseRequest{Trigger: "create", Actor: auth.ActorOf(ctx)}); err != nil {
				return nil, apiErr(err)
			}
			audit.Detail(ctx, "job", out.Body.JobID)
			if a, err = svc.Get(ctx, a.ID); err != nil {
				return nil, err
			}
		}
		out.Body.App = *a
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getApp", Method: http.MethodGet, Path: "/apps/{id}", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "App with its current and latest release",
	}, func(ctx context.Context, in *appIDIn) (*appOut, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		return &appOut{Body: *a}, nil
	})

	api.Register(r, api.Op{
		ID: "updateApp", Method: http.MethodPut, Path: "/apps/{id}", Tag: tag, Scope: "deploy:write", Sudo: true, Destructive: true,
		Summary:     "Update app settings",
		Description: "Changes take effect with the next release. env replaces the variable list; entries without value keep the stored one.",
	}, func(ctx context.Context, in *appUpdateIn) (*appOut, error) {
		a, err := svc.Update(ctx, in.ID, in.Body)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Name)
		return &appOut{Body: *a}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteApp", Method: http.MethodDelete, Path: "/apps/{id}", Tag: tag, Scope: "deploy:write", Sudo: true, Destructive: true, Status: http.StatusAccepted,
		Summary:     "Delete an app",
		Description: "Removes its containers, images, static releases and deploy key as a job. Volumes are removed only with volumes=true, databases are kept; the site is removed only with site=true.",
	}, func(ctx context.Context, in *appDeleteIn) (*api.Accepted, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		j, err := svc.submitDelete(ctx, DeleteParams{AppID: a.ID, Site: in.Site || a.ParentID != "", Force: in.Force, Volumes: in.Volumes}, auth.ActorOf(ctx))
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, a.Name)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "deployApp", Method: http.MethodPost, Path: "/apps/{id}/deploy", Tag: tag, Scope: "deploy:write", Status: http.StatusAccepted, Destructive: true, External: true, SudoIf: "ref is set",
		Summary: "Deploy the app",
		Description: "Builds the head of the configured branch (or the newest matching tag) and rolls it out as a job. Deploying another ref needs sudo. " +
			"dry_run returns the plan instead: current and target commit, builder, strategy (recreate stops the live release first), health check and release command.",
	}, func(ctx context.Context, in *appDeployIn) (*appDeployOut, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		req := ReleaseRequest{Trigger: "manual", Actor: auth.ActorOf(ctx)}
		if in.Body != nil && strings.TrimSpace(in.Body.Ref) != "" {
			if a.Spec.Prebuilt() {
				return nil, apiErr(invalid("ref", "an image app deploys the image of its spec; change spec.build.image instead"))
			}
			req.Ref = strings.TrimSpace(in.Body.Ref)
			if !validRef(req.Ref, false) {
				return nil, apiErr(invalid("ref", "invalid branch or tag"))
			}
			if !auth.Elevated(ctx) {
				return nil, api.Forbidden("sudo_required", "deploying another branch or tag needs sudo")
			}
		}
		out := &appDeployOut{}
		audit.SetTarget(ctx, a.Name)
		if in.DryRun {
			audit.Detail(ctx, "dry_run", true)
			if out.Body.Plan, err = svc.DeployPlan(ctx, a.ID, req.Ref); err != nil {
				return nil, apiErr(err)
			}
			out.Body.Status = "dry_run"
			return out, nil
		}
		jid, err := submit(ctx, a, req)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "job", jid)
		out.Body.JobID, out.Body.Status = jid, string(jobs.StatusQueued)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listAppReleases", Method: http.MethodGet, Path: "/apps/{id}/releases", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary: "Release history",
	}, func(ctx context.Context, in *appReleasesIn) (*appReleasesOut, error) {
		items, err := svc.Releases(ctx, in.ID, in.Limit)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &appReleasesOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "rollbackApp", Method: http.MethodPost, Path: "/apps/{id}/releases/{release}/rollback", Tag: tag, Scope: "deploy:write", Status: http.StatusAccepted, Destructive: true, External: true,
		Summary:     "Roll back to a release",
		Description: "Starts a new release from the kept image or static build of an earlier one, without building.",
	}, func(ctx context.Context, in *appRollbackIn) (*api.Accepted, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		jid, err := submit(ctx, a, ReleaseRequest{Trigger: "rollback", Actor: auth.ActorOf(ctx), From: in.Release})
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Name)
		audit.Detail(ctx, "job", jid)
		return api.NewAccepted(jid, string(jobs.StatusQueued)), nil
	})

	api.Register(r, api.Op{
		ID: "restartApp", Method: http.MethodPost, Path: "/apps/{id}/restart", Tag: tag, Scope: "deploy:write", Status: http.StatusAccepted, Destructive: true,
		Summary:     "Restart the live release with the current settings",
		Description: "Starts a new release from the live image or static build without building, so changed runtime env and run settings apply. Fails when the app has no live release.",
	}, func(ctx context.Context, in *appIDIn) (*api.Accepted, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		jid, err := svc.Restart(ctx, a.ID, auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Name)
		audit.Detail(ctx, "job", jid)
		return api.NewAccepted(jid, string(jobs.StatusQueued)), nil
	})

	api.Register(r, api.Op{
		ID: "getAppWebhook", Method: http.MethodGet, Path: "/apps/{id}/webhook", Tag: tag, Scope: "deploy:write", ReadOnly: true, Sudo: true,
		Summary:     "Webhook URL and secret",
		Description: "Configure a push webhook with this secret: GitHub, Gitea/Forgejo and Bitbucket sign the payload with HMAC-SHA256, GitLab sends it as X-Gitlab-Token. Any other caller, such as a CI job, can send the secret as the X-Ingrest-Token header or the token query parameter: without a provider payload this deploys the head of the trigger branch.",
	}, func(ctx context.Context, in *appIDIn) (*appWebhookOut, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		secret, err := svc.WebhookSecret(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, a.Name)
		audit.Force(ctx)
		out := &appWebhookOut{}
		out.Body.URL, out.Body.Secret = a.WebhookURL, secret
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listAppWebhookDeliveries", Method: http.MethodGet, Path: "/apps/{id}/webhook/deliveries", Tag: tag, Scope: "deploy:read", ReadOnly: true,
		Summary:     "Recent webhook deliveries",
		Description: "The last 50 calls of the app webhook, newest first: sender, event, result, reason and the release or job it started. Calls to unknown hooks are not recorded. GitHub App deliveries are listed for each app they reached.",
	}, func(ctx context.Context, in *hookDeliveriesIn) (*hookDeliveriesOut, error) {
		list, err := svc.Deliveries(ctx, in.ID, in.Limit)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &hookDeliveriesOut{}
		out.Body.Items = list
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "testAppWebhook", Method: http.MethodPost, Path: "/apps/{id}/webhook/test", Tag: tag, Scope: "deploy:write", External: true,
		Summary:     "Send a test ping to the webhook",
		Description: "Posts a ping signed with the webhook secret to url, as GitHub does, and reports the answer; the delivery shows in listAppWebhookDeliveries. url is public_url from getPanelAccess (the panel origin while the public address is off), then /hooks/node/<node> for an app on another node, then webhook_url from getApp. The request starts from this server, so it proves the address, TLS and the secret, not that the git provider can reach it from outside.",
	}, func(ctx context.Context, in *hookTestIn) (*hookTestOut, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Name)
		res, err := svc.TestWebhook(ctx, in.ID, in.Body.URL)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "outcome", res.Outcome)
		return &hookTestOut{Body: res}, nil
	})

	api.Register(r, api.Op{
		ID: "rotateAppWebhook", Method: http.MethodPost, Path: "/apps/{id}/webhook/rotate", Tag: tag, Scope: "deploy:write", Sudo: true,
		Summary: "Generate a new webhook secret", Description: "The old secret stops working at once; update it in the repository settings.",
	}, func(ctx context.Context, in *appIDIn) (*appWebhookOut, error) {
		a, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err)
		}
		secret, err := svc.RotateWebhookSecret(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, a.Name)
		out := &appWebhookOut{}
		out.Body.URL, out.Body.Secret = a.WebhookURL, secret
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "setAppPaused", Method: http.MethodPut, Path: "/apps/{id}/paused", Tag: tag, Scope: "deploy:write",
		Summary: "Pause or resume auto deploy", Description: "While paused, webhooks are acknowledged but ignored.",
	}, func(ctx context.Context, in *appPausedIn) (*appOut, error) {
		a, err := svc.SetPaused(ctx, in.ID, in.Body.Paused)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, a.Name)
		audit.Detail(ctx, "paused", in.Body.Paused)
		return &appOut{Body: *a}, nil
	})

	return svc.HookHandler
}

func RegisterRealtime(h *realtime.Hub, svc *Service) {
	h.Forward(TopicApps, "deploy:read", svc.deps.Broker)
}
