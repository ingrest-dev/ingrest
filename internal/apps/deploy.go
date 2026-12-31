package apps

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/engine"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type DeployParams struct {
	AppID     string `json:"app_id"`
	ReleaseID string `json:"release_id"`
}

type ReleaseRequest struct {
	Trigger string
	Actor   string
	Ref     string
	Commit  string
	From    string
	Restart bool
	Auto    bool
}

type skipError struct{ reason string }

type releaseSkipped struct{ reason string }

func (e *releaseSkipped) Error() string { return e.reason }

func (e *skipError) Error() string { return e.reason }

func skipped(err error) (*HookResult, bool) {
	var se *skipError
	if errors.As(err, &se) {
		return &HookResult{Status: "ignored", Reason: se.reason}, true
	}
	return nil, false
}

func (s *Service) unchanged(ctx context.Context, app db.App, src AppSource, c *Commit, requested string) string {
	if skipCI(c.Full) && strings.HasPrefix(c.SHA, requested) {
		return "the commit message asks to skip CI"
	}
	if c.Tree == "" || app.CurrentRelease == "" {
		return ""
	}
	cur, err := s.deps.Store.Q.GetAppRelease(ctx, app.CurrentRelease)
	if err != nil || cur.SourceTree != c.Tree {
		return ""
	}
	return "no changes under " + strings.Join(src.watched(), ", ") + " since release #" + strconv.FormatInt(cur.Seq, 10)
}

func activeStatus(status string) bool {
	return status == "queued" || status == "building" || status == "deploying"
}

func (s *Service) coalesce(ctx context.Context, app db.App, ref, commit, noun string) error {
	rels, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: app.ID, Limit: 50})
	if err != nil {
		return err
	}
	moving := false
	for _, rel := range rels {
		if !activeStatus(rel.Status) {
			continue
		}
		if commit != "" && rel.CommitSha == commit {
			return &skipError{noun + " " + short(commit) + " is already in release #" + strconv.FormatInt(rel.Seq, 10)}
		}
		if rel.Status == "queued" && rel.SourceRelease == "" && rel.Ref == ref {
			if commit != "" {
				if err := s.deps.Store.Q.SetAppReleaseCommit(ctx, db.SetAppReleaseCommitParams{CommitSha: commit, Ref: ref, ID: rel.ID}); err != nil {
					return err
				}
			}
			return &skipError{"queued release #" + strconv.FormatInt(rel.Seq, 10) + " deploys the newest " + noun}
		}
		moving = true
	}
	if moving || commit == "" || app.CurrentRelease == "" {
		return nil
	}
	cur, err := s.deps.Store.Q.GetAppRelease(ctx, app.CurrentRelease)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if cur.CommitSha == commit {
		return &skipError{noun + " " + short(commit) + " is already live"}
	}
	return nil
}

const (
	portMin        = 20000
	portMax        = 29999
	tcpProbeWait   = 500 * time.Millisecond
	cloneTimeout   = 15 * time.Minute
	lfsTimeout     = time.Hour
	releaseTimeout = 15 * time.Minute
)

func (s *Service) NewRelease(ctx context.Context, id string, req ReleaseRequest) (db.AppRelease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return db.AppRelease{}, err
	}
	sp, err := s.spec(r)
	if err != nil {
		return db.AppRelease{}, err
	}
	if req.Auto {
		ref, noun := req.Ref, "commit"
		if sp.Prebuilt() {
			ref, noun = sp.Build.Image, "image"
		} else if ref == "" {
			ref = sp.Source.Branch
		}
		if err := s.coalesce(ctx, r, ref, req.Commit, noun); err != nil {
			return db.AppRelease{}, err
		}
	}
	rel := db.AppRelease{ID: uuid.Must(uuid.NewV7()).String(), AppID: id, Trigger: req.Trigger, Actor: req.Actor, Ref: req.Ref, CommitSha: req.Commit, Status: "queued", Builder: sp.Build.Builder, CreatedAt: store.Now()}
	if req.From != "" {
		src, err := s.deps.Store.Q.GetAppRelease(ctx, req.From)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return rel, err
		}
		if err != nil || src.AppID != id {
			return rel, ErrNotFound
		}
		if src.Status != "succeeded" || src.Pruned != 0 || (src.Image == "" && src.Path == "") {
			return rel, invalid("release", "release #%d is no longer kept", src.Seq)
		}
		if src.ID == r.CurrentRelease && !req.Restart {
			return rel, invalid("release", "release #%d is already live", src.Seq)
		}
		rel.SourceRelease, rel.Ref, rel.CommitSha, rel.Message, rel.Author, rel.Builder, rel.Image, rel.Path = src.ID, src.Ref, src.CommitSha, src.Message, src.Author, src.Builder, src.Image, src.Path
	} else if sp.Prebuilt() {
		rel.Ref = sp.Build.Image
	} else if rel.Ref == "" && sp.Source.Trigger != "tag" {
		rel.Ref = sp.Source.Branch
	}
	seq, err := s.deps.Store.Q.NextAppReleaseSeq(ctx, id)
	if err != nil {
		return rel, err
	}
	rel.Seq = seq
	err = s.deps.Store.Q.InsertAppRelease(ctx, db.InsertAppReleaseParams{
		ID: rel.ID, AppID: id, Seq: rel.Seq, Trigger: rel.Trigger, Actor: rel.Actor, Ref: rel.Ref, CommitSha: rel.CommitSha, Status: rel.Status,
		Builder: rel.Builder, Image: rel.Image, Path: rel.Path, SourceRelease: rel.SourceRelease, CreatedAt: rel.CreatedAt,
	})
	if err == nil && rel.SourceRelease != "" {
		store.LogErr("copy the commit of release "+rel.ID, s.deps.Store.Q.SetAppReleaseCommit(ctx, db.SetAppReleaseCommitParams{CommitSha: rel.CommitSha, Message: rel.Message, Author: rel.Author, Ref: rel.Ref, ID: rel.ID}))
	}
	s.publish(id, "release")
	return rel, err
}

func (s *Service) SetReleaseJob(ctx context.Context, rel, job string) error {
	return s.deps.Store.Q.SetAppReleaseJob(ctx, db.SetAppReleaseJobParams{JobID: job, ID: rel})
}

func (s *Service) CancelRelease(ctx context.Context, rel string, msg string) {
	s.finishRelease(ctx, db.FinishAppReleaseParams{Status: "failed", Error: msg, FinishedAt: nullTime(store.Now()), ID: rel})
}

