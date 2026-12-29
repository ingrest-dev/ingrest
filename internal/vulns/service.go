package vulns

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	scanEvery = time.Hour
	taskKey   = "vulns.scan"
)

type Deps struct {
	Store           *store.Store
	Runner          *jobs.Runner
	Docker          func(ctx context.Context) (engine.Runtime, error)
	Data            string
	Containers      func(ctx context.Context) ([]containers.ContainerSummary, error)
	RootFS          func(ctx context.Context, id string) (string, error)
	Host            HostProbe
	ExportFS        func(ctx context.Context, id string, w io.Writer) error
	SaveImage       func(ctx context.Context, runtime, image string, w io.Writer) error
	Images          func(ctx context.Context) ([]containers.ImageItem, error)
	Sites           func(ctx context.Context) ([]sites.Site, error)
	HTTP            *http.Client
	KEVURL          string
	EPSSURL         string
	OSVURL          string
	RegistryURL     func(host string) string
	RegistryAuth    func(ctx context.Context, host string) (user, pass string, ok bool)
	Reschedule      func(key string)
	SetMaintenance  func(ctx context.Context, siteID string, on bool, actor string) (bool, error)
	ContainerAction func(ctx context.Context, runtime, name, action string) error
	DropImage       func(ctx context.Context, ref string) (bool, error)
	AI              *ai.Service
	OnChange        func(op, target string)
	Now             func() time.Time
}

type Service struct {
	d         Deps
	runner    trivyRunner
	scanMu    sync.Mutex
	dbMu      sync.RWMutex
	stateMu   sync.Mutex
	checksMu  sync.Mutex
	srcMu     sync.Mutex
	mu        sync.Mutex
	running   bool
	jobID     string
	intel     *intel
	osvCache  map[string]osvCached
	respondMu sync.Mutex
	wake      chan struct{}
	every     time.Duration
	keepDB    bool

	maxFindings int
	started     time.Time
	dirty       atomic.Bool
}

func (s *Service) SetKeepDB(on bool) { s.keepDB = on }

func NewService(d Deps) *Service {
	if d.AI != nil {
		d.AI.RegisterTask(AITask, ai.KindChat, ai.KindDecision)
	}
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}
	if d.KEVURL == "" {
		d.KEVURL = upstream.KEV
	}
	if d.EPSSURL == "" {
		d.EPSSURL = upstream.EPSS
	}
	if d.OSVURL == "" {
		d.OSVURL = upstream.OSV
	}
	return &Service{d: d, runner: dockerRunner(d.Docker), intel: newIntel(filepath.Join(d.Data, "vulns", "intel")), osvCache: map[string]osvCached{}, wake: make(chan struct{}, 1), started: time.Now(), maxFindings: maxFindings}
}

func (s *Service) dir(parts ...string) string {
	return filepath.Join(append([]string{s.d.Data, "vulns"}, parts...)...)
}

func (s *Service) changed(op, target string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op, target)
	}
}

func (s *Service) Task() systasks.Task {
	return systasks.Task{Key: taskKey, Every: scanEvery, Interval: s.interval, First: 5 * time.Minute, Pausable: true, Run: func(ctx context.Context, _ bool) error {
		err := s.Scan(ctx, false, func(string, ...any) {})
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrNoEngine) || errors.Is(err, ErrDisabled) {
			return nil
		}
		return err
	}}
}

func (s *Service) Register(r *jobs.Runner) {
	r.Register(jobs.Kind{Name: JobScan, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		s.mu.Lock()
		s.jobID = run.ID()
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.jobID = ""
			s.mu.Unlock()
		}()
		return nil, s.Scan(ctx, true, run.Logf)
	}})
}

