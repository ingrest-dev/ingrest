package sites

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type empty struct{}

type filesAccessOut struct {
	Body FilesAccess
}

type siteBody struct {
	Name    string     `json:"name,omitempty" maxLength:"40" doc:"Immutable slug; required on create"`
	Type    Type       `json:"type" enum:"proxy,static,redirect,stream"`
	Enabled *bool      `json:"enabled,omitempty" doc:"Default true on create; unchanged on update"`
	Spec    Spec       `json:"spec"`
	Base    *time.Time `json:"base_updated_at,omitempty" doc:"updated_at of the site being edited; the update fails with 409 stale when the site changed since"`
}

type idIn struct {
	ID string `path:"id" format:"uuid"`
}

type createIn struct {
	DryRun bool `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Body   siteBody
}

type updateIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Force  bool   `query:"force" doc:"Overwrite directives that were edited by hand in the configuration file where the change has to land"`
	ID     string `path:"id" format:"uuid"`
	Body   siteBody
}

type patchIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Force  bool   `query:"force" doc:"Overwrite directives that were edited by hand in the configuration file where the change has to land"`
	ID     string `path:"id" format:"uuid"`
	Body   struct {
		Type    Type           `json:"type,omitempty" enum:"proxy,static,redirect,stream" doc:"Unchanged when left out"`
		Enabled *bool          `json:"enabled,omitempty" doc:"Unchanged when left out"`
		Spec    map[string]any `json:"spec,omitempty" doc:"Changes to the spec as a JSON merge patch: listed fields replace the current ones, objects merge field by field, arrays are replaced whole, null resets a field; fields as in sites_get"`
		Base    *time.Time     `json:"base_updated_at,omitempty" doc:"updated_at of the site being edited; the update fails with 409 stale when the site changed since"`
	}
}

type siteConfIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	ID     string `path:"id" format:"uuid"`
	Body   struct {
		Conf     string     `json:"conf" maxLength:"262144" doc:"Complete site configuration file"`
		Base     *time.Time `json:"base_updated_at,omitempty" doc:"updated_at of the site the edit started from; a newer site answers 409 stale"`
		BaseHash string     `json:"base_hash,omitempty" maxLength:"64" doc:"hash from getSiteConfig; a file changed since, also by the panel itself, answers 409 stale"`
	}
}

type siteRouteTextIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	ID     string `path:"id" format:"uuid"`
	Body   struct {
		Match string     `json:"match,omitempty" enum:"prefix,exact,regex" doc:"Match of the route; default prefix"`
		Path  string     `json:"path" maxLength:"256" doc:"Path of the route"`
		Text  string     `json:"text" maxLength:"65536" doc:"The whole location block as it should stand in the file"`
		Base  *time.Time `json:"base_updated_at,omitempty" doc:"updated_at of the site the edit started from; a newer site answers 409 stale"`
	}
}

type generatorIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	Force  bool   `query:"force" doc:"Overwrite directives that were edited by hand"`
	ID     string `path:"id" format:"uuid"`
	Body   *struct {
		Base *time.Time `json:"base_updated_at,omitempty" doc:"updated_at of the site whose diff was reviewed; a newer site answers 409 stale"`
	}
}

type deleteIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	ID     string `path:"id" format:"uuid"`
}

type siteOut struct {
	Body Site
}

type siteLiveOut struct {
	Body SiteLive
}

type purgeIn struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		URLs []string `json:"urls,omitempty" maxItems:"100" doc:"Absolute URLs; empty purges everything"`
	}
}

type purgeOut struct {
	Body struct {
		Removed int `json:"removed" doc:"Cache files removed"`
	}
}

type siteConfigOut struct {
	Body SiteConfig
}

type siteListOut struct {
	Body struct {
		Items []Site `json:"items"`
	}
}

type changeBody struct {
	Site    *Site    `json:"site,omitempty"`
	DryRun  bool     `json:"dry_run"`
	Changed bool     `json:"changed" doc:"Whether the rendered configuration changed"`
	Version string   `json:"version,omitempty" doc:"Applied configuration version"`
	Diff    string   `json:"diff" doc:"Unified diff of the rendered configuration"`
	Notes   []string `json:"notes,omitempty" doc:"What a rollback could not restore as it was"`
}

type changeOut struct {
	Body changeBody
}

type versionItem struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Actor     string    `json:"actor"`
	Message   string    `json:"message"`
	Status    string    `json:"status" enum:"applied,rolled_back"`
	Current   bool      `json:"current"`
}

type versionDetail struct {
	ID        string            `json:"id"`
	CreatedAt time.Time         `json:"created_at"`
	Actor     string            `json:"actor"`
	Message   string            `json:"message"`
	Status    string            `json:"status" enum:"applied,rolled_back"`
	Current   bool              `json:"current"`
	Diff      string            `json:"diff"`
	Files     map[string]string `json:"files"`
}

type versionsIn struct {
	Before string `query:"before" maxLength:"64" doc:"Return versions older than this id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"100" default:"20"`
}