func (s *Service) FailStale(ctx context.Context) error {
	s.sweepWork(ctx)
	rows, err := s.deps.Store.Q.FailStaleAppReleases(ctx, nullTime(store.Now()))
	if err != nil || len(rows) == 0 {
		return err
	}
	for _, r := range rows {
		if err := s.keepLive(ctx, r); err != nil {
			return err
		}
	}
	go s.recoverInterrupted(ctx, rows)
	return nil
}

func (s *Service) ReapplySites(ctx context.Context) error {
	if s.deps.EnsureSite == nil {
		return nil
	}
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range rows {
		if a.SiteID == "" || a.CurrentRelease == "" {
			continue
		}
		sp, err := s.spec(a)
		if err != nil || sp.Static() {
			continue
		}
		rel, err := s.deps.Store.Q.GetAppRelease(ctx, a.CurrentRelease)
		if err != nil || rel.Address == "" {
			continue
		}
		if _, err := s.deps.EnsureSite(ctx, a.SiteID, SiteRef{App: a.Name, Domain: sp.Run.Domain, Address: rel.Address, Routes: releaseRoutes(sp, rel), Actor: "system"}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) keepLive(ctx context.Context, rel db.AppRelease) error {
	app, err := s.deps.Store.Q.GetApp(ctx, rel.AppID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && app.CurrentRelease != rel.ID {
		return nil
	}
	if err != nil {
		return err
	}
	return s.deps.Store.Q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", FinishedAt: nullTime(store.Now()), ID: rel.ID})
}

func (s *Service) sweepWork(ctx context.Context) {
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		slog.Warn("clean interrupted builds", "err", err)
		return
	}
	remove := func(pattern string) {
		found, err := filepath.Glob(pattern)
		if err != nil {
			return
		}
		for _, p := range found {
			if err := os.RemoveAll(p); err != nil {
				slog.Warn("clean interrupted builds", "path", p, "err", err)
			}
		}
	}
	remove(filepath.Join(s.deps.Data, "detect-*"))
	remove(filepath.Join(s.deps.Data, ".detect-*.clone-*"))
	for _, r := range rows {
		remove(filepath.Join(s.deps.Data, "apps", r.ID, "builds", "*"))
		remove(filepath.Join(s.deps.SitesRoot, r.Name, "releases", ".*"))
		if s.deps.AppsRoot != "" {
			remove(filepath.Join(s.appFiles(r.Name), "releases", ".*"))
		}
	}
}

const (
	restoreTries = 36
	restoreLimit = 10 * time.Minute
)

func (s *Service) recoverInterrupted(ctx context.Context, rels []db.AppRelease) {
	pending := map[string]db.AppRelease{}
	for _, r := range rels {
		if old, ok := pending[r.AppID]; !ok || r.Seq > old.Seq {
			pending[r.AppID] = r
		}
	}
	tries := map[string]int{}
	for {
		for id, rel := range pending {
			held, err := s.restoreHeld(ctx, rel)
			if err == nil && held {
				delete(pending, id)
				continue
			}
			if !held {
				continue
			}
			slog.Debug("restore interrupted release", "app", id, "err", err)
			if tries[id]++; tries[id] >= restoreTries {
				slog.Warn("could not restore the live release after an interrupted deploy", "app", id, "err", err)
				delete(pending, id)
			}
		}
		if len(pending) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *Service) restoreHeld(ctx context.Context, rel db.AppRelease) (bool, error) {
	if s.runner != nil {
		release, ok := s.runner.TryHold("app:" + rel.AppID)
		if !ok {
			return false, nil
		}
		defer release()
	}
	ctx, cancel := context.WithTimeout(jobs.WithPanelStop(ctx), restoreLimit)
	defer cancel()
	return true, s.restoreLive(ctx, rel)
}

func (s *Service) restoreLive(ctx context.Context, rel db.AppRelease) error {
	app, err := s.deps.Store.Q.GetApp(ctx, rel.AppID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	spec, err := s.spec(app)
	if err != nil {
		slog.Warn("restore interrupted release: bad app spec", "app", app.Name, "err", err)
		return nil
	}
	var cur db.AppRelease
	if app.CurrentRelease != "" {
		if cur, err = s.deps.Store.Q.GetAppRelease(ctx, app.CurrentRelease); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if spec.Static() {
		return s.restoreStatic(app, cur)
	}
	if spec.Compose() {
		if cur.Path == "" {
			return s.downCompose(ctx, app, spec, false, io.Discard)
		}
		return s.restoreCompose(ctx, app, spec, cur)
	}
	rt, err := s.runtimeOf(ctx, spec.Run.Runtime)
	if err != nil {
		return err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		slog.Warn("restore interrupted release", "app", app.Name, "err", err)
		return nil
	}
	if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
		return err
	}
	live, err := s.startCurrent(ctx, cli, app, cur)
	if err != nil {
		return err
	}
	if !live && rel.Container != "" && rel.ID != cur.ID {
		ok, err := containerRunning(ctx, cli, rel.Container)
		if err != nil {
			return err
		}
		if ok {
			if err := s.deps.Store.Q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: rel.ID, ID: app.ID}); err != nil {
				return err
			}
			if err := s.deps.Store.Q.FinishAppRelease(ctx, db.FinishAppReleaseParams{Status: "succeeded", FinishedAt: nullTime(store.Now()), ID: rel.ID}); err != nil {
				return err
			}
			slog.Info("kept the interrupted release: it passed its health check and nothing else is live", "app", app.Name, "container", rel.Container)
			cur, live = rel, true
		}
	}
	if live && rel.Container != "" && cur.Address != "" && app.SiteID != "" && s.deps.EnsureSite != nil {
		if _, err := s.deps.EnsureSite(ctx, app.SiteID, SiteRef{App: app.Name, Domain: spec.Run.Domain, Address: cur.Address, Actor: "system"}); err != nil {
			return fmt.Errorf("point the site back: %w", err)
		}
	}
	return s.removeInterrupted(ctx, cli, app, cur, rel)
}

func (s *Service) startCurrent(ctx context.Context, cli *client.Client, app db.App, cur db.AppRelease) (bool, error) {
	if cur.Container == "" {
		return false, nil
	}
	ins, err := cli.ContainerInspect(ctx, cur.Container, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ins.Container.State != nil && ins.Container.State.Running {
		return true, nil
	}
	if _, err := cli.ContainerStart(ctx, ins.Container.ID, client.ContainerStartOptions{}); err != nil {
		return false, err
	}
	slog.Info("started the live release again after an interrupted deploy", "app", app.Name, "container", cur.Container)
	return true, nil
}

func containerRunning(ctx context.Context, cli *client.Client, name string) (bool, error) {
	ins, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ins.Container.State != nil && ins.Container.State.Running, nil
}

func (s *Service) removeInterrupted(ctx context.Context, cli *client.Client, app db.App, cur, rel db.AppRelease) error {
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelApp+"="+app.ID)})
	if err != nil {
		return err
	}
	for _, c := range list.Items {
		name := strings.TrimPrefix(firstName(c.Names), "/")
		if name == cur.Container {
			continue
		}
		if owner, err := s.deps.Store.Q.GetAppRelease(ctx, c.Labels[LabelRelease]); err == nil && owner.Seq > rel.Seq {
			continue
		}
		if _, err := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
		slog.Info("removed a container left by an interrupted deploy", "app", app.Name, "container", name)
	}
	return nil
}

