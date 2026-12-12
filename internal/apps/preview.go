package apps

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	defaultPreviewDays  = 7
	defaultPreviewLimit = 5
)

type AppPreview struct {
	Enabled     bool     `json:"enabled"`
	Domain      string   `json:"domain,omitempty" maxLength:"200" doc:"Base domain; a preview gets <app>-pr-<number>.<domain>. Point a wildcard DNS record at the server"`
	Days        int      `json:"days,omitempty" minimum:"0" maximum:"90" doc:"Days without new commits before a preview is removed; default 7"`
	Limit       int      `json:"limit,omitempty" minimum:"0" maximum:"20" doc:"Previews running at once; default 5"`
	Forks       bool     `json:"forks,omitempty" doc:"Also build pull requests from forks: their code runs on this server with the app's environment"`
	Database    bool     `json:"database,omitempty" doc:"Pass database variables of the app env (DATABASE_*, DB_*, POSTGRES_*, MYSQL_*, MARIADB_*, MONGO*, libpq PG*) to previews and join them to an ingrest-pg-* network of the app; pull request code can then change production data. Release commands never run in previews"`
	Certificate string   `json:"certificate,omitempty" maxLength:"64" doc:"Wildcard certificate for *.<domain> (DNS challenge); previews are served over HTTPS with it and over HTTP without it"`
	Branches    []string `json:"branches,omitempty" maxItems:"20" doc:"Target branches (globs allowed) whose pull requests get previews; empty means every branch"`
	Allow       []string `json:"allow,omitempty" maxItems:"50" doc:"Addresses or CIDRs that open previews. Other addresses get 403, or the password prompt when password is on"`
	Password    bool     `json:"password,omitempty" doc:"Ask for a password, user preview; set it with preview_password. With allow set, a listed address or the password is enough"`
}

const previewUser = "preview"

func (p *AppPreview) access() bool { return p != nil && (len(p.Allow) > 0 || p.Password) }

func (p *AppPreview) targets(base string) bool {
	if len(p.Branches) == 0 {
		return true
	}
	return slices.ContainsFunc(p.Branches, func(b string) bool {
		m, _ := path.Match(b, base)
		return m
	})
}

