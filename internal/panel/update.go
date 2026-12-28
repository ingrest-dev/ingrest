package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	JobUpdate      = "panel.update"
	updateKey      = "panel.update"
	UpdateTaskKey  = "panel.updates"
	updateStateKey = "panel.update.state"
	maxBinary      = 512 << 20
	PreviousDir    = "previous"
	skipFile       = "skip"
	failedFile     = "failed"
	retryFailed    = 24 * time.Hour
)

var (
	ErrNotConfigured = errors.New("updates are not configured: this build has no update key")
	ErrUpToDate      = errors.New("the panel is up to date")
	ErrNoPrevious    = errors.New("there is no previous version to roll back to")
	ErrUpdating      = errors.New("a panel update is running; wait for it to finish")
	ErrRestoring     = errors.New("a panel restore from a backup is not finished yet; update once the restored panel runs")
	errBadRelease    = errors.New("the release is broken")
	ErrKeepDBNewer   = errors.New("the current database has migrations the previous release does not know; roll back without --keep-db")
	ErrDBChoice      = errors.New("choose --keep-db or --snapshot, not both")
	ErrSchemaNewer   = errors.New("the database has migrations the release does not know")

	channels = []string{"stable", "beta"}
	autos    = []string{"off", "security", "window"}
)

type ReleaseNote struct {
	Kind string `json:"kind" enum:"new,fix,sec"`
	Text string `json:"text"`
}

type ReleaseAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Release struct {
	Version         string                  `json:"version"`
	Channel         string                  `json:"channel"`
	PublishedAt     time.Time               `json:"published_at"`
	Security        bool                    `json:"security,omitempty" doc:"Contains security fixes"`
	Notes           []ReleaseNote           `json:"notes,omitempty"`
	Assets          map[string]ReleaseAsset `json:"assets,omitempty" doc:"Binaries by platform: linux_amd64, linux_arm64"`
	Schema          int64                   `json:"schema,omitempty" doc:"Newest database migration the release knows; a database at a later migration refuses the release"`
	SecurityVersion string                  `json:"security_version,omitempty" doc:"Newest release of the channel with security fixes; a panel older than it takes this release as a security update"`
}

func (r *Release) SecurityFor(current string) bool {
	return r.Security || r.SecurityVersion != "" && relchan.Newer(r.SecurityVersion, current)
}

type UpdateSettings struct {
	Channel string `json:"channel" enum:"stable,beta"`
	Auto    string `json:"auto" enum:"off,security,window" doc:"off only checks; security installs security releases at once; window installs any release between 04:00 and 05:00 server time"`
}

type updateState struct {
	CheckedAt *time.Time           `json:"checked_at,omitempty"`
	Latest    *Release             `json:"latest,omitempty"`
	Error     string               `json:"error,omitempty"`
	Floors    map[string]time.Time `json:"floors,omitempty" doc:"Publication time of the newest accepted manifest per channel"`
}

type updateParams struct {
	Version string `json:"version,omitempty"`
}

func (st *updateState) accept(channel string, r *Release) error {
	if floor, ok := st.Floors[channel]; ok && r.PublishedAt.Before(floor) {
		return fmt.Errorf("release manifest %s was published at %s, before the accepted one of %s", r.Version,
			r.PublishedAt.UTC().Format(time.RFC3339), floor.UTC().Format(time.RFC3339))
	}
	if st.Floors == nil {
		st.Floors = map[string]time.Time{}
	}
	st.Floors[channel], st.Latest = r.PublishedAt.UTC(), r
	return nil
}

type PreviousRelease struct {
	Version    string    `json:"version"`
	ReplacedAt time.Time `json:"replaced_at"`
	Database   bool      `json:"database" doc:"A database snapshot was taken before the update"`
	Schema     int64     `json:"schema,omitempty" doc:"Migration version of the database snapshot"`
	Binary     string    `json:"binary,omitempty" doc:"Path of the binary the update replaced"`
	Installed  string    `json:"installed,omitempty" doc:"Version the update installed"`
	Confirmed  bool      `json:"confirmed,omitempty" doc:"The installed version started cleanly, so the rollback guard stood down"`
	Actor      string    `json:"actor,omitempty" doc:"Who started the update"`
	JobID      string    `json:"job_id,omitempty" doc:"Job that installed the update"`
}

type PanelUpdate struct {
	UpdateSettings
	Current    string           `json:"current"`
	StartedAt  time.Time        `json:"started_at,omitzero" doc:"When the running panel process started; changes with every restart"`
	Configured bool             `json:"configured" doc:"The build has an update key, so releases can be verified"`
	CheckedAt  *time.Time       `json:"checked_at,omitempty"`
	Latest     *Release         `json:"latest,omitempty"`
	Available  bool             `json:"available"`
	Error      string           `json:"error,omitempty"`
	Previous   *PreviousRelease `json:"previous,omitempty"`
	Platform   string           `json:"platform"`
	HeldBy     *PanelUpdateHold `json:"held_by,omitempty" doc:"A controller of this server runs an older version than the latest release: automatic updates wait until it is updated. A manual update still installs"`
}

type PanelUpdateHold struct {
	Controller string `json:"controller"`
	Version    string `json:"version,omitempty" doc:"Empty for releases that do not report their version"`
}

func Platform() string { return runtime.GOOS + "_" + runtime.GOARCH }

func (s *Service) updatesDir() string { return filepath.Join(s.d.Config.Paths.Data, "updates") }