func (s *Service) restoreStatic(app db.App, cur db.AppRelease) error {
	if cur.Path == "" {
		return nil
	}
	dir := filepath.Join(s.deps.SitesRoot, app.Name)
	target, err := filepath.Rel(dir, cur.Path)
	if err != nil {
		return err
	}
	link := filepath.Join(dir, "current")
	if got, err := os.Readlink(link); err == nil && got == target {
		return nil
	}
	slog.Info("restored the live static release after an interrupted deploy", "app", app.Name, "path", cur.Path)
	return swapLink(link, target)
}

func swapLink(link, target string) error {
	tmp := link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

type deployRun struct {
	s       *Service
	run     *jobs.Run
	app     db.App
	src     db.App
	preview *PreviewInfo
	spec    AppSpec
	env     []EnvVar
	rel     db.AppRelease
	cred    *Credentials
	log     io.Writer
	mask    func([]byte) []byte
	workdir string
	status  *statusReporter
	live    bool
	compose *composeBuild
}

func (d *deployRun) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if d.mask != nil {
		line = string(d.mask([]byte(line)))
	}
	d.run.Log(line)
}

func (s *Service) RunDeploy(ctx context.Context, run *jobs.Run, p DeployParams) error {
	r, err := s.row(ctx, p.AppID)
	if err != nil {
		return err
	}
	rel, err := s.deps.Store.Q.GetAppRelease(ctx, p.ReleaseID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil || rel.AppID != r.ID {
		return ErrNotFound
	}
	d := &deployRun{s: s, run: run, app: r, rel: rel, log: run}
	err = d.guarded(ctx)
	if err != nil && d.live {
		d.logf("warning: %v", err)
		err = nil
	}
	status, msg := "succeeded", ""
	var skip *releaseSkipped
	if errors.As(err, &skip) {
		status, msg, err = "skipped", skip.reason, nil
	}
	if err != nil {
		status, msg = "failed", err.Error()
		if errors.Is(ctx.Err(), context.Canceled) {
			status, msg = "canceled", "canceled"
		}
		if d.mask != nil {
			msg = string(d.mask([]byte(msg)))
		}
	}
	fctx := context.WithoutCancel(ctx)
	s.finishRelease(fctx, db.FinishAppReleaseParams{Status: status, Error: msg, FinishedAt: nullTime(store.Now()), ID: rel.ID})
	d.refreshStatusToken(fctx)
	if status == "skipped" {
		d.status.skipped(fctx, msg)
	} else {
		d.status.finish(fctx, status == "succeeded", msg)
	}
	if status == "succeeded" || status == "failed" {
		d.commentPreview(fctx, status == "succeeded")
	}
	if d.workdir != "" {
		_ = os.RemoveAll(d.workdir)
	}
	if err != nil && d.spec.Run.Keep > 0 {
		d.prune(fctx)
	}
	s.publish(r.ID, "release")
	switch status {
	case "canceled":
		return context.Canceled
	case "failed":
		return errors.New(msg)
	}
	return nil
}

func (d *deployRun) guarded(ctx context.Context) (err error) {
	defer func() {
		if p := recover(); p != nil {
			crash.Report("deploy", p, debug.Stack())
			err = fmt.Errorf("internal error: %v", p)
		}
	}()
	return d.execute(ctx)
}

func (d *deployRun) execute(ctx context.Context) error {
	s := d.s
	var err error
	if d.src, d.spec, err = s.source(ctx, d.app); err != nil {
		return err
	}
	d.preview = previewOf(d.app)
	if d.env, err = s.env(d.src); err != nil {
		return err
	}
	if d.preview != nil {
		parent, err := s.spec(d.src)
		if err != nil {
			return err
		}
		d.env = previewEnv(d.env, parent.Preview, d.logf)
	}
	if s.deps.CheckSite != nil && d.app.SiteID == "" && (d.spec.Run.Domain != "" || d.spec.Static()) {
		if err := s.deps.CheckSite(ctx, SiteRef{App: d.app.Name, Domain: d.spec.Run.Domain, Static: staticRef(d.spec)}); err != nil {
			return err
		}
	}
	var secrets []string
	for _, e := range d.env {
		if e.Secret {
			secrets = append(secrets, e.Value)
		}
	}
	if d.cred, err = s.deployCredentials(ctx, d); err != nil {
		return err
	}
	if d.cred.Token != "" {
		secrets = append(secrets, d.cred.Token)
	}
	d.mask = maskSecrets(secrets)
	d.log = &lineWriter{w: d.run, mask: d.mask}
	d.report(ctx, d.rel.CommitSha)
	if err := s.deps.Store.Q.StartAppRelease(ctx, db.StartAppReleaseParams{Status: "building", StartedAt: nullTime(store.Now()), ID: d.rel.ID}); err != nil {
		return err
	}
	s.publish(d.app.ID, "release")
	if d.rel.SourceRelease != "" {
		if d.rel.Trigger == "config" {
			d.logf("Restarting %s (%s) with the new configuration", short(d.rel.CommitSha), d.rel.Ref)
		} else {
			d.logf("Rolling back to %s (%s)", short(d.rel.CommitSha), d.rel.Ref)
		}
		return d.activate(ctx)
	}
	if d.spec.Prebuilt() {
		if err := d.pullImage(ctx); err != nil {
			return err
		}
	} else {
		if err := d.checkout(ctx); err != nil {
			return err
		}
		if d.spec.Compose() {
			if err := d.buildCompose(ctx); err != nil {
				return err
			}
			return d.activate(ctx)
		}
		if err := d.buildArtifact(ctx); err != nil {
			return err
		}
	}
	if !d.spec.Static() && s.deps.CheckImage != nil {
		rt, err := s.runtimeOf(ctx, d.spec.Run.Runtime)
		if err != nil {
			return err
		}
		if err := s.deps.CheckImage(ctx, d.logf, rt.Name(), d.rel.Image, d.app.Name); err != nil {
			return err
		}
	}
	return d.activate(ctx)
}

func staticRef(sp AppSpec) string {
	if sp.Static() {
		return "current"
	}
	return ""
}

func (d *deployRun) checkout(ctx context.Context) error {
	s := d.s
	src := d.spec.Source
	ref := d.rel.Ref
	if src.Trigger == "tag" && ref == "" {
		d.logf("Resolving the latest tag matching %s", src.Branch)
		t, err := ResolveTag(ctx, src, d.cred)
		if err != nil {
			return err
		}
		ref = t
	}
	d.workdir = filepath.Join(s.deps.Data, "apps", d.app.ID, "builds", strconv.FormatInt(d.rel.Seq, 10))
	_ = os.RemoveAll(d.workdir)
	if err := os.MkdirAll(d.workdir, 0o700); err != nil {
		return err
	}
	dir := filepath.Join(d.workdir, "src")
	requested := d.rel.CommitSha
	auto := d.rel.Trigger == "webhook" && requested != "" && d.preview == nil
	d.logf("git clone %s (%s)", src.URL, ref)
	cctx, cancel := context.WithTimeout(ctx, cloneTimeout)
	defer cancel()
	c, err := Checkout(cctx, dir, src, ref, d.cred, nil)
	if seen := d.cred.Seen(); seen != "" && d.src.HostKey == "" && d.spec.Source.Auth == "key" {
		if err := s.deps.Store.Q.PinAppHostKey(ctx, db.PinAppHostKeyParams{HostKey: seen, ID: d.src.ID}); err != nil {
			return fmt.Errorf("the SSH host key could not be pinned: %w", err)
		}
		d.src.HostKey = seen
	}
	if err != nil {
		return timedOut(cctx, ctx, "git clone", cloneTimeout, err)
	}
	if d.rel.CommitSha != "" && !strings.HasPrefix(c.SHA, d.rel.CommitSha) {
		d.logf("%s moved on: building %s instead of %s", ref, short(c.SHA), short(d.rel.CommitSha))
	}
	if src.LFS {
		lctx, cancel := context.WithTimeout(ctx, lfsTimeout)
		defer cancel()
		if err := FetchLFS(lctx, dir, src, d.cred, d.logf); err != nil {
			return timedOut(lctx, ctx, "git lfs", lfsTimeout, err)
		}
	}
	d.rel.CommitSha, d.rel.Message, d.rel.Author, d.rel.Ref = c.SHA, c.Message, c.Author, ref
	if err := s.deps.Store.Q.SetAppReleaseCommit(ctx, db.SetAppReleaseCommitParams{CommitSha: c.SHA, Message: c.Message, Author: c.Author, Ref: ref, ID: d.rel.ID}); err != nil {
		return err
	}
	if err := s.deps.Store.Q.SetAppReleaseTree(ctx, db.SetAppReleaseTreeParams{SourceTree: c.Tree, ID: d.rel.ID}); err != nil {
		return err
	}
	d.logf("Commit %s · %s · %s", short(c.SHA), c.Author, c.Message)
	if auto {
		if reason := s.unchanged(ctx, d.app, src, c, requested); reason != "" {
			d.logf("Skipped: %s", reason)
			return &releaseSkipped{reason}
		}
	}
	d.report(ctx, c.SHA)
	s.publish(d.app.ID, "release")
	return nil
}

func (d *deployRun) report(ctx context.Context, sha string) {
	if sha == "" || d.status != nil && d.status.sha == sha {
		return
	}
	target := ""
	if d.preview != nil {
		target = d.preview.Address
	}
	d.status = newStatusReporter(d.spec.Source, d.cred.Token, sha, d.app.Name, target, d.logf)
	d.status.pending(ctx)
}

func (d *deployRun) commentPreview(ctx context.Context, ok bool) {
	if d.preview == nil || d.status == nil {
		return
	}
	s := d.s
	if d.spec.Source.Auth == AuthGitHubApp {
		tok, err := s.GitHubCommentToken(ctx, d.spec.Source.URL)
		var se *githubStatusError
		switch {
		case errors.As(err, &se) && (se.Code == http.StatusForbidden || se.Code == http.StatusUnprocessableEntity):
			d.logf("warning: no link in the pull request: the GitHub App needs the Pull requests write permission; accept it in the App settings on GitHub")
			return
		case err != nil:
			d.logf("warning: no link in the pull request: %v", err)
			return
		}
		d.status.comment = tok
	}
	id := d.status.postComment(ctx, d.preview.Number, d.preview.Comment, previewComment(d.app.Name, d.preview.Address, d.status.sha, ok), true)
	if id != d.preview.Comment {
		d.preview.Comment = id
		store.LogErr("save preview comment", s.setPreviewComment(ctx, d.app.ID, id))
	}
}

func (s *Service) deployCredentials(ctx context.Context, d *deployRun) (*Credentials, error) {
	if d.app.ParentID != "" || d.spec.Source.Auth != AuthGitHubApp {
		return s.credentials(ctx, d.src)
	}
	tok, err := s.appToken(ctx, d.src, &d.spec)
	if err != nil && (tok == "" || !errors.Is(err, ErrStale)) {
		return nil, err
	}
	return &Credentials{HostKey: d.src.HostKey, Token: tok}, nil
}

func (d *deployRun) refreshStatusToken(ctx context.Context) {
	if d.status == nil || d.spec.Source.Auth != AuthGitHubApp {
		return
	}
	tok, err := d.s.GitHubRepoToken(ctx, d.spec.Source.URL)
	if err != nil {
		d.logf("warning: no fresh token for the commit status: %v", err)
		return
	}
	d.status.token = tok
}

func (d *deployRun) buildArtifact(ctx context.Context) error {
	s := d.s
	ctxDir := filepath.Join(d.workdir, "src", filepath.FromSlash(d.spec.Source.Root))
	if fi, err := os.Stat(ctxDir); err != nil || !fi.IsDir() {
		return fmt.Errorf("directory %s was not found in the repository", d.spec.Source.Root)
	}
	if err := d.waitBuildSlot(ctx); err != nil {
		return err
	}
	defer s.releaseBuilder()
	limit := time.Duration(d.spec.Build.Timeout) * time.Minute
	if limit == 0 {
		limit = defaultBuildTimeout * time.Minute
	}
	bctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return timedOut(bctx, ctx, "the build", limit, d.runBuild(bctx, ctxDir))
}

func timedOut(limited, parent context.Context, what string, limit time.Duration, err error) error {
	if err != nil && errors.Is(limited.Err(), context.DeadlineExceeded) && parent.Err() == nil {
		return fmt.Errorf("%s did not finish within %s", what, limit)
	}
	return err
}

func (d *deployRun) waitBuildSlot(ctx context.Context) error {
	sem := d.s.buildSem
	select {
	case sem <- struct{}{}:
		return nil
	default:
	}
	d.logf("Waiting for the build of another app to finish")
	return d.run.Parked(func() error {
		select {
		case sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

func publishTree(tmp, final string) error {
	err := checkLinks(tmp)
	if err == nil {
		err = readableTree(tmp)
	}
	if err == nil {
		_ = os.RemoveAll(final)
		err = os.Rename(tmp, final)
	}
	if err != nil {
		_ = os.RemoveAll(tmp)
	}
	return err
}

func (d *deployRun) buildRequest(dir string) buildRequest {
	box := d.s.deps.Box
	return buildRequest{spec: d.spec, workdir: d.workdir, context: dir, logf: d.logf, log: d.log, mask: d.mask, salt: box.Derive("app-build-salt:"+d.src.ID, 16), cache: hex.EncodeToString(box.Derive("app-build-cache:"+d.app.ID, 16)), fork: d.preview != nil && d.preview.Fork}
}

func (d *deployRun) runBuild(ctx context.Context, ctxDir string) error {
	s := d.s
	b, err := s.ensureBuilder(ctx, d.logf)
	if err != nil {
		return err
	}
	if err := b.limit(ctx, d.spec.Build.CPU, d.spec.Build.Memory); err != nil {
		d.logf("warning: build limits were not applied: %v", err)
	}
	req := d.buildRequest(ctxDir)
	req.env = d.env
	if d.spec.Static() {
		base := filepath.Join(s.deps.SitesRoot, d.app.Name, "releases")
		name := fmt.Sprintf("%d-%s", d.rel.Seq, short(d.rel.CommitSha))
		tmp := filepath.Join(base, "."+name)
		_ = os.RemoveAll(tmp)
		if err := mkdirReadable(s.deps.SitesRoot, tmp); err != nil {
			return err
		}
		req.output = tmp
		if err := s.build(ctx, b, req, nil); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
		final := filepath.Join(base, name)
		if err := publishTree(tmp, final); err != nil {
			return fmt.Errorf("build output: %w", err)
		}
		d.rel.Path = final
		d.logf("Build output stored in %s", final)
		return s.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Path: final, ID: d.rel.ID})
	}
	rt, err := s.runtimeOf(ctx, d.spec.Run.Runtime)
	if err != nil {
		return err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return err
	}
	req.image = fmt.Sprintf("ingrest-app/%s:%d-%s", d.app.Name, d.rel.Seq, short(d.rel.CommitSha))
	err = s.build(ctx, b, req, func(r io.Reader) error {
		res, err := cli.ImageLoad(ctx, r, client.ImageLoadWithQuiet(true))
		if err != nil {
			return fmt.Errorf("load image into %s: %w", rt.Name(), err)
		}
		defer func() { _ = res.Close() }()
		return engine.DrainJSON(res)
	})
	if err != nil {
		return err
	}
	image, err := loadedImage(ctx, cli, req.image)
	if err != nil {
		return err
	}
	d.rel.Image = image
	d.logf("Image %s loaded into %s", image, rt.Name())
	return s.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Image: image, ID: d.rel.ID})
}

func (d *deployRun) activate(ctx context.Context) error {
	s := d.s
	if err := s.deps.Store.Q.SetAppReleaseStatus(ctx, db.SetAppReleaseStatusParams{Status: "deploying", ID: d.rel.ID}); err != nil {
		return err
	}
	s.publish(d.app.ID, "release")
	var prev *db.AppRelease
	if d.app.CurrentRelease != "" {
		p, err := s.deps.Store.Q.GetAppRelease(ctx, d.app.CurrentRelease)
		switch {
		case err == nil:
			prev = &p
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("current release: %w", err)
		}
	}
	var err error
	switch {
	case d.spec.Static():
		err = d.activateStatic(ctx)
	case d.spec.Compose():
		err = d.activateCompose(ctx, prev)
	default:
		err = d.activateContainer(ctx, prev)
	}
	if err != nil {
		return err
	}
	d.logf("Release #%d is live", d.rel.Seq)
	d.prune(context.WithoutCancel(ctx))
	return nil
}

func (s *Service) finishRelease(ctx context.Context, p db.FinishAppReleaseParams) {
	var err error
	for i := range 3 {
		if i > 0 {
			time.Sleep(time.Duration(i) * time.Second)
		}
		if err = s.deps.Store.Q.FinishAppRelease(ctx, p); err == nil {
			return
		}
	}
	slog.Error("finish release: it stays deploying until the next start", "release", p.ID, "err", err)
}

func (d *deployRun) commit(ctx context.Context) error {
	if err := d.s.deps.Store.Q.SetAppCurrentRelease(ctx, db.SetAppCurrentReleaseParams{CurrentRelease: d.rel.ID, ID: d.app.ID}); err != nil {
		return err
	}
	d.app.CurrentRelease = d.rel.ID
	d.live = true
	return nil
}

func (d *deployRun) activateStatic(ctx context.Context) error {
	s := d.s
	if d.rel.Path == "" {
		return errors.New("the release has no build output")
	}
	if _, err := os.Stat(d.rel.Path); err != nil {
		return fmt.Errorf("build output of the release is missing: %w", err)
	}
	if d.rel.SourceRelease != "" {
		if err := s.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Path: d.rel.Path, ID: d.rel.ID}); err != nil {
			return err
		}
	}
	dir := filepath.Join(s.deps.SitesRoot, d.app.Name)
	link := filepath.Join(dir, "current")
	target, err := filepath.Rel(dir, d.rel.Path)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	bctx := context.WithoutCancel(ctx)
	old, _ := os.Readlink(link)
	if err := swapLink(link, target); err != nil {
		return err
	}
	d.logf("current → %s", target)
	undo := func() {
		if old == "" {
			_ = os.Remove(link)
		} else if err := swapLink(link, old); err != nil {
			d.logf("warning: could not restore %s: %v", link, err)
		}
	}
	if err := d.ensureSite(bctx, SiteRef{Static: "current", SPA: d.spec.Run.SPA}); err != nil {
		undo()
		return err
	}
	if err := d.commit(bctx); err != nil {
		undo()
		return err
	}
	return nil
}