type versionsOut struct {
	Body struct {
		Items []versionItem `json:"items"`
	}
}

type versionOut struct {
	Body versionDetail
}

type rollbackIn struct {
	DryRun bool   `query:"dry_run" doc:"Validate and return the configuration diff without applying it"`
	ID     string `path:"id" format:"uuid"`
}

func versionErr(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrVersionNotFound
	}
	return err
}

func ConfigProblem(ce *ConfigError, location string) *api.Error {
	e := api.NewError(http.StatusUnprocessableEntity, "config_test_failed", "The web server rejected the generated configuration: "+ce.Output)
	d := &huma.ErrorDetail{Message: ce.Output, Location: location}
	if ce.File != "" {
		d.Value = fmt.Sprintf("%s:%d", ce.File, ce.Line)
	}
	e.Errors = []*huma.ErrorDetail{d}
	return e
}

func forceHint(err error) error {
	if ce, ok := errors.AsType[*ConflictError](err); ok && !ce.guard {
		ce.hint = "send the same change with force=true to replace those hand edits with the panel values, or change the lines in the file first"
	}
	return err
}

func apiErr(err error, prefix, site string) error {
	var fe *fielderr.Error
	var ce *ConfigError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fe):
		return api.Invalid("invalid_site", prefix+fe.Field, fe.Msg, err.Error())
	case errors.As(err, &ce):
		loc := ""
		if ce.Field != "" && (ce.Site == site || site == "") {
			loc = prefix + ce.Field
		}
		return ConfigProblem(ce, loc)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrVersionNotFound):
		return api.NotFound()
	case errors.Is(err, ErrSudoRequired):
		return api.Forbidden("sudo_required", "confirm with a second factor to change raw or custom directives, to open a new stream port, to bind listen addresses, to serve more files from the hidden list or to change a site on the panel domain")
	case errors.Is(err, ErrNameTaken):
		return api.Conflict("name_taken", err.Error())
	case errors.Is(err, ErrStale):
		return api.Conflict("stale", err.Error())
	case errors.As(err, new(*ConflictError)):
		var ce *ConflictError
		errors.As(err, &ce)
		msg := err.Error()
		if ce.hint != "" {
			msg += "; " + ce.hint
		}
		e := api.NewError(http.StatusConflict, "conf_conflict", msg)
		for _, f := range ce.Fields {
			e.Errors = append(e.Errors, &huma.ErrorDetail{Location: prefix + f, Message: "edited by hand in the configuration file"})
		}
		return e
	case errors.Is(err, edge.ErrActivation):
		return api.Conflict("activation_failed", err.Error())
	case errors.Is(err, edge.ErrKernelRules):
		return api.Conflict("kernel_rules_failed", err.Error())
	}
	return err
}

func patchSpec(cur Spec, patch map[string]any) (Spec, error) {
	raw, err := json.Marshal(cur)
	if err != nil {
		return cur, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return cur, err
	}
	merged, err := json.Marshal(mergePatch(doc, patch))
	if err != nil {
		return cur, err
	}
	dec := json.NewDecoder(bytes.NewReader(merged))
	dec.DisallowUnknownFields()
	var out Spec
	if err := dec.Decode(&out); err != nil {
		return cur, invalid("spec", "%s", strings.TrimPrefix(err.Error(), "json: "))
	}
	var check map[string]any
	if err := json.Unmarshal(merged, &check); err != nil {
		return cur, err
	}
	if err := checkSpec(check, patch); err != nil {
		return cur, err
	}
	return out, nil
}