func (s *Service) StartScan(ctx context.Context, actor string) (string, error) {
	src, err := s.Sources(ctx)
	if err != nil {
		return "", err
	}
	if src.Engine == "" {
		return "", ErrNoEngine
	}
	if src.Disabled {
		return "", ErrDisabled
	}
	s.mu.Lock()
	busy := s.running || s.jobID != ""
	s.mu.Unlock()
	if busy {
		return "", ErrBusy
	}
	j, err := s.d.Runner.Submit(ctx, jobs.Spec{Kind: JobScan, NodeID: store.LocalNode, Target: "trivy", LockKey: lockKey, Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) state(ctx context.Context) (scanState, error) {
	var st scanState
	_, err := store.LoadJSON(ctx, s.d.Store.Q, stateKey, &st)
	if errors.Is(err, store.ErrDamaged) {
		slog.Warn("vulnerability scan state is damaged, starting over", "err", err)
		return scanState{}, nil
	}
	return st, err
}

func (s *Service) editState(ctx context.Context, edit func(*scanState)) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	edit(&st)
	return store.SaveJSON(ctx, s.d.Store.Q, stateKey, st)
}

func (s *Service) Scan(ctx context.Context, full bool, logf func(string, ...any)) error {
	if !s.scanMu.TryLock() {
		return ErrBusy
	}
	defer s.unlockScan(ctx)
	start := s.d.Now()
	src, err := s.Sources(ctx)
	if err != nil {
		return err
	}
	if src.Engine == "" {
		return ErrNoEngine
	}
	if src.Disabled {
		return ErrDisabled
	}
	s.mu.Lock()
	s.running = true
	s.mu.Unlock()
	s.changed("scanVulns", "")
	st, err := s.state(context.WithoutCancel(ctx))
	var run scanRun
	if err == nil {
		run, err = s.scan(ctx, st, src, full, logf)
	}
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	if serr := s.editState(context.WithoutCancel(ctx), func(st *scanState) { s.scanDone(st, start, run, err) }); serr != nil {
		logf("Saving the scan state failed: %v", serr)
		if err == nil {
			err = serr
		}
	}
	s.changed("scanVulns", "")
	if err == nil {
		s.kick()
	}
	return err
}

func (s *Service) scanDone(st *scanState, start time.Time, run scanRun, err error) {
	if err != nil {
		st.LastError = err.Error()
	} else {
		at := s.d.Now()
		st.LastScan, st.LastError, st.Duration = &at, "", at.Sub(start).Seconds()
		if run.full {
			st.LastFull = &at
			if st.StaleSince != nil && !start.Before(*st.StaleSince) {
				st.StaleSince = nil
			}
		}
		if run.evaluated {
			st.DBUpdatedAt = run.db
		}
	}
	if run.digest != "" {
		st.DBDigest = run.digest
	}
	if run.dbCheck.At != nil {
		st.DBCheck = run.dbCheck
	}
	if run.osvCheck.At != nil {
		st.OSVCheck = run.osvCheck
	}
}

type scanRun struct {
	full      bool
	evaluated bool
	db        time.Time
	digest    string
	dbCheck   VulnSourceCheck
	osvCheck  VulnSourceCheck
}

func (s *Service) scan(ctx context.Context, st scanState, src VulnSources, full bool, logf func(string, ...any)) (scanRun, error) {
	var run scanRun
	t, err := s.trivy(src.Engine == EngineOSV)
	if err != nil {
		return run, err
	}
	if err := s.reconcile(ctx); err != nil {
		return run, err
	}
	var meta dbMeta
	if !t.listOnly {
		var digest string
		var check VulnSourceCheck
		meta, digest, check = s.refreshDB(ctx, t, st, src.DBRepositories, logf)
		run.dbCheck = check
		if meta.UpdatedAt.IsZero() {
			return run, errors.New("the vulnerability database is not available")
		}
		run.db, run.digest = meta.UpdatedAt, digest
	}
	run.full = full || st.LastFull == nil || st.StaleSince != nil || s.d.Now().Sub(*st.LastFull) > time.Duration(src.FullHours)*time.Hour
	dbChanged := !t.listOnly && !meta.UpdatedAt.Equal(st.DBUpdatedAt)
	if src.KEV {
		if err := s.refreshKEV(ctx, time.Duration(src.CheckMinutes)*time.Minute, logf); err != nil {
			logf("KEV update failed: %v", err)
		}
	}
	imgSet, err := s.ImageSettings(ctx)
	if err != nil {
		return run, err
	}
	targets, err := s.inventory(ctx, imgSet.ScanUnused)
	if err != nil {
		return run, err
	}
	known := map[string]db.VulnTarget{}
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return run, err
	}
	for _, r := range rows {
		known[r.Key] = r
	}
	switch {
	case run.full:
		logf("Scanning %d targets", len(targets))
	case dbChanged:
		logf("The vulnerability database changed, re-checking %d targets", len(targets))
	default:
		logf("Checking %d targets for changes", len(targets))
	}
	seen := map[string]bool{}
	var failed, limited, scanned, rechecked int
	for _, tg := range targets {
		if ctx.Err() != nil {
			return run, ctx.Err()
		}
		seen[tg.key] = true
		row, ok := known[tg.key]
		same := ok && (row.Error == "" || partial(row)) && row.Fingerprint != "" && row.Fingerprint == fingerprint(tg, rowInputs(row))
		if same && (!run.full || tg.kind == KindImage) {
			if !dbChanged {
				if err := s.touchTarget(ctx, row.ID, tg); err != nil {
					return run, err
				}
				continue
			}
			if _, err := os.Stat(s.reportPath(row.ID)); err == nil && tg.kind != KindHost {
				rechecked++
				if err := s.recheckTarget(ctx, t, tg, row.ID); err != nil {
					failed++
					if overLimit(err) {
						limited++
					}
					logf("%s: %v", tg.name, err)
				}
				continue
			}
		}
		scanned++
		if ok && !run.full && stillOverLimit(row, tg) {
			if tg.kind != KindImage {
				failed++
				limited++
			}
			logf("%s: %s", tg.name, row.Error)
			continue
		}
		n, err := s.scanTarget(ctx, t, tg)
		if err != nil {
			if tg.kind != KindImage {
				failed++
				if overLimit(err) {
					limited++
				}
			}
			logf("%s: %v", tg.name, err)
			continue
		}
		logf("%s: %d packages", tg.name, n)
	}
	if !run.full {
		logf("Scanned %d changed targets, re-checked %d", scanned, rechecked)
	}
	if err := s.markGone(ctx, seen); err != nil {
		return run, err
	}
	run.osvCheck = s.runOSV(ctx, src, targets, seen, logf)
	if err := s.applyIgnores(ctx); err != nil {
		return run, err
	}
	if err := s.prune(ctx); err != nil {
		return run, err
	}
	if src.EPSS {
		if err := s.refreshEPSS(ctx, logf); err != nil {
			logf("EPSS update failed: %v", err)
		}
	}
	if err := s.intel.load(); err != nil {
		logf("Loading threat intelligence failed: %v", err)
	}
	run.evaluated = failed == limited
	if failed > limited && failed == scanned+rechecked {
		return run, errors.New("every target failed to scan")
	}
	if t.listOnly && run.osvCheck.Error != "" {
		return run, fmt.Errorf("OSV check failed: %s", run.osvCheck.Error)
	}
	return run, nil
}