type PreviewInfo struct {
	Number    int       `json:"number"`
	Title     string    `json:"title,omitempty"`
	URL       string    `json:"url,omitempty" doc:"Pull or merge request page"`
	Author    string    `json:"author,omitempty"`
	Branch    string    `json:"branch" doc:"Source branch"`
	Base      string    `json:"base,omitempty" doc:"Target branch"`
	Fork      bool      `json:"fork,omitempty"`
	Ref       string    `json:"ref" doc:"Git ref that is built: the branch, or refs/pull/<n>/head for forks"`
	Domain    string    `json:"domain,omitempty"`
	Address   string    `json:"address,omitempty" doc:"Preview URL"`
	Comment   string    `json:"comment,omitempty" doc:"Id of the pull request comment with the link"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (p *AppPreview) normalize() error {
	p.Domain = strings.ToLower(strings.Trim(strings.TrimSpace(p.Domain), "."))
	p.Certificate = strings.TrimSpace(p.Certificate)
	var branches []string
	for i, b := range p.Branches {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		if _, err := path.Match(b, ""); err != nil || !validRef(b, true) {
			return invalid("spec.preview.branches["+strconv.Itoa(i)+"]", "enter a branch name or a glob such as release/*")
		}
		if !slices.Contains(branches, b) {
			branches = append(branches, b)
		}
	}
	slices.Sort(branches)
	p.Branches = branches
	var allow []string
	for i, a := range p.Allow {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if ip, err := netip.ParseAddr(a); err == nil {
			a = ip.String()
		} else if pf, err := netip.ParsePrefix(a); err == nil {
			a = pf.Masked().String()
		} else {
			return invalid("spec.preview.allow["+strconv.Itoa(i)+"]", "enter an address or a CIDR such as 203.0.113.0/24")
		}
		if !slices.Contains(allow, a) {
			allow = append(allow, a)
		}
	}
	p.Allow = allow
	if p.Days == 0 {
		p.Days = defaultPreviewDays
	}
	if p.Limit == 0 {
		p.Limit = defaultPreviewLimit
	}
	if !p.Enabled {
		return nil
	}
	if p.Domain == "" {
		return invalid("spec.preview.domain", "set the base domain for previews")
	}
	if !hostname.Valid("x."+p.Domain) || hostname.Wildcard(p.Domain) {
		return invalid("spec.preview.domain", "enter a domain such as preview.example.com")
	}
	return nil
}

func previewName(parent string, n int) string {
	suffix := "-pr-" + strconv.Itoa(n)
	if len(parent)+len(suffix) > 40 {
		sum := sha256.Sum256([]byte(parent))
		tag := "-" + hex.EncodeToString(sum[:2])
		parent = strings.TrimRight(parent[:40-len(suffix)-len(tag)], "-") + tag
	}
	return parent + suffix
}

func previewSpec(parent AppSpec, info PreviewInfo) AppSpec {
	sp := parent
	if (parent.Preview == nil || !parent.Preview.Database) && strings.HasPrefix(sp.Run.Network, "ingrest-pg-") {
		sp.Run.Network = ""
	}
	sp.Run.Release = ""
	sp.Run.Volumes = nil
	sp.Run.TLS, sp.Run.Certificate = false, ""
	if parent.Preview != nil && parent.Preview.Certificate != "" {
		sp.Run.TLS, sp.Run.Certificate = true, parent.Preview.Certificate
	}
	sp.Preview = nil
	sp.Source.Trigger = "manual"
	sp.Source.Branch = info.Ref
	sp.Run.Domain = info.Domain
	sp.Run.Keep = 2
	if !sp.Static() {
		sp.Run.Strategy = "recreate"
		sp.Run.AutoRollback = false
	}
	return sp
}

var (
	databasePrefixes = []string{"DATABASE_", "DB_", "POSTGRES_", "MYSQL_", "MARIADB_", "MONGO", "PGHOST", "PGPASS", "PGSSL", "PGGSS", "PGOAUTH", "PGREQUIRE", "PGSERVICE"}
	libpqKeys        = []string{"PGPORT", "PGDATABASE", "PGUSER", "PGOPTIONS", "PGAPPNAME", "PGCHANNELBINDING", "PGKRBSRVNAME", "PGCONNECT_TIMEOUT", "PGCLIENTENCODING", "PGTARGETSESSIONATTRS", "PGLOADBALANCEHOSTS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION"}
)

func databaseKey(key string) bool {
	return slices.Contains(libpqKeys, key) || slices.ContainsFunc(databasePrefixes, func(p string) bool { return strings.HasPrefix(key, p) })
}

func previewEnv(env []EnvVar, parent *AppPreview, logf func(string, ...any)) []EnvVar {
	var held []string
	out := slices.DeleteFunc(env, func(e EnvVar) bool {
		if !e.inPreview() {
			held = append(held, e.Key)
			return true
		}
		if (parent == nil || !parent.Database) && databaseKey(e.Key) {
			logf("%s is not passed to the preview: its database option is off", e.Key)
			return true
		}
		return false
	})
	if len(held) > 0 {
		logf("Not passed to the preview: %s; turn on Previews for a variable in the app environment to pass it", strings.Join(held, ", "))
	}
	return out
}

func previewOf(r db.App) *PreviewInfo {
	if r.ParentID == "" || r.Preview == "" {
		return nil
	}
	var p PreviewInfo
	if json.Unmarshal([]byte(r.Preview), &p) != nil {
		return nil
	}
	return &p
}

type prEvent struct {
	Action string
	PreviewInfo
	SHA string
}

type ghRepo struct {
	FullName string `json:"full_name"`
}

type ghPull struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest ghPR   `json:"pull_request"`
}

type ghPR struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref  string  `json:"ref"`
		SHA  string  `json:"sha"`
		Repo *ghRepo `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string  `json:"ref"`
		Repo *ghRepo `json:"repo"`
	} `json:"base"`
}

type glMerge struct {
	User struct {
		Username string `json:"username"`
	} `json:"user"`
	Attrs struct {
		IID             int    `json:"iid"`
		Action          string `json:"action"`
		Title           string `json:"title"`
		URL             string `json:"url"`
		SourceBranch    string `json:"source_branch"`
		TargetBranch    string `json:"target_branch"`
		SourceProjectID int    `json:"source_project_id"`
		TargetProjectID int    `json:"target_project_id"`
		OldRev          string `json:"oldrev"`
		LastCommit      struct {
			ID string `json:"id"`
		} `json:"last_commit"`
	} `json:"object_attributes"`
}