func (d *deployRun) ensureSite(ctx context.Context, ref SiteRef) error {
	s := d.s
	if s.deps.EnsureSite == nil || d.spec.Run.Domain == "" && d.app.SiteID == "" {
		return nil
	}
	if _, err := s.row(ctx, d.app.ID); err != nil {
		return err
	}
	if d.spec.Run.Domain == "" {
		d.logf("The app has no domain now; its site stays and keeps following the app until you delete it")
	}
	ref.App, ref.Domain, ref.Actor = d.app.Name, d.spec.Run.Domain, d.run.Actor()
	ref.TLS, ref.Certificate = d.spec.Run.TLS, d.spec.Run.Certificate
	if d.preview != nil {
		parent, err := s.row(ctx, d.src.ID)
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
		ref.Access = &acc
	}
	id, err := s.deps.EnsureSite(ctx, d.app.SiteID, ref)
	if err != nil {
		return fmt.Errorf("site: %w", err)
	}
	if id != d.app.SiteID {
		d.app.SiteID = id
		if id != "" {
			d.logf("Site %s serves %s", d.app.Name, d.spec.Run.Domain)
		}
		return s.deps.Store.Q.SetAppSite(ctx, db.SetAppSiteParams{SiteID: id, ID: d.app.ID})
	}
	return nil
}