func checkSpec(doc map[string]any, patch map[string]any) error {
	reg, s := specSchema()
	res := &huma.ValidateResult{}
	huma.Validate(reg, s, huma.NewPathBuffer(nil, 0), huma.ModeWriteToServer, doc, res)
	touched := patchedPaths("", patch, nil)
	for _, err := range res.Errors {
		var d *huma.ErrorDetail
		if !errors.As(err, &d) {
			return invalid("spec", "%s", err.Error())
		}
		loc := strings.ToLower(d.Location)
		if slices.ContainsFunc(touched, func(p string) bool { return pathWithin(p, loc) || pathWithin(loc, p) }) {
			return invalid(strings.TrimSuffix("spec."+d.Location, "."), "%s", d.Message)
		}
	}
	return nil
}

func patchedPaths(prefix string, patch any, out []string) []string {
	obj, ok := patch.(map[string]any)
	if !ok {
		return append(out, strings.ToLower(prefix))
	}
	for k, v := range obj {
		if prefix != "" {
			k = prefix + "." + k
		}
		out = patchedPaths(k, v, out)
	}
	return out
}

func pathWithin(outer, inner string) bool {
	return outer == "" || inner == outer || strings.HasPrefix(inner, outer+".") || strings.HasPrefix(inner, outer+"[")
}

func mergePatch(target any, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	t, ok := target.(map[string]any)
	if !ok {
		t = map[string]any{}
	}
	for k, v := range p {
		if v == nil {
			delete(t, k)
			continue
		}
		t[k] = mergePatch(t[k], v)
	}
	return t
}

func (b siteBody) site() Site {
	enabled := b.Enabled == nil || *b.Enabled
	return Site{Name: b.Name, Type: b.Type, Enabled: enabled, Spec: b.Spec}
}

func toChange(svc *Service, res *Result, dryRun bool) *changeOut {
	var site *Site
	if res.Site != nil {
		pub := res.Site.Public(svc.edge.Paths().Sites)
		site = &pub
	}
	return &changeOut{Body: changeBody{Site: site, DryRun: dryRun, Changed: res.Changed, Version: res.Version, Diff: res.Diff, Notes: res.Notes}}
}

func saveSite(ctx context.Context, svc *Service, before *Site, site Site, opts Options) (*changeOut, error) {
	res, err := svc.Update(ctx, before.ID, site, opts)
	if err != nil {
		return nil, apiErr(forceHint(err), "body.", before.Name)
	}
	record(ctx, res, opts.DryRun)
	audit.Detail(ctx, "diff", audit.Diff(before.Public(""), publicSite(res.Site), "updated_at"))
	return toChange(svc, res, opts.DryRun), nil
}

func record(ctx context.Context, res *Result, dryRun bool) {
	if res.Site != nil {
		audit.SetTarget(ctx, res.Site.ID)
		audit.Detail(ctx, "name", res.Site.Name)
	}
	if dryRun {
		audit.Detail(ctx, "dry_run", true)
	}
	if res.Version != "" {
		audit.Detail(ctx, "version", res.Version)
	}
}

type upstreamCheckIn struct {
	Body UpstreamCheckIn
}

type upstreamCheckOut struct {
	Body struct {
		Items []UpstreamCheck `json:"items"`
	}
}

type upstreamContainersOut struct {
	Body struct {
		Items []UpstreamContainer `json:"items"`
	}
}

type dnsCheckIn struct {
	Body struct {
		Domains []string `json:"domains" minItems:"1" maxItems:"20"`
	}
}

type dnsCheckOut struct {
	Body DNSCheckResult
}