func PreviousPath(data string) string { return filepath.Join(data, "updates", PreviousDir) }

func (s *Service) publicKey() (*minisign.PublicKey, error) {
	key := s.d.Config.Update.PublicKey
	if key == "" {
		key = version.UpdateKey
	}
	if key == "" {
		return nil, ErrNotConfigured
	}
	return minisign.ParsePublicKey(key)
}

func (s *Service) updateURL() string {
	if u := s.d.Config.Update.URL; u != "" {
		return strings.TrimRight(u, "/")
	}
	return version.UpdateURL
}

func (s *Service) Channel() (string, *minisign.PublicKey, error) {
	pk, err := s.publicKey()
	return s.updateURL(), pk, err
}

func (s *Service) UpdateHost() string {
	u, err := url.Parse(s.updateURL())
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (s *Service) loadJSON(ctx context.Context, key string, v any) error {
	_, err := store.LoadJSON(ctx, s.d.Store.Q, key, v)
	return err
}

func (s *Service) saveJSON(ctx context.Context, key string, v any) error {
	return store.SaveJSON(ctx, s.d.Store.Q, key, v)
}

func (s *Service) UpdateSettings(ctx context.Context) (UpdateSettings, error) {
	us := UpdateSettings{Channel: "stable", Auto: "off"}
	if err := s.loadJSON(ctx, updateKey, &us); err != nil {
		return us, err
	}
	return us, nil
}

func (s *Service) SaveUpdateSettings(ctx context.Context, in UpdateSettings) error {
	if !slices.Contains(channels, in.Channel) {
		return invalid("channel", "must be stable or beta")
	}
	if !slices.Contains(autos, in.Auto) {
		return invalid("auto", "must be off, security or window")
	}
	prev, err := s.UpdateSettings(ctx)
	if err != nil {
		return err
	}
	if err := s.saveJSON(ctx, updateKey, in); err != nil {
		return err
	}
	if prev.Channel != in.Channel {
		s.stateMu.Lock()
		defer s.stateMu.Unlock()
		var st updateState
		if err := s.loadJSON(ctx, updateStateKey, &st); err != nil {
			return err
		}
		return s.saveJSON(ctx, updateStateKey, updateState{Floors: st.Floors})
	}
	return nil
}

func (s *Service) previous() *PreviousRelease {
	raw, err := os.ReadFile(filepath.Join(PreviousPath(s.d.Config.Paths.Data), "release.json"))
	if err != nil {
		return nil
	}
	var p PreviousRelease
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	return &p
}

func (s *Service) UpdateStatus(ctx context.Context) (*PanelUpdate, error) {
	us, err := s.UpdateSettings(ctx)
	if err != nil {
		return nil, err
	}
	var st updateState
	if err := s.loadJSON(ctx, updateStateKey, &st); err != nil {
		return nil, err
	}
	_, keyErr := s.publicKey()
	out := &PanelUpdate{
		UpdateSettings: us, Current: version.Version, StartedAt: s.started, Configured: keyErr == nil, CheckedAt: st.CheckedAt, Latest: st.Latest,
		Error: st.Error, Previous: s.previous(), Platform: Platform(),
	}
	out.Available = st.Latest != nil && relchan.Newer(st.Latest.Version, version.Version) && st.Latest.Assets[Platform()].URL != ""
	if out.Available && s.d.ControllerHold != nil {
		hold, err := s.d.ControllerHold(ctx, st.Latest.Version)
		if err != nil {
			return nil, err
		}
		out.HeldBy = hold
	}
	return out, nil
}

func (s *Service) fetchRelease(ctx context.Context, channel string) (*Release, error) {
	pk, err := s.publicKey()
	if err != nil {
		return nil, err
	}
	base := s.updateURL()
	root, err := url.Parse(base + "/")
	if err != nil {
		return nil, err
	}
	manifest, err := relchan.Fetch(ctx, relchan.Client(), pk, base, channel+".json")
	if err != nil {
		return nil, fmt.Errorf("release manifest: %w", err)
	}
	var r Release
	if err := json.Unmarshal(manifest, &r); err != nil {
		return nil, fmt.Errorf("release manifest: %w", err)
	}
	if r.Channel != channel {
		return nil, fmt.Errorf("release manifest is for channel %q, not %q", r.Channel, channel)
	}
	if !relchan.Valid(r.Version) {
		return nil, fmt.Errorf("release manifest: invalid version %q", r.Version)
	}
	for name, a := range r.Assets {
		ref, err := url.Parse(a.URL)
		if err != nil {
			return nil, fmt.Errorf("release asset %s: %w", name, err)
		}
		a.URL = root.ResolveReference(ref).String()
		r.Assets[name] = a
	}
	return &r, nil
}

func (s *Service) CheckUpdate(ctx context.Context) (*PanelUpdate, error) {
	us, err := s.UpdateSettings(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.publicKey(); err != nil {
		return nil, err
	}
	r, err := s.fetchRelease(ctx, us.Channel)
	if _, err := s.recordCheck(ctx, us.Channel, r, err); err != nil && !errors.Is(err, errChannelChanged) {
		return nil, err
	}
	return s.UpdateStatus(ctx)
}

var errChannelChanged = errors.New("the update channel changed during the check; the next check decides again")

func (s *Service) recordCheck(ctx context.Context, channel string, r *Release, fetchErr error) (refused, err error) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if us, err := s.UpdateSettings(ctx); err != nil {
		return nil, err
	} else if us.Channel != channel {
		return nil, errChannelChanged
	}
	var st updateState
	if err := s.loadJSON(ctx, updateStateKey, &st); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	st.CheckedAt, st.Error = &now, ""
	if fetchErr != nil {
		st.Error = fetchErr.Error()
	} else if refused = st.accept(channel, r); refused != nil {
		st.Error = refused.Error()
	}
	return refused, s.saveJSON(ctx, updateStateKey, st)
}

func restoring(data string) bool {
	raw, err := os.ReadFile(filepath.Join(data, "restore", "swap.json"))
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	var j struct {
		State string    `json:"state"`
		At    time.Time `json:"at"`
	}
	if json.Unmarshal(raw, &j) != nil {
		return true
	}
	return j.State == "swapping" || j.State == "swapped" || j.State == "undoing" || j.State == "prepared" && time.Since(j.At) < 10*time.Minute
}

func (s *Service) SubmitUpdate(ctx context.Context, actor, want string) (string, error) {
	if restoring(s.d.Config.Paths.Data) {
		return "", ErrRestoring
	}
	if _, err := s.publicKey(); err != nil {
		return "", err
	}
	j, err := s.d.Jobs.Submit(ctx, jobs.Spec{Kind: JobUpdate, Target: "panel", LockKey: JobUpdate, Actor: actor, Params: updateParams{Version: want}})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}

func (s *Service) RegisterJobs(runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobUpdate, Protected: true, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		return nil, s.applyUpdate(ctx, run)
	}})
}