func (d *deployRun) removeOwn(ctx context.Context, cli *client.Client, name string) error {
	ins, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if c := ins.Container.Config; c == nil || c.Labels[LabelApp] != d.app.ID {
		return fmt.Errorf("a container named %s exists and does not belong to this app; it was left alone, the next deploy uses another name", name)
	}
	if _, err := cli.ContainerRemove(ctx, ins.Container.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return nil
}

func (d *deployRun) removeOthers(ctx context.Context, cli *client.Client, keep string) {
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelApp+"="+d.app.ID)})
	if err != nil {
		d.logf("warning: could not list old containers: %v", err)
		return
	}
	for _, c := range list.Items {
		if c.ID == keep {
			continue
		}
		name := strings.TrimPrefix(firstName(c.Names), "/")
		d.logf("Removing %s", name)
		if _, err := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			d.logf("warning: could not remove %s: %v", name, err)
		}
	}
}

func (d *deployRun) activateContainer(ctx context.Context, prev *db.AppRelease) error {
	s := d.s
	rt, err := s.runtimeOf(ctx, d.spec.Run.Runtime)
	if err != nil {
		return err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return err
	}
	if d.rel.Image == "" {
		return errors.New("the release has no image")
	}
	img, err := cli.ImageInspect(ctx, d.rel.Image)
	if err != nil {
		return fmt.Errorf("image %s is missing: %w", d.rel.Image, err)
	}
	if img.Config != nil {
		if bare := uncovered(img.Config.Volumes, d.spec.Run.Volumes); len(bare) > 0 {
			d.logf("warning: the image declares %s; each release gets new empty anonymous volumes there, data does not carry over and old volumes stay on disk. Add a volume for these paths to keep the data", strings.Join(bare, ", "))
		}
	}
	if err := d.ensureVolumes(ctx, cli); err != nil {
		return err
	}
	if len(d.spec.Run.Volumes) > 0 && d.spec.Run.Strategy == "zero" {
		d.logf("note: zero-downtime strategy with volumes: the old and the new release share them during the switch")
	}
	var prevID string
	prevAddr := ""
	if prev != nil && prev.Container != "" {
		if ins, err := cli.ContainerInspect(ctx, prev.Container, client.ContainerInspectOptions{}); err == nil {
			prevID = ins.Container.ID
			prevAddr = prev.Address
		}
	}
	recreate := d.spec.Run.Strategy == "recreate" && prevID != ""
	port := 0
	if recreate {
		if _, p, err := net.SplitHostPort(prevAddr); err == nil {
			port, _ = strconv.Atoi(p)
		}
	}
	if port == 0 {
		if port, err = s.freePort(ctx); err != nil {
			return err
		}
		defer s.releasePort(port)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	name := fmt.Sprintf("%s-%d", d.app.Name, d.rel.Seq)
	if err := d.removeOwn(ctx, cli, name); err != nil {
		return err
	}
	opts, err := d.containerOptions(name, port)
	if err == nil {
		opts.HostConfig.LogConfig = engine.LogConfig()
	}
	if err != nil {
		return err
	}
	if nw := d.spec.Run.Network; nw != "" {
		if _, err := cli.NetworkInspect(ctx, nw, client.NetworkInspectOptions{}); err != nil {
			return fmt.Errorf("network %s: %w", nw, err)
		}
	}
	if err := d.release(ctx, cli, opts); err != nil {
		return err
	}
	stopTimeout := 10
	if recreate {
		d.logf("Stopping %s (recreate strategy)", prev.Container)
		if _, err := cli.ContainerStop(ctx, prevID, client.ContainerStopOptions{Timeout: &stopTimeout}); err != nil {
			return fmt.Errorf("stop previous release: %w", err)
		}
	}
	bctx := context.WithoutCancel(ctx)
	restore := func() {
		if !recreate {
			return
		}
		if !d.spec.Run.AutoRollback {
			d.logf("The previous release stays stopped: auto rollback is off")
			return
		}
		d.logf("Starting the previous release again")
		sctx, cancel := engine.Detached(ctx)
		defer cancel()
		if _, err := cli.ContainerStart(sctx, prevID, client.ContainerStartOptions{}); err != nil {
			d.logf("warning: could not start the previous release: %v", err)
		}
	}
	d.logf("Starting %s on %s", name, addr)
	res, err := cli.ContainerCreate(ctx, opts)
	if err != nil {
		restore()
		return fmt.Errorf("create container: %w", err)
	}
	cleanup := func() {
		engine.ForceRemove(ctx, cli, res.ID, false)
	}
	abort := func(err error) error {
		cleanup()
		restore()
		return err
	}
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return abort(fmt.Errorf("start container: %w", err))
	}
	if err := d.waitHealthy(ctx, cli, res.ID, addr); err != nil {
		lctx, cancel := engine.Detached(ctx)
		defer cancel()
		d.containerLogs(lctx, cli, res.ID)
		return abort(err)
	}
	if err := ctx.Err(); err != nil {
		return abort(err)
	}
	if err := s.deps.Store.Q.SetAppReleaseArtifact(bctx, db.SetAppReleaseArtifactParams{Image: d.rel.Image, Container: name, Address: addr, ID: d.rel.ID}); err != nil {
		return abort(err)
	}
	if err := d.ensureSite(bctx, SiteRef{Address: addr}); err != nil {
		return abort(err)
	}
	if err := d.commit(bctx); err != nil {
		cleanup()
		restore()
		if prevID != "" {
			if serr := d.ensureSite(bctx, SiteRef{Address: prevAddr}); serr != nil {
				err = errors.Join(err, serr)
			}
		}
		return err
	}
	if prevID != "" && !recreate {
		drain := time.Duration(d.spec.Run.Drain) * time.Second
		d.logf("Draining %s for %s", prev.Container, drain)
		select {
		case <-ctx.Done():
			d.logf("Drain cut short: the release is already live")
		case <-time.After(drain):
		}
	}
	rctx, cancel := engine.Detached(ctx)
	defer cancel()
	d.removeOthers(rctx, cli, res.ID)
	return nil
}