func parsePullEvent(event string, body []byte) (*prEvent, error) {
	ev := &prEvent{}
	if event == "merge request hook" {
		var m glMerge
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
		a := m.Attrs
		switch a.Action {
		case "open", "reopen":
			ev.Action = "open"
		case "update":
			ev.Action = "update"
			if a.OldRev == "" {
				ev.Action = "meta"
			}
		case "close", "merge":
			ev.Action = "close"
		default:
			ev.Action = a.Action
		}
		ev.Number, ev.Title, ev.URL, ev.Author, ev.Branch, ev.Base, ev.SHA = a.IID, a.Title, a.URL, m.User.Username, a.SourceBranch, a.TargetBranch, a.LastCommit.ID
		ev.Fork = a.SourceProjectID != a.TargetProjectID
		ev.Ref = ev.Branch
		if ev.Fork {
			ev.Ref = fmt.Sprintf("refs/merge-requests/%d/head", ev.Number)
		}
	} else {
		var p ghPull
		if err := json.Unmarshal(body, &p); err != nil {
			return nil, err
		}
		switch p.Action {
		case "opened", "reopened", "ready_for_review":
			ev.Action = "open"
		case "synchronize", "synchronized":
			ev.Action = "update"
		case "edited":
			ev.Action = "meta"
		case "closed":
			ev.Action = "close"
		default:
			ev.Action = p.Action
		}
		fillGitHubPR(ev, p.Number, p.PullRequest)
	}
	return ev, checkPR(ev)
}

func fillGitHubPR(ev *prEvent, number int, pr ghPR) {
	ev.Number, ev.Title, ev.URL, ev.Author, ev.Branch, ev.Base, ev.SHA = number, pr.Title, pr.HTMLURL, pr.User.Login, pr.Head.Ref, pr.Base.Ref, pr.Head.SHA
	ev.Fork = pr.Head.Repo == nil || pr.Base.Repo == nil || pr.Head.Repo.FullName != pr.Base.Repo.FullName
	ev.Ref = ev.Branch
	if ev.Fork {
		ev.Ref = fmt.Sprintf("refs/pull/%d/head", ev.Number)
	}
}

func checkPR(ev *prEvent) error {
	ev.Title = textx.Clip(ev.Title, 200)
	if ev.Number <= 0 {
		return errors.New("the payload has no pull request number")
	}
	if !validRef(ev.Ref, false) {
		return fmt.Errorf("invalid source branch %q", ev.Ref)
	}
	return nil
}