func copyFile(src, dst string, mode os.FileMode) error {
	tmp, err := stageCopy(src, dst, mode)
	if err != nil {
		return err
	}
	return commitCopy(tmp, dst)
}

func stageCopy(src, dst string, mode os.FileMode) (tmp string, err error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tmp = dst + ".new"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return "", err
	}
	return tmp, nil
}

func commitCopy(tmp, dst string) error {
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := syncDir(filepath.Dir(dst)); err != nil {
		slog.Warn("sync the directory after a rename", "path", dst, "err", err)
	}
	return nil
}

var syncDir = fsutil.SyncDir

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func executable() (string, error) {
	bin, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(bin)
}

func (s *Service) binary() (string, error) {
	if s.d.Binary != "" {
		return s.d.Binary, nil
	}
	return executable()
}

func (s *Service) applyUpdate(ctx context.Context, run *jobs.Run) (err error) {
	if v := s.installed.Load(); v != nil {
		return fmt.Errorf("ingrest %s is already installed; restart the panel before the next update", *v)
	}
	var params updateParams
	if err := run.Params(&params); err != nil {
		return err
	}
	if err := s.waitOthers(ctx, run); err != nil {
		return err
	}
	if restoring(s.d.Config.Paths.Data) {
		return ErrRestoring
	}
	r, err := s.approvedRelease(ctx, run, params.Version)
	if err != nil {
		return err
	}
	defer func() {
		if errors.Is(err, errBadRelease) || errors.Is(err, ErrSchemaNewer) {
			s.markFailed(r.Version)
		}
		if err != nil && ctx.Err() == nil {
			updlog.Record(ctx, s.d.History, updlog.UpdateEntry{Kind: updlog.KindPanel, Object: "ingrest", From: version.Version, To: r.Version, Actor: run.Actor(), Result: updlog.ResultFail, Error: err.Error(), JobID: run.ID()})
		}
	}()
	asset, err := s.installable(ctx, r)
	if err != nil {
		return err
	}
	run.Logf("manifest signature verified: %s → %s", version.Version, r.Version)
	dir := s.updatesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := lockUpdates(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if restoring(s.d.Config.Paths.Data) {
		return ErrRestoring
	}
	if old, _ := filepath.Glob(filepath.Join(dir, "ingrest-*.download")); len(old) > 0 {
		for _, f := range old {
			_ = os.Remove(f)
		}
	}
	dl := filepath.Join(dir, "ingrest-"+r.Version+".download")
	defer func() { _ = os.Remove(dl) }()
	if err := downloadBinary(ctx, run, dl, r.Version, asset); err != nil {
		return err
	}
	release, err := s.exclusive(ctx, run)
	if err != nil {
		return err
	}
	defer release()
	bin, err := s.binary()
	if err != nil {
		return err
	}
	prev := PreviousPath(s.d.Config.Paths.Data)
	if err := s.saveRollbackPoint(ctx, run, bin, prev, r.Version); err != nil {
		return err
	}
	if underSystemd() {
		if err := s.armGuards(ctx, run, prev, bin); err != nil {
			dropRollbackPoint(ctx, run, prev)
			return fmt.Errorf("rollback guard: %w", err)
		}
		run.Logf("a rollback runs in %s unless %s starts cleanly", guardDelay, r.Version)
	}
	run.Logf("installing %s", bin)
	if err := copyFile(dl, bin, 0o755); err != nil {
		dropRollbackPoint(ctx, run, prev)
		return err
	}
	s.installed.Store(&r.Version)
	if err := s.saveJSON(context.WithoutCancel(ctx), binaryKey, binaryRecord{Version: r.Version, SHA256: strings.ToLower(asset.SHA256), Source: sourceUpdate, At: time.Now().UTC()}); err != nil {
		run.Logf("binary record: %v", err)
	}
	if err := s.d.Restart(); err != nil {
		run.Logf("installed; %v", err)
		return nil
	}
	run.Logf("installed %s; the panel restarts now. Roll back with: ingrest rollback", r.Version)
	return nil
}

func (s *Service) approvedRelease(ctx context.Context, run *jobs.Run, approved string) (*Release, error) {
	us, err := s.UpdateSettings(ctx)
	if err != nil {
		return nil, err
	}
	run.Logf("checking the %s channel at %s", us.Channel, s.updateURL())
	r, err := s.fetchRelease(ctx, us.Channel)
	if err != nil {
		return nil, err
	}
	refused, err := s.recordCheck(ctx, us.Channel, r, nil)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return nil, refused
	}
	if approved != "" && !relchan.Same(r.Version, approved) {
		return nil, fmt.Errorf("the channel now offers %s instead of the approved %s; the next check decides again", r.Version, approved)
	}
	if !relchan.Newer(r.Version, version.Version) {
		return nil, fmt.Errorf("%w (%s, latest %s)", ErrUpToDate, version.Version, r.Version)
	}
	return r, nil
}