func (d *deployRun) release(ctx context.Context, cli *client.Client, base client.ContainerCreateOptions) error {
	cmd := d.spec.Run.Release
	if cmd == "" {
		return nil
	}
	if d.rel.SourceRelease != "" {
		d.logf("Release command skipped: the image was already released")
		return nil
	}
	cfg := *base.Config
	useShell(&cfg, cmd)
	cfg.ExposedPorts = nil
	cfg.Labels = maps.Clone(base.Config.Labels)
	cfg.Labels["dev.ingrest.app.task"] = "release"
	hc := *base.HostConfig
	hc.PortBindings = nil
	hc.RestartPolicy = container.RestartPolicy{}
	name := base.Name + "-release"
	if err := d.removeOwn(ctx, cli, name); err != nil {
		return err
	}
	d.logf("$ %s", cmd)
	res, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &cfg, HostConfig: &hc, Name: name})
	if err != nil {
		return fmt.Errorf("create release container: %w", err)
	}
	defer func() {
		engine.ForceRemove(ctx, cli, res.ID, false)
	}()
	rctx, cancel := context.WithTimeout(ctx, releaseTimeout)
	defer cancel()
	if _, err := cli.ContainerStart(rctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start release container: %w", err)
	}
	logs, err := cli.ContainerLogs(rctx, res.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return err
	}
	defer func() { _ = logs.Close() }()
	w := &lineWriter{w: d.run, mask: d.mask}
	_, _ = stdcopy.StdCopy(w, w, logs)
	w.Flush()
	wait := cli.ContainerWait(rctx, res.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case r := <-wait.Result:
		if r.StatusCode != 0 {
			return fmt.Errorf("the release command exited with code %d", r.StatusCode)
		}
		d.logf("Release command finished")
		return nil
	case err := <-wait.Error:
		if errors.Is(rctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("the release command did not finish within %s", releaseTimeout)
		}
		return err
	}
}