func Register(r *api.Registry, svc *Service) {
	tag := "Sites"
	api.Register(r, api.Op{
		ID: "checkUpstreams", Method: http.MethodPost, Path: "/upstreams/check", Tag: tag, Scope: "sites:write", ReadOnly: true, External: true,
		Summary:     "Check that upstream servers accept TCP connections from the host",
		Description: "Resolves names with the web server resolver and connects to every address. Results carry hints for private networks and container names; a failed check does not block applying the site.",
	}, func(ctx context.Context, in *upstreamCheckIn) (*upstreamCheckOut, error) {
		items, err := svc.CheckUpstreams(ctx, in.Body)
		if err != nil {
			return nil, err
		}
		out := &upstreamCheckOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "checkSiteDNS", Method: http.MethodPost, Path: "/sites/dns-check", Tag: tag, Scope: "sites:write", External: true,
		Summary:     "Check that domains point to this server",
		Description: "Resolves each domain and requests a one-time file from the ACME directory over HTTP on port 80. Status ok means port 80 answers from this server; warnings name what the check cannot see from here, such as a geo_block that drops CA validation.",
	}, func(ctx context.Context, in *dnsCheckIn) (*dnsCheckOut, error) {
		res, err := svc.CheckDNS(ctx, in.Body.Domains)
		if err != nil {
			return nil, apiErr(err, "body.", "")
		}
		return &dnsCheckOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "listUpstreamContainers", Method: http.MethodGet, Path: "/upstreams/containers", Tag: tag, Scope: "sites:read", ReadOnly: true,
		Summary:     "Containers that can serve as upstreams",
		Description: "Published ports come with a ready server address. Other ports join an upstream through the discovery label ingrest.http.upstreams.<site>_<upstream>.port (ingrest.stream for stream sites) on the container.",
	}, func(ctx context.Context, _ *empty) (*upstreamContainersOut, error) {
		items, err := svc.UpstreamContainers(ctx)
		if err != nil {
			return nil, err
		}
		out := &upstreamContainersOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listSites", Method: http.MethodGet, Path: "/sites", Tag: tag, Scope: "sites:read", ReadOnly: true,
		Summary: "List sites",
	}, func(ctx context.Context, _ *empty) (*siteListOut, error) {
		list, err := svc.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &siteListOut{}
		out.Body.Items = make([]Site, len(list))
		for i, s := range list {
			out.Body.Items[i] = s.Public(svc.edge.Paths().Sites)
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getSite", Method: http.MethodGet, Path: "/sites/{id}", Tag: tag, Scope: "sites:read", ReadOnly: true,
		Summary: "Get a site",
	}, func(ctx context.Context, in *idIn) (*siteOut, error) {
		site, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		return &siteOut{Body: site.Public(svc.edge.Paths().Sites)}, nil
	})

	api.Register(r, api.Op{
		ID: "getSiteLive", Method: http.MethodGet, Path: "/sites/{id}/live", Tag: tag, Scope: "sites:read", ReadOnly: true, NoAudit: true,
		Summary:     "Live upstream and cache counters",
		Description: "Peer states, requests, responses and failures of the site upstreams and the proxy cache counters, read from the web server.",
	}, func(ctx context.Context, in *idIn) (*siteLiveOut, error) {
		live, err := svc.Live(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		return &siteLiveOut{Body: *live}, nil
	})

	api.Register(r, api.Op{
		ID: "getSiteFilesAccess", Method: http.MethodGet, Path: "/sites/{id}/files/access", Tag: tag, Scope: "sites:read", ReadOnly: true, NoAudit: true,
		Summary:     "Check that the web server can read the site files",
		Description: "Walks the folders the site serves (up to 5000 entries each) with the permissions of the web server worker account and reports the first entry it cannot read.",
	}, func(ctx context.Context, in *idIn) (*filesAccessOut, error) {
		res, err := svc.FilesAccess(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		return &filesAccessOut{Body: *res}, nil
	})

	api.Register(r, api.Op{
		ID: "purgeSiteCache", Method: http.MethodPost, Path: "/sites/{id}/cache/purge", Tag: tag, Scope: "sites:write",
		Summary:     "Purge the site proxy cache",
		Description: "Removes the given URLs from the cache, or every entry when urls is empty.",
	}, func(ctx context.Context, in *purgeIn) (*purgeOut, error) {
		audit.SetTarget(ctx, in.ID)
		n, err := svc.PurgeCache(ctx, in.ID, in.Body.URLs)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		audit.Detail(ctx, "removed", n)
		out := &purgeOut{}
		out.Body.Removed = n
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getSiteConfig", Method: http.MethodGet, Path: "/sites/{id}/config", Tag: tag, Scope: "sites:read", ReadOnly: true,
		Summary:     "Render the web server configuration of a site",
		Description: "The configuration file of the site as the web server reads it, with the settings that were changed by hand in it.",
	}, func(ctx context.Context, in *idIn) (*siteConfigOut, error) {
		cfg, err := svc.Config(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		return &siteConfigOut{Body: *cfg}, nil
	})

	api.Register(r, api.Op{
		ID: "createSite", Method: http.MethodPost, Path: "/sites", Tag: tag, Scope: "sites:write", Status: http.StatusCreated, Destructive: true, SudoIf: "the site has raw or custom directives, new stream routes, listen addresses or exceptions from the hidden files list, or serves the panel domain",
		Summary:     "Create a site",
		Description: "Renders the configuration, tests it with the web server, stores the site and reloads the web server. The previous configuration is restored if the reload fails.",
	}, func(ctx context.Context, in *createIn) (*changeOut, error) {
		res, err := svc.Create(ctx, in.Body.site(), Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx)})
		if err != nil {
			return nil, apiErr(err, "body.", in.Body.Name)
		}
		record(ctx, res, in.DryRun)
		return toChange(svc, res, in.DryRun), nil
	})

	api.Register(r, api.Op{
		ID: "updateSite", Method: http.MethodPut, Path: "/sites/{id}", Tag: tag, Scope: "sites:write", Idempotent: true, Destructive: true, SudoIf: "the change touches raw or custom directives, stream routes, listen addresses, adds exceptions from the hidden files list or touches a site on the panel domain",
		Summary:     "Update a site",
		Description: "Replaces the whole spec, so fields left out are reset. Read the site, change what you need and send all of it back with base_updated_at. To change a few fields use patchSite. dry_run returns the configuration diff without applying it.",
	}, func(ctx context.Context, in *updateIn) (*changeOut, error) {
		before, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		if in.Body.Name != "" && in.Body.Name != before.Name {
			return nil, apiErr(invalid("name", "cannot be changed"), "body.", before.Name)
		}
		site := in.Body.site()
		if in.Body.Enabled == nil {
			site.Enabled = before.Enabled
		}
		opts := Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx), Force: in.Force}
		if in.Body.Base != nil {
			opts.Base = *in.Body.Base
		}
		return saveSite(ctx, svc, before, site, opts)
	})

	api.Register(r, api.Op{
		ID: "patchSite", Method: http.MethodPatch, Path: "/sites/{id}", Tag: tag, Scope: "sites:write", Idempotent: true, Destructive: true, SudoIf: "the change touches raw or custom directives, stream routes, listen addresses, adds exceptions from the hidden files list or touches a site on the panel domain",
		Summary:     "Change some settings of a site",
		Description: "Sends only what changes: spec is merged into the current spec, everything left out stays. For example spec {\"maintenance\": true} turns maintenance on and keeps every other setting. A change saved by someone else meanwhile answers 409 stale: read the site and send the patch again. dry_run returns the configuration diff without applying it.",
	}, func(ctx context.Context, in *patchIn) (*changeOut, error) {
		before, err := svc.Get(ctx, in.ID)
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		site := *before
		if in.Body.Type != "" {
			site.Type = in.Body.Type
		}
		if in.Body.Enabled != nil {
			site.Enabled = *in.Body.Enabled
		}
		if in.Body.Spec != nil {
			if site.Spec, err = patchSpec(before.Spec, in.Body.Spec); err != nil {
				return nil, apiErr(err, "body.", before.Name)
			}
		}
		opts := Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx), Force: in.Force, Base: before.UpdatedAt}
		if in.Body.Base != nil {
			opts.Base = *in.Body.Base
		}
		return saveSite(ctx, svc, before, site, opts)
	})

	api.Register(r, api.Op{
		ID: "deleteSite", Method: http.MethodDelete, Path: "/sites/{id}", Tag: tag, Scope: "sites:write", Destructive: true, Idempotent: true,
		Summary:     "Delete a site",
		Description: "Removes the site configuration. Files in the site directory are kept.",
	}, func(ctx context.Context, in *deleteIn) (*changeOut, error) {
		res, err := svc.Delete(ctx, in.ID, Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx)})
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		record(ctx, res, in.DryRun)
		return toChange(svc, res, in.DryRun), nil
	})

	api.Register(r, api.Op{
		ID: "updateSiteConf", Method: http.MethodPut, Path: "/sites/{id}/conf", Tag: tag, Scope: "sites:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Replace the configuration file of a site",
		Description: "The file is the source of truth: later changes from the editor pages are applied to it as point edits and directives you add are kept.",
	}, func(ctx context.Context, in *siteConfIn) (*changeOut, error) {
		opts := Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx), conf: in.Body.BaseHash}
		if in.Body.Base != nil {
			opts.Base = *in.Body.Base
		}
		res, err := svc.SetConf(ctx, in.ID, in.Body.Conf, opts)
		if err != nil {
			return nil, apiErr(err, "body.", "")
		}
		record(ctx, res, in.DryRun)
		return toChange(svc, res, in.DryRun), nil
	})

	api.Register(r, api.Op{
		ID: "updateSiteRouteText", Method: http.MethodPut, Path: "/sites/{id}/routes/text", Tag: tag, Scope: "sites:write", Sudo: true, Idempotent: true, Destructive: true,
		Summary:     "Replace the block of one route in the site file",
		Description: "Edits the location block of a route in place: match and path pick the route in spec.locations of getSite, and the current block stands in the file from getSiteConfig. Directives the route settings know are read back into them, other lines stay as hand edits and survive later changes. A changed path turns the block into own directives.",
	}, func(ctx context.Context, in *siteRouteTextIn) (*changeOut, error) {
		opts := Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx)}
		if in.Body.Base != nil {
			opts.Base = *in.Body.Base
		}
		res, err := svc.SetRouteText(ctx, in.ID, Location{Match: in.Body.Match, Path: in.Body.Path}, in.Body.Text, opts)
		if err != nil {
			return nil, apiErr(err, "body.", "")
		}
		record(ctx, res, in.DryRun)
		return toChange(svc, res, in.DryRun), nil
	})

	api.Register(r, api.Op{
		ID: "applySiteGenerator", Method: http.MethodPost, Path: "/sites/{id}/generator-update", Tag: tag, Scope: "sites:write",
		Summary:     "Apply how the current panel renders the site to its configuration file",
		Description: "Panel updates never rewrite site files on their own; this applies the difference between the old and the new rendering as point edits.",
	}, func(ctx context.Context, in *generatorIn) (*changeOut, error) {
		opts := Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx), Force: in.Force}
		if in.Body != nil && in.Body.Base != nil {
			opts.Base = *in.Body.Base
		}
		res, err := svc.ApplyGenerator(ctx, in.ID, opts)
		if err != nil {
			return nil, apiErr(forceHint(err), "", "")
		}
		record(ctx, res, in.DryRun)
		return toChange(svc, res, in.DryRun), nil
	})

	vtag := "Configuration"
	api.Register(r, api.Op{
		ID: "listConfigVersions", Method: http.MethodGet, Path: "/config/versions", Tag: vtag, Scope: "sites:read", ReadOnly: true,
		Summary: "List applied web server configuration versions, newest first",
	}, func(ctx context.Context, in *versionsIn) (*versionsOut, error) {
		rows, err := svc.edge.Versions(ctx, in.Before, in.Limit)
		if err != nil {
			return nil, err
		}
		current := svc.edge.CurrentVersion()
		out := &versionsOut{}
		out.Body.Items = make([]versionItem, 0, len(rows))
		for _, v := range rows {
			out.Body.Items = append(out.Body.Items, versionItem{ID: v.ID, CreatedAt: v.CreatedAt, Actor: v.Actor, Message: v.Message, Status: v.Status, Current: v.ID == current})
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getConfigVersion", Method: http.MethodGet, Path: "/config/versions/{id}", Tag: vtag, Scope: "sites:read", ReadOnly: true,
		Summary: "Get a configuration version with its diff and rendered files",
	}, func(ctx context.Context, in *idIn) (*versionOut, error) {
		v, err := svc.edge.Version(ctx, in.ID)
		if err != nil {
			return nil, apiErr(versionErr(err), "", "")
		}
		var files map[string]string
		if err := json.Unmarshal([]byte(v.Files), &files); err != nil {
			return nil, err
		}
		delete(files, edge.ConfBaseFile)
		for name, data := range files {
			files[name] = string(edge.Redact(name, []byte(data)))
		}
		return &versionOut{Body: versionDetail{
			ID: v.ID, CreatedAt: v.CreatedAt, Actor: v.Actor, Message: v.Message, Status: v.Status,
			Current: v.ID == svc.edge.CurrentVersion(), Diff: v.Diff, Files: files,
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "rollbackConfigVersion", Method: http.MethodPost, Path: "/config/versions/{id}/rollback", Tag: vtag, Scope: "sites:write", Destructive: true, Sudo: true,
		Summary:     "Restore the sites of a configuration version",
		Description: "Replaces all sites with the snapshot stored in the version, restores its main configuration and stub pages, and applies it as a new version. Notes say what could not be restored.",
	}, func(ctx context.Context, in *rollbackIn) (*changeOut, error) {
		res, err := svc.Rollback(ctx, in.ID, Options{Actor: auth.ActorOf(ctx), DryRun: in.DryRun, Sudo: auth.Elevated(ctx)})
		if err != nil {
			return nil, apiErr(err, "", "")
		}
		audit.SetTarget(ctx, in.ID)
		record(ctx, res, in.DryRun)
		return toChange(svc, res, in.DryRun), nil
	})
}

func publicSite(s *Site) any {
	if s == nil {
		return nil
	}
	return s.Public("")
}