func (s *Service) installable(ctx context.Context, r *Release) (ReleaseAsset, error) {
	if r.Schema > 0 {
		cur, err := s.d.Store.SchemaVersion(ctx)
		if err != nil {
			return ReleaseAsset{}, err
		}
		if cur > r.Schema {
			return ReleaseAsset{}, fmt.Errorf("%w: the database is at migration %d, %s knows migrations up to %d", ErrSchemaNewer, cur, r.Version, r.Schema)
		}
	}
	asset, ok := r.Assets[Platform()]
	if !ok || asset.URL == "" {
		return ReleaseAsset{}, fmt.Errorf("%w: %s has no binary for %s", errBadRelease, r.Version, Platform())
	}
	return asset, nil
}

func downloadBinary(ctx context.Context, run *jobs.Run, dl, want string, asset ReleaseAsset) error {
	f, err := os.OpenFile(dl, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	run.Logf("downloading %s", asset.URL)
	n, err := relchan.DownloadFile(ctx, relchan.Client(), asset.URL, maxBinary, f, run.Logf)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	h := sha256.New()
	if err == nil {
		_, err = io.Copy(h, f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(sum, asset.SHA256) || (asset.Size > 0 && n != asset.Size) {
		return fmt.Errorf("download: checksum mismatch: got %s (%d bytes), want %s (%d bytes)", sum, n, asset.SHA256, asset.Size)
	}
	run.Logf("sha256 %s, %d bytes", asset.SHA256, n)
	got, err := binaryVersion(ctx, dl, 15*time.Second)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: the new binary does not start: %w", errBadRelease, err)
	}
	if !relchan.Same(got, want) {
		return fmt.Errorf("%w: the new binary reports version %q, want %q", errBadRelease, got, want)
	}
	return nil
}

func (s *Service) saveRollbackPoint(ctx context.Context, run *jobs.Run, bin, prev, installing string) error {
	staged := prev + ".new"
	if err := os.RemoveAll(staged); err != nil {
		return err
	}
	if err := os.MkdirAll(staged, 0o700); err != nil {
		return err
	}
	run.Log("saving the current binary and a database snapshot for rollback")
	if err := copyFile(bin, filepath.Join(staged, "ingrest"), 0o755); err != nil {
		return err
	}
	schema, err := s.d.Store.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	if err := s.d.Store.Backup(ctx, filepath.Join(staged, "ingrest.db")); err != nil {
		return fmt.Errorf("database snapshot: %w", err)
	}
	if err := syncFile(filepath.Join(staged, "ingrest.db")); err != nil {
		return fmt.Errorf("database snapshot: %w", err)
	}
	meta, err := json.Marshal(PreviousRelease{Version: version.Version, ReplacedAt: time.Now().UTC(), Database: true, Schema: schema, Binary: bin, Installed: installing, Actor: run.Actor(), JobID: run.ID()})
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(staged, "release.json"), meta, 0o600); err != nil {
		return err
	}
	if err := fsutil.SyncDir(staged); err != nil {
		return err
	}
	if err := os.RemoveAll(prev); err != nil {
		return err
	}
	if err := os.Rename(staged, prev); err != nil {
		return err
	}
	return fsutil.SyncDir(filepath.Dir(prev))
}

func (s *Service) armGuards(ctx context.Context, run *jobs.Run, prev, bin string) error {
	runner := filepath.Join(prev, "ingrest")
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), systemdTimeout)
	defer cancel()
	if err := armBootGuard(bctx, runner, bin, s.d.Config.Path()); err != nil {
		run.Logf("rollback guard after a reboot: %v", err)
	}
	gctx, cancelGuard := context.WithTimeout(context.WithoutCancel(ctx), systemdTimeout)
	defer cancelGuard()
	return armRollbackGuard(gctx, runner, bin, s.d.Config.Path())
}

func dropRollbackPoint(ctx context.Context, run *jobs.Run, prev string) {
	disarmGuards(context.WithoutCancel(ctx))
	if err := os.RemoveAll(prev); err != nil {
		run.Logf("rollback point: %v", err)
	}
}

var othersWait, othersPoll, stuckAfter = 30 * time.Minute, 5 * time.Second, 6 * time.Hour