func useShell(cfg *container.Config, cmd string) {
	cfg.Entrypoint = []string{"/bin/sh", "-c"}
	cfg.Cmd = []string{cmd}
}

func (d *deployRun) containerOptions(name string, port int) (client.ContainerCreateOptions, error) {
	run := d.spec.Run
	cfg := &container.Config{
		Image:  d.rel.Image,
		Labels: map[string]string{LabelApp: d.app.ID, LabelRelease: d.rel.ID, LabelAppName: d.app.Name},
	}
	if run.Start != "" && d.spec.Build.Builder != "railpack" {
		useShell(cfg, run.Start)
	}
	cfg.Env = append(cfg.Env, "PORT="+strconv.Itoa(run.Port))
	if d.preview != nil {
		cfg.Env = append(cfg.Env, "INGREST_PREVIEW="+strconv.Itoa(d.preview.Number), "INGREST_PREVIEW_URL="+d.preview.Address)
		cfg.Labels["dev.ingrest.app.parent"] = d.app.ParentID
	}
	for _, e := range d.env {
		if e.Scope != "build" {
			cfg.Env = append(cfg.Env, e.Key+"="+e.Value)
		}
	}
	p, err := network.ParsePort(fmt.Sprintf("%d/tcp", run.Port))
	if err != nil {
		return client.ContainerCreateOptions{}, err
	}
	cfg.ExposedPorts = network.PortSet{p: struct{}{}}
	hc := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		PortBindings:  network.PortMap{p: {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: strconv.Itoa(port)}}},
	}
	if run.Network != "" {
		hc.NetworkMode = container.NetworkMode(run.Network)
	}
	if run.CPU > 0 {
		hc.NanoCPUs = int64(run.CPU * 1e9)
	}
	if run.Memory > 0 {
		hc.Memory = int64(run.Memory) << 20
	}
	for _, v := range run.Volumes {
		hc.Mounts = append(hc.Mounts, mount.Mount{Type: mount.TypeVolume, Source: VolumeName(d.app.Name, v.Name), Target: v.Path, ReadOnly: v.ReadOnly})
	}
	return client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: name}, nil
}

func probeTCP(ctx context.Context, addr string) error {
	c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.SetReadDeadline(time.Now().Add(tcpProbeWait)); err != nil {
		return err
	}
	var b [1]byte
	n, err := c.Read(b[:])
	var ne net.Error
	if n > 0 || errors.As(err, &ne) && ne.Timeout() {
		return nil
	}
	return fmt.Errorf("the connection was closed: %w", err)
}

func probeHTTP(ctx context.Context, hc *http.Client, url string) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false, err
	}
	res, err := hc.Do(req)
	if err != nil {
		return "", false, err
	}
	_ = res.Body.Close()
	return res.Status, res.StatusCode < 400, nil
}

func (d *deployRun) waitHealthy(ctx context.Context, cli *client.Client, id, addr string) error {
	path := d.spec.Run.Health
	if path == "" {
		d.logf("Waiting for the app to answer on %s", addr)
	} else {
		d.logf("Health check GET http://%s%s", addr, path)
	}
	hc := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	wait := time.Duration(d.spec.Run.HealthTimeout) * time.Second
	if wait == 0 {
		wait = defaultHealthTimeout * time.Second
	}
	deadline := time.Now().Add(wait)
	var last string
	for ok := 0; ; {
		ins, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return err
		}
		if st := ins.Container.State; st != nil {
			if st.Restarting || ins.Container.RestartCount > 0 {
				return fmt.Errorf("the container keeps restarting, last exit code %d", st.ExitCode)
			}
			if !st.Running {
				return fmt.Errorf("the container exited with code %d", st.ExitCode)
			}
		}
		passed := false
		if path == "" {
			if err := probeTCP(ctx, addr); err != nil {
				last = err.Error()
			} else {
				passed, last = true, "accepts connections"
			}
		} else if status, good, err := probeHTTP(ctx, hc, "http://"+addr+path); err != nil {
			last = err.Error()
		} else {
			passed, last = good, status
		}
		if passed {
			ok++
		} else {
			ok = 0
		}
		if ok >= 2 {
			d.logf("healthy: %s", last)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the health check did not pass within %s: %s", wait, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.s.healthPause):
		}
	}
}

func (d *deployRun) containerLogs(ctx context.Context, cli *client.Client, id string) {
	rc, err := cli.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: "30"})
	if err != nil {
		return
	}
	defer func() { _ = rc.Close() }()
	d.logf("Last container output:")
	w := &lineWriter{w: d.run, mask: d.mask}
	_, _ = stdcopy.StdCopy(w, w, rc)
	w.Flush()
}