func (s *Service) pullRequest(ctx context.Context, parent db.App, event string, body []byte) (*HookResult, error) {
	ev, err := parsePullEvent(event, body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return s.handlePull(ctx, parent, ev, "webhook")
}

func (s *Service) handlePull(ctx context.Context, parent db.App, ev *prEvent, actor string) (*HookResult, error) {
	sp, err := s.spec(parent)
	if err != nil {
		return nil, err
	}
	pv := sp.Preview
	cur, err := s.deps.Store.Q.GetPreviewApp(ctx, db.GetPreviewAppParams{ParentID: parent.ID, PreviewNumber: int64(ev.Number)})
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	switch ev.Action {
	case "close":
		if !exists {
			return &HookResult{Status: "ignored", Reason: "no preview for #" + strconv.Itoa(ev.Number)}, nil
		}
		return &HookResult{Status: "removing", App: cur.ID, Remove: true}, nil
	case "open", "update", "meta":
	default:
		return &HookResult{Status: "ignored", Reason: "action " + ev.Action}, nil
	}
	if pv == nil || !pv.Enabled {
		return &HookResult{Status: "ignored", Reason: "previews are off"}, nil
	}
	if parent.Paused != 0 {
		return &HookResult{Status: "ignored", Reason: "auto deploy is paused"}, nil
	}
	if !pv.targets(ev.Base) && !exists {
		return &HookResult{Status: "ignored", Reason: "pull requests into " + ev.Base + " get no preview", Retry: true}, nil
	}
	if ev.Fork && !pv.Forks {
		return &HookResult{Status: "ignored", Reason: "pull requests from forks are not built"}, nil
	}
	if ev.Action == "meta" && exists {
		s.mu.Lock()
		defer s.mu.Unlock()
		if previewOf(cur) != nil {
			err := s.savePreview(ctx, cur.ID, sp, func(_ db.App, old *PreviewInfo) *PreviewInfo {
				if old != nil {
					old.Title, old.URL = ev.Title, ev.URL
				}
				return old
			})
			if err != nil {
				return nil, err
			}
		}
		return &HookResult{Status: "ok", Reason: "preview details updated", App: cur.ID}, nil
	}
	if ev.Action == "meta" {
		return &HookResult{Status: "ignored", Reason: "no preview for #" + strconv.Itoa(ev.Number)}, nil
	}
	s.mu.Lock()
	if !exists {
		again, err := s.deps.Store.Q.GetPreviewApp(ctx, db.GetPreviewAppParams{ParentID: parent.ID, PreviewNumber: int64(ev.Number)})
		switch {
		case err == nil:
			cur, exists = again, true
		case !errors.Is(err, sql.ErrNoRows):
			s.mu.Unlock()
			return nil, err
		}
	}
	id := cur.ID
	info := PreviewInfo{
		Number: ev.Number, Title: ev.Title, URL: ev.URL, Author: ev.Author, Branch: ev.Branch, Base: ev.Base, Fork: ev.Fork, Ref: ev.Ref,
		ExpiresAt: store.Now().Add(time.Duration(pv.Days) * 24 * time.Hour),
	}
	if !exists {
		list, err := s.deps.Store.Q.ListPreviewApps(ctx, parent.ID)
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
		if len(list) >= pv.Limit {
			s.mu.Unlock()
			return &HookResult{Status: "ignored", Reason: fmt.Sprintf("preview limit of %d reached", pv.Limit), Retry: true}, nil
		}
		name := previewName(parent.Name, ev.Number)
		info.Domain, info.Address = previewAddress(name+"."+pv.Domain, pv)
		id, err = s.insertPreview(ctx, parent, name, sp, info)
		if errors.Is(err, ErrExists) {
			s.mu.Unlock()
			return &HookResult{Status: "ignored", Reason: "the name " + name + " is taken by another app"}, nil
		}
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
	} else {
		err := s.savePreview(ctx, id, sp, func(r db.App, old *PreviewInfo) *PreviewInfo {
			next := info
			if old != nil {
				next.Comment = old.Comment
			}
			if old != nil && old.Domain != "" {
				next.Domain, next.Address = old.Domain, old.Address
			} else {
				next.Domain, next.Address = s.recoverPreviewAddress(r, pv)
			}
			return &next
		})
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	s.mu.Unlock()
	rel, err := s.NewRelease(ctx, id, ReleaseRequest{Trigger: "webhook", Actor: actor, Ref: ev.Ref, Commit: ev.SHA, Auto: true})
	if res, ok := skipped(err); ok {
		res.App = id
		return res, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("app preview", "app", parent.Name, "pr", ev.Number, "commit", short(ev.SHA))
	return &HookResult{Status: "queued", Reason: "preview of #" + strconv.Itoa(ev.Number), App: id, Release: rel.ID}, nil
}

func (s *Service) insertPreview(ctx context.Context, parent db.App, name string, sp AppSpec, info PreviewInfo) (string, error) {
	id := uuid.Must(uuid.NewV7()).String()
	spec, err := json.Marshal(previewSpec(sp, info))
	if err != nil {
		return "", err
	}
	meta, err := json.Marshal(info)
	if err != nil {
		return "", err
	}
	secret, err := s.deps.Box.Seal([]byte(NewWebhookSecret()), "app-webhook:"+id)
	if err != nil {
		return "", err
	}
	now := store.Now()
	err = s.deps.Store.Q.InsertPreviewApp(ctx, db.InsertPreviewAppParams{
		ID: id, NodeID: store.LocalNode, Name: name, Spec: string(spec), WebhookSecret: secret, ParentID: parent.ID, PreviewNumber: int64(info.Number), Preview: string(meta),
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			return "", fmt.Errorf("%w: %s", ErrExists, name)
		}
		return "", err
	}
	s.publish(id, "create")
	s.publish(parent.ID, "update")
	return id, nil
}

func previewAddress(domain string, pv *AppPreview) (string, string) {
	if pv.Certificate != "" {
		return domain, "https://" + domain
	}
	return domain, "http://" + domain
}

func (s *Service) recoverPreviewAddress(r db.App, pv *AppPreview) (string, string) {
	if sp, err := s.spec(r); err == nil && sp.Run.Domain != "" {
		return previewAddress(sp.Run.Domain, pv)
	}
	return previewAddress(r.Name+"."+pv.Domain, pv)
}

func (s *Service) savePreview(ctx context.Context, id string, parent AppSpec, next func(r db.App, old *PreviewInfo) *PreviewInfo) error {
	written := false
	if err := s.stamped(ctx, id, func(r db.App) (int64, error) {
		info := next(r, previewOf(r))
		if info == nil {
			written = false
			return 1, nil
		}
		written = true
		spec, err := json.Marshal(previewSpec(parent, *info))
		if err != nil {
			return 0, err
		}
		meta, err := json.Marshal(info)
		if err != nil {
			return 0, err
		}
		return s.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: string(spec), Preview: string(meta), UpdatedAt: nextStamp(r.UpdatedAt), ID: id, Base: r.UpdatedAt})
	}); err != nil {
		return err
	}
	if written {
		s.publish(id, "update")
	}
	return nil
}

func (s *Service) source(ctx context.Context, r db.App) (db.App, AppSpec, error) {
	if r.ParentID == "" {
		sp, err := s.spec(r)
		return r, sp, err
	}
	p, err := s.row(ctx, r.ParentID)
	if err != nil {
		return r, AppSpec{}, fmt.Errorf("parent app: %w", err)
	}
	psp, err := s.spec(p)
	if err != nil {
		return r, AppSpec{}, err
	}
	info := previewOf(r)
	if info == nil {
		return r, AppSpec{}, errors.New("preview details are missing")
	}
	return p, previewSpec(psp, *info), nil
}

func (s *Service) submitDeploy(ctx context.Context, appID, relID, actor string) (string, error) {
	a, err := s.row(ctx, appID)
	if err != nil {
		return "", err
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: JobDeploy, Target: a.Name, LockKey: "app:" + a.ID, Params: DeployParams{AppID: a.ID, ReleaseID: relID}, Actor: actor})
	if err != nil {
		s.CancelRelease(context.WithoutCancel(ctx), relID, err.Error())
		return "", err
	}
	store.LogErr("record the job of release "+relID, s.SetReleaseJob(context.WithoutCancel(ctx), relID, j.ID))
	return j.ID, nil
}