func restartWait() jobs.OthersWait {
	return jobs.OthersWait{Wait: othersWait, Poll: othersPoll, Stuck: stuckAfter, Before: "before the restart", Refused: "the update was not installed"}
}

func (s *Service) waitOthers(ctx context.Context, run *jobs.Run) error {
	if s.d.Jobs == nil {
		return nil
	}
	return s.d.Jobs.WaitOthers(ctx, run, restartWait())
}

func (s *Service) exclusive(ctx context.Context, run *jobs.Run) (func(), error) {
	if s.d.Jobs == nil {
		return func() {}, nil
	}
	return run.Exclusive(ctx, restartWait())
}

func (s *Service) Rollback(ctx context.Context, actor string) error {
	if s.d.Jobs != nil && s.d.Jobs.Held(JobUpdate) {
		return ErrUpdating
	}
	if s.previous() == nil {
		return ErrNoPrevious
	}
	if restoring(s.d.Config.Paths.Data) {
		return ErrRestoring
	}
	if !underSystemd() {
		return errors.New("the panel does not run under systemd; run ingrest rollback on the server")
	}
	bin, err := executable()
	if err != nil {
		return err
	}
	args := []string{"--unit=ingrest-rollback", "--collect", "--quiet", bin, "rollback", "--config", s.d.Config.Path(), "--actor", actor}
	if out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemd-run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

const (
	guardUnit   = "ingrest-update-guard"
	guardDelay  = 10 * time.Minute
	guardTries  = 30
	guardWithin = 2 * time.Hour
)

func guardRetry() (unit, service []string) {
	return []string{"StartLimitBurst=" + strconv.Itoa(guardTries), "StartLimitIntervalSec=" + seconds(guardWithin)},
		[]string{"Restart=on-failure", "RestartSec=" + seconds(guardRetryAfter)}
}

func seconds(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) + "s" }

var (
	guardAfter      = 30 * time.Second
	guardRetryAfter = time.Minute
	confirmRetry    = 15 * time.Second
)

func SetGuardWait(d time.Duration) {
	if d > 0 {
		guardAfter, guardRetryAfter = d, d
	}
}

const RollbackBinaryEnv = "INGREST_ROLLBACK_BINARY"

func guardArgs(runner, bin, config string) []string {
	args := []string{"--unit=" + guardUnit, "--collect", "--quiet", "--on-active=" + seconds(guardDelay), "--timer-property=AccuracySec=10s", "--setenv=" + RollbackBinaryEnv + "=" + bin}
	unit, service := guardRetry()
	for _, p := range append(unit, service...) {
		args = append(args, "--property="+p)
	}
	return append(args, runner, "rollback", "--guard", "--config", config)
}