func (s *Service) freePort(ctx context.Context) (int, error) {
	used := map[int]bool{}
	mark := func(addr string) {
		if _, p, err := net.SplitHostPort(addr); err == nil {
			n, _ := strconv.Atoi(p)
			used[n] = true
		}
	}
	rows, err := s.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return 0, err
	}
	for _, a := range rows {
		rels, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: a.ID, Limit: 50})
		if err != nil {
			return 0, err
		}
		for _, r := range rels {
			mark(r.Address)
		}
		if a.CurrentRelease != "" {
			if r, err := s.deps.Store.Q.GetAppRelease(ctx, a.CurrentRelease); err == nil {
				mark(r.Address)
				if strings.HasPrefix(r.Path, filepath.Join(s.deps.Data, "apps")+string(os.PathSeparator)) {
					if m, _, err := readComposeMeta(r.Path); err == nil {
						for _, p := range m.Ports {
							used[p] = true
						}
					}
				}
			}
		}
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	span := portMax - portMin + 1
	start := int(binary.BigEndian.Uint32(b[:]) % uint32(span))
	s.ports.mu.Lock()
	defer s.ports.mu.Unlock()
	for i := range span {
		p := portMin + (start+i)%span
		if used[p] || s.ports.taken[p] {
			continue
		}
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err != nil {
			continue
		}
		_ = ln.Close()
		s.ports.taken[p] = true
		return p, nil
	}
	return 0, errors.New("no free port in 20000-29999")
}

type portBook struct {
	mu    sync.Mutex
	taken map[int]bool
}

func newPortBook() *portBook { return &portBook{taken: map[int]bool{}} }

func (s *Service) releasePort(p int) {
	s.ports.mu.Lock()
	defer s.ports.mu.Unlock()
	delete(s.ports.taken, p)
}

func (d *deployRun) prune(ctx context.Context) {
	s := d.s
	rels, err := s.deps.Store.Q.ListAppReleases(ctx, db.ListAppReleasesParams{AppID: d.app.ID, Limit: 1000})
	if err != nil {
		return
	}
	keep := d.spec.Run.Keep
	kept := 0
	inUse := map[string]bool{}
	for _, r := range rels {
		if r.ID == d.app.CurrentRelease {
			inUse[r.Image+r.Path] = true
			kept++
		}
	}
	for _, r := range rels {
		if r.Status != "succeeded" && (r.ID != d.rel.ID || !d.live) || r.Pruned != 0 {
			continue
		}
		artifact := r.Image + r.Path
		if artifact == "" {
			continue
		}
		if inUse[artifact] {
			continue
		}
		if kept < keep {
			inUse[artifact] = true
			kept++
		}
	}
	var cli *client.Client
	if !d.spec.Static() {
		if rt, err := s.runtimeOf(ctx, d.spec.Run.Runtime); err == nil {
			cli, _ = engine.APIOf(rt)
		}
	}
	var composeKept map[string]bool
	if d.spec.Compose() {
		composeKept = composeKeep(inUse)
	}
	for _, r := range rels {
		if r.Pruned != 0 || r.ID == d.rel.ID || r.Status == "queued" || r.Status == "building" || r.Status == "deploying" {
			continue
		}
		artifact := r.Image + r.Path
		if artifact != "" && inUse[artifact] {
			continue
		}
		if d.spec.Compose() {
			if r.Path != "" {
				s.pruneCompose(ctx, cli, r, composeKept, d.logf)
			}
			_ = s.deps.Store.Q.PruneAppRelease(ctx, r.ID)
			continue
		}
		if r.Path != "" && strings.HasPrefix(r.Path, filepath.Join(s.deps.SitesRoot, d.app.Name, "releases")+string(os.PathSeparator)) {
			if err := os.RemoveAll(r.Path); err != nil {
				d.logf("warning: could not remove %s: %v", r.Path, err)
			}
		}
		if r.Image != "" && cli != nil && r.SourceRelease == "" {
			removeImage(ctx, cli, r.Image, d.logf)
		}
		store.LogErr("mark release "+r.ID+" pruned", s.deps.Store.Q.PruneAppRelease(ctx, r.ID))
	}
}

func removeImage(ctx context.Context, cli *client.Client, img string, logf func(string, ...any)) bool {
	ictx, cancel := engine.Detached(ctx)
	defer cancel()
	_, err := cli.ImageRemove(ictx, img, client.ImageRemoveOptions{PruneChildren: true})
	if err != nil && !cerrdefs.IsNotFound(err) && !cerrdefs.IsConflict(err) {
		logf("warning: could not remove image %s: %v", img, err)
	}
	return err == nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	if sha == "" {
		return "unknown"
	}
	return sha
}

func loadedImage(ctx context.Context, cli *client.Client, name string) (string, error) {
	var last error
	for _, c := range []string{name, "docker.io/" + name} {
		if _, err := cli.ImageInspect(ctx, c); err == nil {
			return c, nil
		} else {
			last = err
		}
	}
	return "", fmt.Errorf("image %s was not loaded: %w", name, last)
}

func mkdirReadable(base, dir string) error {
	const mode os.FileMode = 0o755
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	for d := dir; under(base, d); d = filepath.Dir(d) {
		if err := os.Chmod(d, mode); err != nil {
			return err
		}
	}
	return nil
}

func readableTree(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return fs.WalkDir(root.FS(), ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		mode := info.Mode().Perm() | 0o644
		if e.IsDir() || info.Mode().Perm()&0o100 != 0 {
			mode |= 0o111
		}
		if mode == info.Mode().Perm() {
			return nil
		}
		return root.Chmod(path, mode)
	})
}

func uncovered(declared map[string]struct{}, volumes []AppVolume) []string {
	var out []string
	for p := range declared {
		if !slices.ContainsFunc(volumes, func(v AppVolume) bool { return path.Clean(p) == v.Path }) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (d *deployRun) ensureVolumes(ctx context.Context, cli *client.Client) error {
	for _, v := range d.spec.Run.Volumes {
		name := VolumeName(d.app.Name, v.Name)
		res, err := cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
		switch {
		case err == nil:
			owner := res.Volume.Labels[LabelApp]
			if owner == "" || owner == d.app.ID {
				continue
			}
			_, err := d.s.deps.Store.Q.GetApp(ctx, owner)
			if err == nil {
				return fmt.Errorf("volume %s belongs to another app", name)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("owner of volume %s: %w", name, err)
			}
			d.logf("Volume %s is left from a deleted app with the same name; its data is reused", name)
		case cerrdefs.IsNotFound(err):
			if _, err := cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: map[string]string{LabelApp: d.app.ID, LabelAppName: d.app.Name, LabelVolume: v.Name}}); err != nil {
				return fmt.Errorf("create volume %s: %w", name, err)
			}
			d.logf("Created volume %s", name)
		default:
			return fmt.Errorf("volume %s: %w", name, err)
		}
	}
	return nil
}