var limitErrors = []error{errTooLarge, errScanMemory, errReportSize}

func overLimit(err error) bool {
	return slices.ContainsFunc(limitErrors, func(limit error) bool { return errors.Is(err, limit) })
}

func stillOverLimit(row db.VulnTarget, tg target) bool {
	return tg.iid != "" && slices.ContainsFunc(limitErrors, func(limit error) bool { return strings.Contains(row.Error, limit.Error()) }) && row.ImageID == tg.iid && row.ScannedAt.Valid && !tg.started.After(row.ScannedAt.Time)
}

func (s *Service) trivy(listOnly bool) (*trivy, error) {
	t := &trivy{exec: s.runner, cache: s.dir("cache"), work: s.dir("work"), listOnly: listOnly}
	for _, d := range []string{t.work, t.cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func (s *Service) VerifyTrivy(ctx context.Context, image string, logf func(string, ...any)) error {
	t, err := s.trivy(false)
	if err != nil {
		return err
	}
	check := func(ctx context.Context, args []string) (string, error) {
		c := t.call(args)
		c.Name, c.Image = "ingrest-trivy-check", image
		code, out, err := t.exec(ctx, c)
		if err != nil || code == 0 {
			return "", components.RejectMissing(err)
		}
		msg := strings.TrimSpace(string(out))
		if code >= 128 {
			return msg, fmt.Errorf("trivy %s was killed (exit %d): %s", args[0], code, textx.Clip(lastLine(msg), 500))
		}
		if last := lastLine(msg); last != "" {
			return msg, components.Reject(fmt.Errorf("trivy %s exited with %d: %s", args[0], code, textx.Clip(last, 500)))
		}
		return msg, components.Reject(fmt.Errorf("trivy %s exited with %d", args[0], code))
	}
	if _, err := check(ctx, []string{"--version"}); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(t.cache, "db", "metadata.json")); err != nil {
		return nil
	}
	for !s.scanMu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	defer s.unlockScan(ctx)
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if _, err := os.Stat(filepath.Join(t.cache, "db", "metadata.json")); err != nil {
		return nil
	}
	logf("Scanning the new Trivy image with the current vulnerability database")
	args := append([]string{"rootfs", "--scanners", "vuln", "--format", "json", "--skip-dirs", t.cache + "," + t.work + ",/proc,/sys"}, offline...)
	sctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	out, err := check(sctx, append(args, "/"))
	switch {
	case err == nil || !components.IsRejected(err):
		return err
	case strings.Contains(strings.ToLower(out), "db schema"):
		logf("The new Trivy needs a newer vulnerability database format: the next scan downloads it")
		return nil
	case !strings.Contains(out, "panic:"):
		return errors.Unwrap(err)
	}
	return err
}

func lastLine(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

func (s *Service) InUse(ctx context.Context) bool {
	src, err := s.Sources(ctx)
	return err == nil && src.active()
}

func (s *Service) unlockScan(ctx context.Context) {
	s.scanMu.Unlock()
	if err := s.settle(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("vulnerability sources", "err", err)
	}
}

func (s *Service) settle(ctx context.Context) error {
	for s.dirty.Load() && s.scanMu.TryLock() {
		s.dirty.Store(false)
		err := s.reconcile(ctx)
		s.scanMu.Unlock()
		if err != nil {
			s.dirty.Store(true)
			return err
		}
	}
	return nil
}

func (s *Service) reconcile(ctx context.Context) error {
	src, err := s.Sources(ctx)
	if err != nil {
		return err
	}
	if src.Engine != EngineTrivy {
		if err := s.dropTrivy(ctx); err != nil {
			return err
		}
	}
	if err := s.dropOSV(ctx, src); err != nil {
		return err
	}
	if !src.Host {
		if err := s.dropHost(ctx); err != nil {
			return err
		}
	}
	if err := s.intel.drop(!src.KEV, !src.EPSS); err != nil {
		return err
	}
	s.kick()
	return nil
}

func (s *Service) dropHost(ctx context.Context) error {
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: hostKey})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.d.Store.Q.DeleteVulnTarget(ctx, row.ID); err != nil {
		return err
	}
	if err := os.Remove(s.reportPath(row.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Service) dropTrivy(ctx context.Context) error {
	if err := s.dropFindings(ctx, func(r db.VulnFinding) bool { return r.Source == SourceTrivy }); err != nil {
		return err
	}
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	return os.RemoveAll(s.dir("cache", "db"))
}

func (s *Service) refreshDB(ctx context.Context, t *trivy, st scanState, repos []string, logf func(string, ...any)) (dbMeta, string, VulnSourceCheck) {
	now := s.d.Now()
	check := VulnSourceCheck{At: &now}
	meta, err := t.dbMeta()
	missing := err != nil
	if s.keepDB && !missing {
		return meta, "", check
	}
	if cur, err := s.state(ctx); err == nil && cur.DBDigest != "" {
		st.DBDigest = cur.DBDigest
	}
	repo, d, authed, derr := s.dbDigest(ctx, repos)
	digest := repo + "@" + d
	if derr != nil {
		check.Error = textx.Clip(derr.Error(), 500)
	} else {
		check.Info = repo
	}
	switch {
	case missing:
		if err := hostres.CheckFree(s.dir("cache"), "vulnerability database", dbSize); err != nil {
			logf("%v", err)
			check.Error = err.Error()
			return meta, "", check
		}
		logf("Downloading the vulnerability database")
	case derr == nil && digest != st.DBDigest:
		logf("A new vulnerability database is published in %s", repo)
	case derr != nil && now.Sub(meta.DownloadedAt) > dbRefresh:
		logf("Checking the vulnerability database for updates failed: %v", derr)
	default:
		return meta, "", check
	}
	order, logins := s.dbSources(ctx, repos, repo, authed, derr)
	s.dbMu.Lock()
	if _, merr := t.dbMeta(); missing && merr == nil {
		s.dbMu.Unlock()
		meta, _ = t.dbMeta()
		return meta, "", check
	}
	err = t.updateDB(ctx, !missing && derr == nil, order, logins)
	s.dbMu.Unlock()
	if err != nil {
		logf("Database update failed: %v", err)
		check.Error = textx.Clip("download: "+err.Error(), 500)
		meta, _ = t.dbMeta()
		return meta, "", check
	}
	meta, _ = t.dbMeta()
	if derr != nil {
		return meta, "", check
	}
	return meta, digest, check
}

func (s *Service) dbSources(ctx context.Context, repos []string, repo string, authed bool, derr error) ([]string, []registryLogin) {
	if derr != nil {
		return repos, s.logins(ctx, repos)
	}
	order := append([]string{repo}, slices.DeleteFunc(slices.Clone(repos), func(r string) bool { return r == repo })...)
	if authed {
		return order, s.logins(ctx, []string{repo})
	}
	return order, nil
}

func (s *Service) logins(ctx context.Context, repos []string) []registryLogin {
	if s.d.RegistryAuth == nil {
		return nil
	}
	var out []registryLogin
	for _, r := range repos {
		p, ok := parseRepo(r)
		if !ok || slices.ContainsFunc(out, func(l registryLogin) bool { return l.host == p.host }) {
			continue
		}
		if user, pass, ok := s.d.RegistryAuth(ctx, p.host); ok {
			out = append(out, registryLogin{host: p.host, user: user, pass: pass})
		}
	}
	return out
}

func (s *Service) runOSV(ctx context.Context, src VulnSources, targets []target, seen map[string]bool, logf func(string, ...any)) VulnSourceCheck {
	now := s.d.Now()
	check := VulnSourceCheck{At: &now}
	if err := s.dropOSV(ctx, src); err != nil {
		check.Error = textx.Clip(err.Error(), 500)
		return check
	}
	if !src.OSV {
		return VulnSourceCheck{}
	}
	queue, err := s.osvQueue(ctx, targets, seen, src.OSVExclude)
	if err != nil {
		check.Error = textx.Clip(err.Error(), 500)
		return check
	}
	n := 0
	for _, q := range queue {
		n += len(q.pkgs)
	}
	check.Info = strconv.Itoa(n)
	if err := s.checkOSV(ctx, queue, logf); err != nil {
		logf("OSV check failed: %v", err)
		check.Error = textx.Clip(err.Error(), 500)
	}
	return check
}

func (s *Service) dropOSV(ctx context.Context, src VulnSources) error {
	if src.OSV && len(src.OSVExclude) == 0 {
		return nil
	}
	return s.dropFindings(ctx, func(r db.VulnFinding) bool {
		return r.Source == SourceOSV && (!src.OSV || osvExcluded(r.Pkg, src.OSVExclude))
	})
}

const findingBatch = 500

func (s *Service) dropFindings(ctx context.Context, drop func(db.VulnFinding) bool) error {
	rows, err := s.d.Store.Q.ListVulnFindings(ctx, db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: []string{StatusOpen, StatusIgnored, StatusFixed}})
	if err != nil {
		return err
	}
	var ids []string
	for _, r := range rows {
		if drop(r) {
			ids = append(ids, r.ID)
		}
	}
	return s.deleteFindings(ctx, ids)
}

func (s *Service) deleteFindings(ctx context.Context, ids []string) error {
	return s.d.Store.Tx(ctx, func(q *db.Queries) error {
		for part := range slices.Chunk(ids, findingBatch) {
			if err := q.DeleteVulnFindings(ctx, db.DeleteVulnFindingsParams{NodeID: store.LocalNode, Ids: part}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) osvQueue(ctx context.Context, targets []target, seen map[string]bool, exclude []string) ([]osvTarget, error) {
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, r := range rows {
		if r.Gone == 0 {
			ids[r.Key] = r.ID
		}
	}
	var queue []osvTarget
	for _, tg := range targets {
		id, ok := ids[tg.key]
		if !ok || !seen[tg.key] {
			continue
		}
		rep, err := s.storedReport(id)
		if err != nil {
			continue
		}
		q := osvPackages(tg, rep)
		q.pkgs = slices.DeleteFunc(q.pkgs, func(p osvPkg) bool { return osvExcluded(p.name, exclude) })
		if len(q.pkgs) > 0 {
			queue = append(queue, q)
		}
	}
	return queue, nil
}

func (s *Service) markGone(ctx context.Context, seen map[string]bool) error {
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	now := store.Now()
	for _, r := range rows {
		if seen[r.Key] || r.Gone == 1 {
			continue
		}
		err := s.d.Store.Tx(ctx, func(q *db.Queries) error {
			if err := q.SetVulnTargetGone(ctx, r.ID); err != nil {
				return err
			}
			return q.CloseVulnFindingsOfTarget(ctx, db.CloseVulnFindingsOfTargetParams{FixedAt: sql.NullTime{Time: now, Valid: true}, TargetID: r.ID})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) prune(ctx context.Context) error {
	cut := sql.NullTime{Time: store.Now().Add(-fixedKeep), Valid: true}
	if err := s.d.Store.Q.PruneVulnFindings(ctx, db.PruneVulnFindingsParams{NodeID: store.LocalNode, FixedAt: cut}); err != nil {
		return err
	}
	if err := s.d.Store.Q.PruneVulnTargets(ctx, store.LocalNode); err != nil {
		return err
	}
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, r := range rows {
		keep[r.ID] = true
	}
	return s.pruneReports(keep)
}

func (s *Service) Status(ctx context.Context) (*VulnStatus, error) {
	st, err := s.state(ctx)
	if err != nil {
		return nil, err
	}
	src, err := s.Sources(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	out := &VulnStatus{Engine: src.Engine, Disabled: src.Disabled, TrivyVersion: trivyVersion(), Running: s.running || s.jobID != "", JobID: s.jobID, LastScan: st.LastScan, LastError: st.LastError, Duration: st.Duration, Targets: []VulnTarget{}}
	s.mu.Unlock()
	t := &trivy{cache: s.dir("cache")}
	if m, err := t.dbMeta(); err == nil && !m.UpdatedAt.IsZero() {
		at := m.UpdatedAt.UTC()
		out.DBUpdatedAt = &at
	}
	out.IntelAt = s.intel.updatedAt()
	targets, err := s.targets(ctx)
	if err != nil {
		return nil, err
	}
	advs, err := s.Advisories(ctx, false)
	if err != nil {
		return nil, err
	}
	byTarget := map[string]*VulnCounts{}
	for i := range targets {
		byTarget[targets[i].ID] = &targets[i].Open
	}
	for _, a := range advs {
		out.Open.add(a.Severity)
		if a.Runtime {
			out.OpenRuntime.add(a.Severity)
		}
		if a.Intel.KEV {
			out.KEV++
		}
		counted := map[string]bool{}
		for _, f := range a.Affected {
			if c := byTarget[f.TargetID]; c != nil && !counted[f.TargetID] {
				counted[f.TargetID] = true
				c.add(a.Severity)
			}
		}
	}
	out.Targets = targets
	out.State, out.Note = src.coverage(st)
	return out, nil
}

func (s *Service) targets(ctx context.Context) ([]VulnTarget, error) {
	rows, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]VulnTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, targetFromRow(r))
	}
	return out, nil
}

func targetFromRow(r db.VulnTarget) VulnTarget {
	t := VulnTarget{ID: r.ID, Kind: r.Kind, Name: r.Name, Runtime: r.Runtime, Image: r.Image, Path: r.Path, OS: r.Os, Packages: r.Packages, Error: r.Error, Gone: r.Gone == 1, Exposed: r.Exposed == 1, Sites: []VulnSiteRef{}}
	_ = json.Unmarshal([]byte(r.Sites), &t.Sites)
	if t.Sites == nil {
		t.Sites = []VulnSiteRef{}
	}
	if t.Kind == KindHost {
		t.Kernel, t.Image = r.Image, ""
	}
	if r.ScannedAt.Valid {
		at := r.ScannedAt.Time.UTC()
		t.ScannedAt = &at
	}
	return t
}

func (s *Service) Advisories(ctx context.Context, all bool) ([]VulnAdvisory, error) {
	s.ensureIntel()
	statuses := []string{StatusOpen}
	if all {
		statuses = []string{StatusOpen, StatusFixed, StatusIgnored}
	}
	rows, err := s.d.Store.Q.ListVulnFindings(ctx, db.ListVulnFindingsParams{NodeID: store.LocalNode, Statuses: statuses})
	if err != nil {
		return nil, err
	}
	targets, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	tmap := map[string]VulnTarget{}
	for _, t := range targets {
		tmap[t.ID] = targetFromRow(t)
	}
	return s.group(rows, tmap), nil
}

func (s *Service) Advisory(ctx context.Context, id string) (*VulnAdvisory, error) {
	s.ensureIntel()
	rows, err := s.d.Store.Q.ListVulnFindingsByVuln(ctx, db.ListVulnFindingsByVulnParams{NodeID: store.LocalNode, VulnID: id})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	targets, err := s.d.Store.Q.ListVulnTargets(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	tmap := map[string]VulnTarget{}
	for _, t := range targets {
		tmap[t.ID] = targetFromRow(t)
	}
	list := s.group(rows, tmap)
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return &list[0], nil
}

func (s *Service) group(rows []db.VulnFinding, tmap map[string]VulnTarget) []VulnAdvisory {
	byID := map[string]*VulnAdvisory{}
	order := []string{}
	for _, r := range rows {
		t, ok := tmap[r.TargetID]
		if !ok {
			continue
		}
		a := byID[r.VulnID]
		if a == nil {
			a = &VulnAdvisory{
				ID: r.VulnID, Source: r.Source, Severity: r.Severity, CVSS: r.Cvss, CVSSVector: r.CvssVector, Title: r.Title, Description: r.Description,
				URL: webURL(r.Url), FirstSeen: r.FirstSeen.UTC(), Intel: s.intel.lookup(r.VulnID), Affected: []VulnAffected{},
			}
			if r.Published.Valid {
				p := r.Published.Time.UTC()
				a.Published = &p
			}
			byID[r.VulnID] = a
			order = append(order, r.VulnID)
		}
		if rank(r.Severity) < rank(a.Severity) {
			a.Severity = r.Severity
		}
		if r.Cvss > a.CVSS {
			a.CVSS, a.CVSSVector = r.Cvss, r.CvssVector
		}
		if r.FirstSeen.Before(a.FirstSeen) {
			a.FirstSeen = r.FirstSeen.UTC()
		}
		f := VulnAffected{
			FindingID: r.ID, TargetID: r.TargetID, TargetName: t.Name, TargetKind: t.Kind, Sites: t.Sites, Pkg: r.Pkg, Version: r.Version, PkgPath: r.PkgPath,
			Ecosystem: r.Ecosystem, Class: r.Class, Role: r.Role, Dev: r.Dev == 1, Direct: r.Direct == 1, FixedVersion: r.FixedVersion, Status: r.Status,
			FirstSeen: r.FirstSeen.UTC(), LastSeen: r.LastSeen.UTC(),
		}
		if f.Sites == nil {
			f.Sites = []VulnSiteRef{}
		}
		a.Affected = append(a.Affected, f)
	}
	out := make([]VulnAdvisory, 0, len(order))
	for _, id := range order {
		a := byID[id]
		a.setFlags()
		slices.SortFunc(a.Affected, func(x, y VulnAffected) int { return strings.Compare(x.TargetName+x.Pkg, y.TargetName+y.Pkg) })
		out = append(out, *a)
	}
	sortAdvisories(out)
	return out
}

func sortAdvisories(list []VulnAdvisory) {
	slices.SortStableFunc(list, func(x, y VulnAdvisory) int {
		return cmp.Or(cmp.Compare(x.tier(), y.tier()), compareRisk(x.risk(), y.risk()))
	})
}

func (a VulnAdvisory) tier() int {
	switch {
	case !slices.ContainsFunc(a.Affected, func(r VulnAffected) bool { return r.Status == StatusOpen }):
		return 5
	case a.Intel.KEV:
		return 0
	case a.Fixable && a.Runtime:
		return 1
	case a.Fixable:
		return 2
	case a.Runtime:
		return 3
	}
	return 4
}

func rank(sev string) int {
	if i := slices.Index(severities, sev); i >= 0 {
		return i
	}
	return len(severities)
}

type risk struct {
	sev  string
	kev  bool
	epss float64
	id   string
}

func (a VulnAdvisory) risk() risk {
	return risk{sev: a.Severity, kev: a.Intel.KEV, epss: a.Intel.EPSS, id: a.ID}
}

func compareRisk(a, b risk) int {
	if d := rank(a.sev) - rank(b.sev); d != 0 {
		return d
	}
	if a.kev != b.kev {
		if a.kev {
			return -1
		}
		return 1
	}
	if d := cmp.Compare(b.epss, a.epss); d != 0 {
		return d
	}
	return strings.Compare(b.id, a.id)
}