func (s *Service) Restart(ctx context.Context, id, actor string) (string, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", err
	}
	if r.CurrentRelease == "" {
		return "", invalid("release", "the app has no live release")
	}
	rel, err := s.NewRelease(ctx, id, ReleaseRequest{Trigger: "config", Actor: actor, From: r.CurrentRelease, Restart: true})
	if err != nil {
		return "", err
	}
	return s.submitDeploy(ctx, id, rel.ID, actor)
}

func (s *Service) submitDelete(ctx context.Context, p DeleteParams, actor string) (*jobs.Job, error) {
	a, err := s.row(ctx, p.AppID)
	if err != nil {
		return nil, err
	}
	p.AppID = a.ID
	return s.runner.Submit(ctx, jobs.Spec{Kind: JobDelete, Target: a.Name, LockKey: "app:" + a.ID, Params: p, Actor: actor})
}

func previewsLost(old, cur AppSpec) bool {
	if cur.Prebuilt() {
		return !old.Prebuilt()
	}
	oh, or := repoPath(old.Source.URL)
	ch, cr := repoPath(cur.Source.URL)
	return !strings.EqualFold(oh, ch) || !strings.EqualFold(or, cr)
}

func (s *Service) dropPreviews(ctx context.Context, parentID string) error {
	if s.runner == nil {
		return nil
	}
	list, err := s.deps.Store.Q.ListPreviewApps(ctx, parentID)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range list {
		if _, err := s.submitDelete(ctx, DeleteParams{AppID: p.ID, Site: true}, "system"); err != nil {
			errs = append(errs, fmt.Errorf("preview %s: %w", p.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) orphanPreview(ctx context.Context, r db.App, parents map[string]*AppSpec) bool {
	psp, ok := parents[r.ParentID]
	if !ok {
		if parent, err := s.row(ctx, r.ParentID); err == nil {
			if sp, err := s.spec(parent); err == nil {
				psp = &sp
			}
		}
		parents[r.ParentID] = psp
	}
	if psp == nil {
		return false
	}
	sp, err := s.spec(r)
	return err == nil && previewsLost(sp, *psp)
}

func (s *Service) SweepPreviews(ctx context.Context) {
	if s.runner == nil {
		return
	}
	rows, err := s.deps.Store.Q.ListAllPreviewApps(ctx, store.LocalNode)
	if err != nil {
		store.LogErr("list previews to sweep", err)
		return
	}
	now := store.Now()
	parents := map[string]*AppSpec{}
	for _, r := range rows {
		info := previewOf(r)
		if info == nil {
			continue
		}
		orphan := s.orphanPreview(ctx, r, parents)
		if !orphan && (info.ExpiresAt.IsZero() || info.ExpiresAt.After(now)) {
			continue
		}
		if rel, err := s.deps.Store.Q.LatestAppRelease(ctx, r.ID); err == nil && (rel.Status == "queued" || rel.Status == "building" || rel.Status == "deploying") {
			continue
		}
		if _, err := s.submitDelete(ctx, DeleteParams{AppID: r.ID, Site: true}, "system"); err != nil {
			slog.Warn("expire preview", "app", r.Name, "err", err)
			continue
		}
		msg := "preview expired"
		if orphan {
			msg = "preview removed: the parent left its repository"
		}
		slog.Info(msg, "app", r.Name)
	}
}

func (s *Service) sealPreviewPassword(id string, cur []byte, in *string, pv *AppPreview) ([]byte, error) {
	sealed := cur
	if in != nil {
		sealed = nil
		if *in != "" {
			if len(*in) < 8 {
				return nil, invalid("preview_password", "use at least 8 characters")
			}
			var err error
			if sealed, err = s.deps.Box.Seal([]byte(*in), previewPasswordCtx(id)); err != nil {
				return nil, err
			}
		}
	}
	if pv != nil && pv.Enabled && pv.Password && len(sealed) == 0 {
		return nil, invalid("preview_password", "set a password for previews")
	}
	return sealed, nil
}

func previewPasswordCtx(id string) string { return "app-preview-password:" + id }

func (s *Service) previewAccess(parent db.App, pv *AppPreview) (SiteAccess, error) {
	if pv == nil {
		return SiteAccess{}, nil
	}
	acc := SiteAccess{Allow: pv.Allow}
	if pv.Password {
		if len(parent.PreviewPassword) == 0 {
			return SiteAccess{}, errors.New("previews ask for a password, but none is set")
		}
		pw, err := s.deps.Box.Open(parent.PreviewPassword, previewPasswordCtx(parent.ID))
		if err != nil {
			return SiteAccess{}, err
		}
		acc.User, acc.Password = previewUser, string(pw)
	}
	return acc, nil
}

func (s *Service) refreshPreviewAccess(ctx context.Context, parentID string) error {
	if s.deps.SiteAccess == nil {
		return nil
	}
	parent, err := s.row(ctx, parentID)
	if err != nil {
		return err
	}
	sp, err := s.spec(parent)
	if err != nil {
		return err
	}
	acc, err := s.previewAccess(parent, sp.Preview)
	if err != nil {
		return fmt.Errorf("preview access: %w", err)
	}
	list, err := s.deps.Store.Q.ListPreviewApps(ctx, parentID)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range list {
		if p.SiteID == "" {
			continue
		}
		if err := s.deps.SiteAccess(ctx, p.SiteID, acc, "system"); err != nil {
			errs = append(errs, fmt.Errorf("preview access of %s: %w", p.Name, err))
		}
	}
	return errors.Join(errs...)
}

func previewAccessKey(p *AppPreview) string {
	if !p.access() {
		return ""
	}
	return fmt.Sprint(p.Allow, p.Password)
}

func (s *Service) setPreviewComment(ctx context.Context, id, comment string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stamped(ctx, id, func(r db.App) (int64, error) {
		info := previewOf(r)
		if info == nil {
			return 1, nil
		}
		info.Comment = comment
		meta, err := json.Marshal(info)
		if err != nil {
			return 0, err
		}
		return s.deps.Store.Q.SetAppPreview(ctx, db.SetAppPreviewParams{Spec: r.Spec, Preview: string(meta), UpdatedAt: r.UpdatedAt, ID: id, Base: r.UpdatedAt})
	})
}

func (s *Service) commentRemoved(ctx context.Context, r db.App, logf func(string, ...any)) {
	info := previewOf(r)
	if info == nil || info.Comment == "" {
		return
	}
	parent, err := s.row(ctx, r.ParentID)
	if err != nil {
		return
	}
	sp, err := s.spec(parent)
	if err != nil {
		return
	}
	var token string
	if sp.Source.Auth == AuthGitHubApp {
		token, err = s.GitHubCommentToken(ctx, sp.Source.URL)
	} else {
		var cred *Credentials
		if cred, err = s.credentials(ctx, parent); err == nil && cred != nil {
			token = cred.Token
		}
	}
	if err != nil || token == "" {
		return
	}
	rep := newStatusReporter(sp.Source, token, "", r.Name, "", func(f string, a ...any) { logf(f, a...) })
	rep.postComment(ctx, info.Number, info.Comment, previewRemovedComment(r.Name), false)
}