func armRollbackGuard(ctx context.Context, runner, bin, config string) error {
	_ = exec.CommandContext(ctx, "systemctl", "stop", guardUnit+".timer", guardUnit+".service").Run()
	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", guardUnit+".timer", guardUnit+".service").Run()
	if out, err := exec.CommandContext(ctx, "systemd-run", guardArgs(runner, bin, config)...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemd-run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ConfirmUpdate(ctx context.Context, data string, history updlog.Recorder) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(guardAfter):
	}
	for {
		done, err := confirmOnce(ctx, data, history)
		if done {
			return
		}
		if err != nil {
			slog.Error("confirm the panel update, retrying", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(confirmRetry):
		}
	}
}

func confirmOnce(ctx context.Context, data string, history updlog.Recorder) (bool, error) {
	path := filepath.Join(PreviousPath(data), "release.json")
	if _, err := os.Stat(path); err != nil {
		return true, nil
	}
	unlock, err := lockUpdates(filepath.Join(data, "updates"))
	if errors.Is(err, ErrUpdating) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer unlock()
	raw, err := os.ReadFile(path)
	if err != nil {
		return true, nil
	}
	var p PreviousRelease
	if json.Unmarshal(raw, &p) != nil {
		return true, nil
	}
	if p.Confirmed {
		if underSystemd() {
			disarmGuards(ctx)
		}
		return true, nil
	}
	if !relchan.Same(p.Installed, version.Version) {
		if neverInstalled(ctx, p, "") {
			slog.Warn("panel update was never installed; dropping its rollback point", "version", p.Installed)
			standDown(ctx, data)
		}
		return true, nil
	}
	p.Confirmed = true
	if raw, err = json.Marshal(p); err != nil {
		return true, nil
	}
	if err := fsutil.WriteFileAtomic(path, raw, 0o600); err != nil {
		return false, err
	}
	if underSystemd() {
		disarmGuards(ctx)
	}
	updlog.Record(ctx, history, updlog.UpdateEntry{At: p.ReplacedAt, Kind: updlog.KindPanel, Object: "ingrest", From: p.Version, To: p.Installed, Actor: p.Actor, JobID: p.JobID})
	slog.Info("panel update confirmed", "version", version.Version, "previous", p.Version)
	return true, nil
}

func neverInstalled(ctx context.Context, p PreviousRelease, bin string) bool {
	if p.Binary != "" {
		bin = p.Binary
	}
	if bin == "" {
		return false
	}
	v, err := binaryVersion(ctx, bin, 10*time.Second)
	return err == nil && relchan.Valid(v) && !relchan.Same(v, p.Installed)
}

func standDown(ctx context.Context, data string) {
	if underSystemd() {
		disarmGuards(ctx)
	}
	if err := os.RemoveAll(PreviousPath(data)); err != nil {
		slog.Error("drop the rollback point", "err", err)
	}
}

const pendingFile = "history.pending"

func appendPending(data string, entries ...updlog.UpdateEntry) error {
	f, err := os.OpenFile(filepath.Join(data, "updates", pendingFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.ID == "" {
			e.ID = uuid.Must(uuid.NewV7()).String()
		}
		line, err := json.Marshal(e)
		if err != nil {
			f.Close()
			return err
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

type HistoryInserter interface {
	Insert(ctx context.Context, e updlog.UpdateEntry) error
}

func DrainHistory(ctx context.Context, data string, h HistoryInserter) {
	path := filepath.Join(data, "updates", pendingFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var entries []updlog.UpdateEntry
	missing := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var e updlog.UpdateEntry
		if line == "" || json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if e.ID == "" {
			e.ID, missing = uuid.Must(uuid.NewV7()).String(), true
		}
		entries = append(entries, e)
	}
	if missing {
		var b strings.Builder
		for _, e := range entries {
			line, err := json.Marshal(e)
			if err != nil {
				slog.Error("record pending update history", "err", err)
				return
			}
			b.Write(line)
			b.WriteByte('\n')
		}
		if err := fsutil.WriteFileAtomic(path, []byte(b.String()), 0o600); err != nil {
			slog.Error("record pending update history", "err", err)
			return
		}
	}
	for _, e := range entries {
		if err := h.Insert(ctx, e); err != nil {
			slog.Error("record pending update history", "err", err)
			return
		}
	}
	if err := os.Remove(path); err != nil {
		slog.Error("remove pending update history", "err", err)
	}
}

func GuardRollback(ctx context.Context, bin, data, database string, log io.Writer) error {
	return rollbackFiles(ctx, bin, data, database, DBAuto, guardActor, true, log)
}

const guardActor = "guard"

func guardDone(ctx context.Context, p PreviousRelease, bin, data string, log io.Writer) bool {
	switch {
	case p.Confirmed:
		fmt.Fprintf(log, "ingrest %s started cleanly; nothing to roll back\n", p.Installed)
	case neverInstalled(ctx, p, bin):
		fmt.Fprintf(log, "%s is not %s: it was never installed or was replaced since; nothing to roll back\n", bin, p.Installed)
		standDown(ctx, data)
	default:
		fmt.Fprintf(log, "ingrest %s did not start cleanly within %s; rolling back to %s\n", p.Installed, guardDelay, p.Version)
		return false
	}
	return true
}

func (s *Service) UpdateTask() systasks.Task {
	return systasks.Task{Key: UpdateTaskKey, Every: time.Hour, First: 2 * time.Minute, Pausable: true, Installs: true, Run: func(ctx context.Context, manual bool) error {
		if manual {
			st, err := s.CheckUpdate(ctx)
			if err == nil && st.Error != "" {
				err = errors.New(st.Error)
			}
			return err
		}
		s.autoUpdate(ctx)
		return nil
	}, WorkAt: func(ctx context.Context) *time.Time {
		st, err := s.UpdateStatus(ctx)
		if err != nil || !st.Configured {
			return nil
		}
		at := relchan.NextCheck(st.CheckedAt, time.Now())
		return &at
	}}
}

func (s *Service) autoUpdate(ctx context.Context) {
	if _, err := s.publicKey(); err != nil {
		return
	}
	st, err := s.UpdateStatus(ctx)
	if err != nil {
		return
	}
	if relchan.Due(st.CheckedAt, time.Now()) {
		if st, err = s.CheckUpdate(ctx); err != nil {
			slog.Warn("check panel update", "err", err)
			return
		}
	}
	pol, err := updpolicy.Load(ctx, s.d.Store)
	if err != nil || pol.Panel.When != updpolicy.WhenNow || !s.Installable(st, pol.Panel) {
		return
	}
	if _, err := s.SubmitUpdate(ctx, "system", st.Latest.Version); err != nil {
		slog.Error("start panel update", "err", err)
	}
}

func (s *Service) Installable(st *PanelUpdate, k updpolicy.KindPolicy) bool {
	if s.installed.Load() != nil || !st.Available || st.HeldBy != nil || st.Error != "" || relchan.Same(st.Latest.Version, s.skipped()) || s.failedRecently(st.Latest.Version, time.Now()) {
		return false
	}
	return relchan.Published(version.Version) && k.Takes(st.Current, st.Latest.Version, st.Latest.SecurityFor(st.Current))
}

func (s *Service) PendingUpdate(ctx context.Context) (when, pending string, err error) {
	pol, err := updpolicy.Load(ctx, s.d.Store)
	if err != nil {
		return "", "", err
	}
	st, err := s.UpdateStatus(ctx)
	if err != nil {
		return "", "", err
	}
	st.HeldBy = nil
	if pol.Panel.When != updpolicy.WhenNotify && s.Installable(st, pol.Panel) {
		pending = st.Latest.Version
	}
	return pol.Panel.When, pending, nil
}

func (s *Service) markFailed(v string) {
	line := fmt.Sprintf("%s %d\n", v, time.Now().Unix())
	if err := os.MkdirAll(s.updatesDir(), 0o700); err != nil {
		slog.Warn("remember the failed panel update", "err", err)
		return
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(s.updatesDir(), failedFile), []byte(line), 0o600); err != nil {
		slog.Warn("remember the failed panel update", "err", err)
	}
}

func (s *Service) failedRecently(v string, now time.Time) bool {
	raw, err := os.ReadFile(filepath.Join(s.updatesDir(), failedFile))
	if err != nil {
		return false
	}
	var got string
	var at int64
	if _, err := fmt.Sscan(string(raw), &got, &at); err != nil || !relchan.Same(got, v) {
		return false
	}
	age := now.Sub(time.Unix(at, 0))
	return age >= 0 && age < retryFailed
}

func (s *Service) skipped() string {
	raw, err := os.ReadFile(filepath.Join(s.updatesDir(), skipFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func schemaAt(ctx context.Context, path string) (int64, error) {
	if _, err := os.Stat(path); err != nil {
		return 0, err
	}
	st, err := store.Open(ctx, path)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	return st.SchemaVersion(ctx)
}

func binaryVersion(ctx context.Context, bin string, timeout time.Duration) (string, error) {
	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(vctx, bin, "version").Output()
	return strings.TrimSpace(string(out)), err
}

func installedVersion(ctx context.Context, bin string) string {
	if v, err := binaryVersion(ctx, bin, 10*time.Second); err == nil && relchan.Valid(v) {
		return v
	}
	return version.Version
}

func lockUpdates(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrUpdating
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

type DBChoice int

const (
	DBAuto DBChoice = iota
	DBKeep
	DBSnapshot
)

func RollbackFiles(ctx context.Context, bin, data, database string, choice DBChoice, actor string, log io.Writer) error {
	err := rollbackFiles(ctx, bin, data, database, choice, actor, false, log)
	if err != nil && !errors.Is(err, ErrNoPrevious) && !errors.Is(err, ErrUpdating) && !errors.Is(err, ErrKeepDBNewer) {
		failed := updlog.UpdateEntry{At: time.Now().UTC(), Kind: updlog.KindPanel, Object: "ingrest", From: version.Version, Actor: actor, Result: updlog.ResultFail, Error: "rollback: " + err.Error()}
		if p, perr := readPrevious(PreviousPath(data)); perr == nil {
			failed.From, failed.To = p.Installed, p.Version
		}
		if herr := appendPending(data, failed); herr != nil {
			fmt.Fprintln(log, "remembering the failed rollback for the update history:", herr)
		}
	}
	return err
}

func rollbackFiles(ctx context.Context, bin, data, database string, choice DBChoice, actor string, guard bool, log io.Writer) (err error) {
	dir := filepath.Join(data, "updates")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := lockUpdates(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if restoring(data) {
		return ErrRestoring
	}
	prev := PreviousPath(data)
	p, err := readPrevious(prev)
	if guard && errors.Is(err, ErrNoPrevious) {
		fmt.Fprintln(log, "no update to guard")
		return nil
	}
	if err != nil {
		return err
	}
	if guard && guardDone(ctx, p, bin, data, log) {
		return nil
	}
	if bin, err = rollbackTarget(p, bin, prev, log); err != nil {
		return err
	}
	keepDB, err := keepDatabase(ctx, p, database, choice, log)
	if err != nil {
		return err
	}
	replaced := p.Installed
	if replaced == "" {
		replaced = installedVersion(ctx, bin)
	}
	restoreDB := !keepDB && p.Database
	var dbTmp string
	if restoreDB {
		if dbTmp, err = stageCopy(filepath.Join(prev, "ingrest.db"), database, 0o600); err != nil {
			return fmt.Errorf("database snapshot: %w", err)
		}
		defer func() { _ = os.Remove(dbTmp) }()
	}
	binTmp, err := stageCopy(filepath.Join(prev, "ingrest"), bin, 0o755)
	if err != nil {
		return fmt.Errorf("previous binary: %w", err)
	}
	defer func() { _ = os.Remove(binTmp) }()
	if err := fsutil.WriteFileAtomic(filepath.Join(data, "updates", skipFile), []byte(replaced+"\n"), 0o600); err != nil {
		fmt.Fprintln(log, "remembering the skipped release:", err)
	}
	start, err := stopPanel(ctx, log)
	if err != nil {
		if start == nil {
			return err
		}
		return errors.Join(err, start())
	}
	stoppedMark := filepath.Join(dir, stoppedFile)
	ours := start != nil
	if _, serr := os.Stat(stoppedMark); serr == nil && !ours {
		start, ours = startPanel(ctx, log), true
	}
	if start == nil {
		start = noStart
	}
	stayStopped := false
	defer func() {
		if stayStopped && ours {
			if merr := fsutil.WriteFileAtomic(stoppedMark, nil, 0o600); merr != nil {
				fmt.Fprintln(log, "remembering the stopped panel:", merr)
			}
			fmt.Fprintf(log, "the database snapshot is restored but %s is not: %s stays stopped; run ingrest rollback again\n", bin, ServiceName)
			return
		}
		serr := start()
		if serr == nil {
			_ = os.Remove(stoppedMark)
		}
		err = errors.Join(err, serr)
	}()
	var carryErr error
	var note string
	if restoreDB {
		if note, carryErr = carryOver(ctx, dbTmp, database); carryErr != nil {
			fmt.Fprintf(log, "warning: %s: %v\n", errNotCarried, carryErr)
		}
		if note != "" {
			fmt.Fprintln(log, "after the rollback:", note)
		}
		fmt.Fprintf(log, "restoring the database snapshot from %s\n", p.ReplacedAt.Format(time.RFC3339))
		if err := replaceDB(dbTmp, database); err != nil {
			return err
		}
	}
	fmt.Fprintf(log, "restoring ingrest %s to %s\n", p.Version, bin)
	if err := commitCopy(binTmp, bin); err != nil {
		stayStopped = restoreDB
		return err
	}
	if err := appendPending(data, rollbackHistory(p, replaced, actor, guard, carryErr, note)...); err != nil {
		fmt.Fprintln(log, "remembering the rollback for the update history:", err)
	}
	if err := os.RemoveAll(prev); err != nil {
		return err
	}
	disarmGuards(ctx)
	return nil
}

func readPrevious(prev string) (PreviousRelease, error) {
	var p PreviousRelease
	raw, err := os.ReadFile(filepath.Join(prev, "release.json"))
	if errors.Is(err, os.ErrNotExist) {
		return p, ErrNoPrevious
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(raw, &p)
}

func rollbackTarget(p PreviousRelease, bin, prev string, log io.Writer) (string, error) {
	if p.Binary != "" {
		if _, err := os.Stat(p.Binary); err == nil {
			bin = p.Binary
		} else {
			fmt.Fprintf(log, "%s is gone (%v); restoring to %s\n", p.Binary, err, bin)
		}
	}
	if filepath.Clean(bin) == filepath.Join(prev, "ingrest") {
		return "", fmt.Errorf("%s is the saved binary itself: pass --binary with the installed path", bin)
	}
	return bin, nil
}

func keepDatabase(ctx context.Context, p PreviousRelease, database string, choice DBChoice, log io.Writer) (bool, error) {
	switch choice {
	case DBKeep:
		if p.Schema > 0 {
			return true, keepableDB(ctx, database, p.Schema)
		}
		return true, nil
	case DBSnapshot:
		return false, nil
	}
	if !p.Database || p.Schema == 0 {
		return false, nil
	}
	cur, err := schemaAt(ctx, database)
	same := err == nil && cur == p.Schema
	if same {
		fmt.Fprintln(log, "the database schema did not change since the update: keeping the current database")
	}
	return same, nil
}

func keepableDB(ctx context.Context, database string, schema int64) error {
	cur, err := schemaAt(ctx, database)
	if err != nil {
		return err
	}
	if cur > schema {
		return fmt.Errorf("%w (database at %d, previous release at %d)", ErrKeepDBNewer, cur, schema)
	}
	return nil
}

func noStart() error { return nil }

const stoppedFile = "stopped"

func startPanel(ctx context.Context, log io.Writer) func() error {
	return func() error {
		fmt.Fprintln(log, "starting", ServiceName)
		if out, err := exec.CommandContext(context.WithoutCancel(ctx), "systemctl", "start", ServiceName).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl start: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}

func stopPanel(ctx context.Context, log io.Writer) (start func() error, err error) {
	wanted, err := unitWanted(ctx)
	if err != nil {
		return noStart, fmt.Errorf("check whether %s runs: %w", ServiceName, err)
	}
	if !wanted {
		return nil, nil
	}
	start = startPanel(ctx, log)
	fmt.Fprintln(log, "stopping", ServiceName)
	if out, err := exec.CommandContext(ctx, "systemctl", "stop", ServiceName).CombinedOutput(); err != nil {
		return start, fmt.Errorf("systemctl stop: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return start, nil
}

func replaceDB(staged, database string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(database + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return commitCopy(staged, database)
}

var errNotCarried = errors.New("passwords, tokens, sessions and update floors were not carried over from the live database; the snapshot restores them as they were before the update")

func rollbackHistory(p PreviousRelease, replaced, actor string, guard bool, carryErr error, note string) []updlog.UpdateEntry {
	var out []updlog.UpdateEntry
	switch {
	case guard:
		out = append(out, updlog.UpdateEntry{At: p.ReplacedAt, Kind: updlog.KindPanel, Object: "ingrest", From: p.Version, To: replaced, Actor: p.Actor, Result: updlog.ResultFail, Error: "did not start cleanly within " + guardDelay.String(), JobID: p.JobID})
	case p.Confirmed && p.JobID != "":
		out = append(out, updlog.UpdateEntry{At: p.ReplacedAt, Kind: updlog.KindPanel, Object: "ingrest", From: p.Version, To: replaced, Actor: p.Actor, JobID: p.JobID})
	}
	now := time.Now().UTC()
	if carryErr != nil {
		out = append(out, updlog.UpdateEntry{At: now, Kind: updlog.KindPanel, Object: "ingrest", From: replaced, To: p.Version, Actor: actor, Result: updlog.ResultFail, Error: errNotCarried.Error() + ": " + carryErr.Error()})
	}
	return append(out, updlog.UpdateEntry{At: now, Kind: updlog.KindPanel, Object: "ingrest", From: replaced, To: p.Version, Actor: actor, Result: updlog.ResultRollback, Error: note})
}

func unitWanted(ctx context.Context) (bool, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "is-active", ServiceName).Output()
	if err == nil {
		return true, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return false, nil
	}
	state := strings.TrimSpace(string(out))
	switch state {
	case "activating", "deactivating", "reloading", "refreshing", "failed":
		return true, nil
	case "inactive", "unknown":
		return false, nil
	}
	if cerr := ctx.Err(); cerr != nil {
		return false, cerr
	}
	return false, fmt.Errorf("systemctl is-active %s: %w %s", ServiceName, err, state)
}
