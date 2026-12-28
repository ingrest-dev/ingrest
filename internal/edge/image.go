package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/updlog"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
	"github.com/ingrest-dev/ingrest/internal/upstream"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	ImageRepo     = upstream.EdgeRepo
	builtRepo     = "localhost/ingrest/edge"
	imageKey      = "edge.image"
	imageChannel  = "stable"
	tableInImage  = "/usr/local/nginx/directives.json"
	tablesDir     = "tables"
	pullTimeout   = 15 * time.Minute
	maxBadDigests = 20
)

type Image struct {
	Version    string
	Ref        string
	Directives string
}

var Floor = Image{
	Version:    "1.31.11.6",
	Ref:        ImageRepo + "@sha256:2794b05cace0910c7562c481e5ae643b77a7756fe647178e381060a3041f7645",
	Directives: "5a1e3e08ef025944",
}

var (
	ErrNoPrevious  = errors.New("there is no previous web server image to roll back to")
	ErrNotApproved = errors.New("the approved web server image is no longer installable")
)

type ImageEntry struct {
	Version     string    `json:"version"`
	Image       string    `json:"image"`
	MinPanel    string    `json:"min_panel"`
	Security    bool      `json:"security,omitempty"`
	PublishedAt time.Time `json:"published_at"`
}

type imageManifest struct {
	Channel     string       `json:"channel"`
	PublishedAt time.Time    `json:"published_at"`
	Images      []ImageEntry `json:"images"`
}

type imageState struct {
	CheckedAt *time.Time   `json:"checked_at,omitempty"`
	Images    []ImageEntry `json:"images,omitempty"`
	Error     string       `json:"error,omitempty"`
	Bad       []string     `json:"bad,omitempty"`
	Pin       string       `json:"pin,omitempty"`
	Floor     string       `json:"floor,omitempty"`
	Newest    *time.Time   `json:"newest,omitempty"`
	Kept      []ImageEntry `json:"kept,omitempty"`
}

func (s imageState) known() []ImageEntry {
	return append(slices.Clone(s.Images), s.Kept...)
}

func (s *imageState) keep(refs ...string) {
	var kept []ImageEntry
	for _, ref := range refs {
		if ref == "" || slices.ContainsFunc(s.Images, func(e ImageEntry) bool { return e.Image == ref }) {
			continue
		}
		if i := slices.IndexFunc(s.known(), func(e ImageEntry) bool { return e.Image == ref }); i >= 0 {
			kept = append(kept, s.known()[i])
		}
	}
	s.Kept = kept
}

func manifestTime(mf imageManifest) time.Time {
	if !mf.PublishedAt.IsZero() {
		return mf.PublishedAt.UTC()
	}
	var at time.Time
	for _, e := range mf.Images {
		if e.PublishedAt.After(at) {
			at = e.PublishedAt
		}
	}
	return at.UTC()
}

type ImageChannel struct {
	URL       string
	PublicKey string
	Policy    func(ctx context.Context) (updpolicy.KindPolicy, error)
}

type ImageStatus struct {
	Configured     bool         `json:"configured" doc:"The panel has a key to verify the image manifest"`
	Current        string       `json:"current,omitempty" doc:"Image of the running web server, by digest"`
	CurrentVersion string       `json:"current_version,omitempty"`
	Target         string       `json:"target" doc:"Image this panel would run now: the pin, else the newest compatible manifest entry, else the image this panel release was tested with"`
	TargetVersion  string       `json:"target_version,omitempty"`
	Available      bool         `json:"available" doc:"The web server is deployed and the target differs from the running image"`
	Security       bool         `json:"security" doc:"The target carries security fixes"`
	Previous       string       `json:"previous,omitempty" doc:"Image a rollback returns to"`
	Pin            string       `json:"pin,omitempty"`
	CheckedAt      *time.Time   `json:"checked_at,omitempty"`
	Error          string       `json:"error,omitempty"`
	Images         []ImageEntry `json:"images"`
	Bad            []string     `json:"bad" doc:"Images that failed to deploy or were rolled back; they are skipped until a newer one appears"`
}

func (m *Manager) SetImageChannel(c ImageChannel) {
	m.channel = c
}

func (m *Manager) channelKey() (*minisign.PublicKey, error) {
	if m.channel.PublicKey == "" {
		return nil, errors.New("this build has no key for the web server image manifest")
	}
	return minisign.ParsePublicKey(m.channel.PublicKey)
}

func (m *Manager) imageState(ctx context.Context) (imageState, error) {
	var s imageState
	return s, m.load(ctx, imageKey, &s)
}

func (m *Manager) editImage(ctx context.Context, fn func(*imageState) bool) error {
	m.imageMu.Lock()
	defer m.imageMu.Unlock()
	s, err := m.imageState(ctx)
	if err != nil || !fn(&s) {
		return err
	}
	return m.save(ctx, imageKey, s)
}

func compareVersions(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(x), len(y)) {
		var p, q int
		if i < len(x) {
			p, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			q, _ = strconv.Atoi(y[i])
		}
		if p != q {
			return p - q
		}
	}
	return 0
}

func validEntry(e ImageEntry) bool {
	repo, digest, ok := strings.Cut(e.Image, "@sha256:")
	return ok && repo == ImageRepo && len(digest) == 64 && e.Version != ""
}

func pickImage(entries []ImageEntry, bad []string, panel string) ImageEntry {
	best := ImageEntry{Version: Floor.Version, Image: Floor.Ref}
	for _, e := range entries {
		if !validEntry(e) || slices.Contains(bad, e.Image) || !relchan.Satisfies(panel, e.MinPanel) {
			continue
		}
		c := compareVersions(e.Version, best.Version)
		if c > 0 || (c == 0 && e.PublishedAt.After(best.PublishedAt)) {
			best = e
		}
	}
	return best
}

func (s imageState) target() ImageEntry {
	if s.Pin != "" {
		return ImageEntry{Image: s.Pin, Version: versionOf(s.Images, s.Pin)}
	}
	return pickImage(s.Images, s.Bad, version.Version)
}

func (s imageState) allows(ref string) bool {
	if ref == Floor.Ref || ref == s.Pin {
		return true
	}
	return !slices.Contains(s.Bad, ref) && slices.ContainsFunc(s.Images, func(e ImageEntry) bool {
		return e.Image == ref && validEntry(e) && relchan.Satisfies(version.Version, e.MinPanel) && compareVersions(e.Version, Floor.Version) >= 0
	})
}

func (s imageState) belowFloor(running string) bool {
	if s.Pin != "" || s.Floor == Floor.Ref || running == Floor.Ref || strings.HasPrefix(running, builtRepo) {
		return false
	}
	if v := versionOf(s.known(), running); v != "" {
		return compareVersions(v, Floor.Version) < 0
	}
	return s.CheckedAt != nil && s.Error == "" && len(s.Images) > 0
}

func versionOf(entries []ImageEntry, ref string) string {
	if ref == Floor.Ref {
		return Floor.Version
	}
	for _, e := range entries {
		if e.Image == ref {
			return e.Version
		}
	}
	return ""
}

func ImageLabel(entries []ImageEntry, ref string) string {
	if ref == "" {
		return ""
	}
	short := ref
	if _, digest, ok := strings.Cut(ref, "@sha256:"); ok && len(digest) >= 8 {
		short = digest[:8]
	}
	if v := versionOf(entries, ref); v != "" {
		return v + " · " + short
	}
	return short
}

func (m *Manager) recordImage(ctx context.Context, run *jobs.Run, before, after *State, attempted string, err error, result string) {
	if m.history == nil || before == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s, serr := m.imageState(ctx)
	if serr != nil {
		slog.Warn("web server image history", "err", serr)
	}
	e := updlog.UpdateEntry{Kind: updlog.KindEdge, Object: ContainerName, From: ImageLabel(s.Images, before.Image), Actor: run.Actor(), Result: result, JobID: run.ID()}
	switch {
	case err != nil:
		e.Result, e.Error, e.To = updlog.ResultFail, err.Error(), ImageLabel(s.Images, attempted)
	case after == nil || after.Image == before.Image:
		return
	default:
		e.To = ImageLabel(s.Images, after.Image)
	}
	m.history.Record(ctx, e)
}

func (m *Manager) ImageStatus(ctx context.Context) (*ImageStatus, error) {
	s, err := m.imageState(ctx)
	if err != nil {
		return nil, err
	}
	st, err := m.State(ctx)
	if err != nil {
		return nil, err
	}
	_, keyErr := m.channelKey()
	t := s.target()
	out := &ImageStatus{
		Configured: keyErr == nil, Target: t.Image, TargetVersion: t.Version, Security: t.Security,
		Pin: s.Pin, CheckedAt: s.CheckedAt, Error: s.Error, Images: s.Images, Bad: s.Bad,
	}
	if out.Images == nil {
		out.Images = []ImageEntry{}
	}
	if out.Bad == nil {
		out.Bad = []string{}
	}
	if st != nil {
		out.Current, out.CurrentVersion, out.Previous = st.Image, versionOf(s.known(), st.Image), st.PrevImage
		out.Available = st.Image != t.Image
	}
	return out, nil
}

func (m *Manager) CheckImage(ctx context.Context) (*ImageStatus, error) {
	pk, err := m.channelKey()
	if err != nil {
		return nil, err
	}
	select {
	case m.checkMu <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-m.checkMu }()
	mf, ferr := fetchImages(ctx, pk, m.channel.URL)
	images := mf.Images
	now := time.Now().UTC()
	var running []string
	if st, err := m.State(ctx); err == nil && st != nil {
		running = []string{st.Image, st.PrevImage}
	}
	if err := m.editImage(ctx, func(s *imageState) bool {
		s.CheckedAt, s.Error = &now, ""
		newest := manifestTime(mf)
		switch {
		case ferr != nil:
			s.Error = ferr.Error()
		case s.Newest != nil && newest.Before(*s.Newest):
			s.Error = fmt.Sprintf("image manifest is older than the accepted one (published %s, accepted %s)",
				newest.Format(time.RFC3339), s.Newest.UTC().Format(time.RFC3339))
		default:
			old := *s
			s.Images, s.Newest = images, &newest
			s.Kept = old.known()
			s.keep(running...)
		}
		return true
	}); err != nil {
		return nil, err
	}
	return m.ImageStatus(ctx)
}

func fetchImages(ctx context.Context, pk *minisign.PublicKey, base string) (imageManifest, error) {
	raw, err := relchan.Fetch(ctx, relchan.Client(), pk, strings.TrimRight(base, "/"), imageChannel+".json")
	if err != nil {
		return imageManifest{}, err
	}
	var mf imageManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return imageManifest{}, fmt.Errorf("image manifest: %w", err)
	}
	if mf.Channel != imageChannel {
		return imageManifest{}, fmt.Errorf("image manifest is for channel %q, not %q", mf.Channel, imageChannel)
	}
	at := manifestTime(mf)
	mf.Images = slices.DeleteFunc(mf.Images, func(e ImageEntry) bool { return !validEntry(e) })
	if mf.Images == nil {
		mf.Images = []ImageEntry{}
	}
	mf.PublishedAt = at
	return mf, nil
}

func (m *Manager) SetImagePin(ctx context.Context, pin string) (*ImageStatus, error) {
	pin = strings.TrimSpace(pin)
	if pin != "" && engine.RefRepo(pin) != ImageRepo {
		return nil, fmt.Errorf("%w: the pin must be an image of %s", ErrInvalid, ImageRepo)
	}
	if err := m.editImage(ctx, func(s *imageState) bool {
		s.Pin = pin
		return true
	}); err != nil {
		return nil, err
	}
	return m.ImageStatus(ctx)
}

func (s *imageState) addBad(ref string) bool {
	if ref == "" || ref == Floor.Ref || slices.Contains(s.Bad, ref) {
		return false
	}
	s.Bad = append(s.Bad, ref)
	if len(s.Bad) > maxBadDigests {
		s.Bad = s.Bad[len(s.Bad)-maxBadDigests:]
	}
	return true
}

func (m *Manager) markBad(ctx context.Context, ref string) error {
	err := m.editImage(ctx, func(s *imageState) bool { return s.addBad(ref) })
	return err
}

func (m *Manager) UpdateImage(ctx context.Context, out io.Writer, actor string) (*State, error) {
	st, _, err := m.updateImage(ctx, out, actor, false, "")
	return st, err
}

func (m *Manager) updateImage(ctx context.Context, out io.Writer, actor string, floor bool, want string) (*State, string, error) {
	s, err := m.imageState(ctx)
	if err != nil {
		return nil, "", err
	}
	t := s.target()
	if floor && s.Pin == "" {
		t = ImageEntry{Version: Floor.Version, Image: Floor.Ref}
	}
	if want != "" && want != t.Image && s.Pin == "" {
		if !s.allows(want) {
			return nil, want, fmt.Errorf("%w: %s", ErrNotApproved, want)
		}
		t = ImageEntry{Image: want, Version: versionOf(s.known(), want)}
	}
	cur, err := m.State(ctx)
	if err != nil {
		return nil, t.Image, err
	}
	if cur == nil {
		return nil, t.Image, ErrNotDeployed
	}
	if cur.Image == t.Image {
		fmt.Fprintf(out, "the web server already runs %s\n", t.Image)
		return cur, t.Image, nil
	}
	fmt.Fprintf(out, "updating the web server image to %s %s\n", t.Version, t.Image)
	st, err := m.deploy(ctx, out, actor, t.Image)
	var fault imageFault
	if err != nil && s.Pin == "" && errors.As(err, &fault) {
		if berr := m.markBad(ctx, t.Image); berr != nil {
			err = errors.Join(err, berr)
		}
		fmt.Fprintf(out, "%s is skipped from now on; the web server stays on %s\n", t.Image, cur.Image)
	}
	return st, t.Image, err
}

func (m *Manager) RollbackImage(ctx context.Context, out io.Writer, actor string) (*State, error) {
	cur, err := m.State(ctx)
	if err != nil {
		return nil, err
	}
	if cur == nil || cur.PrevImage == "" {
		return nil, ErrNoPrevious
	}
	bad := cur.Image
	var unpin, added bool
	if err := m.editImage(ctx, func(s *imageState) bool {
		unpin = s.Pin == bad
		if unpin {
			s.Pin = ""
		}
		added = s.addBad(bad)
		return added || unpin
	}); err != nil {
		return nil, err
	}
	fmt.Fprintf(out, "rolling the web server back to %s\n", cur.PrevImage)
	st, err := m.deploy(ctx, out, actor, cur.PrevImage)
	if err != nil && (added || unpin) {
		uerr := m.editImage(context.WithoutCancel(ctx), func(s *imageState) bool {
			if added {
				s.Bad = slices.DeleteFunc(s.Bad, func(v string) bool { return v == bad })
			}
			if unpin {
				s.Pin = bad
			}
			return true
		})
		err = errors.Join(err, uerr)
	}
	return st, err
}

func (m *Manager) usable(ctx context.Context, ref string) bool {
	if ref == "" || strings.HasPrefix(ref, builtRepo+":") || engine.RefRepo(ref) != ImageRepo {
		return false
	}
	s, err := m.imageState(ctx)
	return err == nil && (ref == s.Pin || !slices.Contains(s.Bad, ref))
}

func (m *Manager) chooseImage(ctx context.Context, prev *State, want string) (string, error) {
	if want != "" {
		return want, nil
	}
	if prev != nil && m.usable(ctx, prev.Image) {
		return prev.Image, nil
	}
	s, err := m.imageState(ctx)
	if err != nil {
		return "", err
	}
	return s.target().Image, nil
}

type imageFault struct{ err error }

func (e imageFault) Error() string { return e.err.Error() }

func (e imageFault) Unwrap() error { return e.err }

type pulledImage struct {
	ref, image string
	table      *nginxconf.Table
}

func (m *Manager) pullImage(ctx context.Context, rt engine.Runtime, want string, out io.Writer) (pulledImage, error) {
	prev, err := m.State(ctx)
	if err != nil {
		return pulledImage{}, err
	}
	ref, err := m.chooseImage(ctx, prev, want)
	if err != nil {
		return pulledImage{}, err
	}
	return m.fetchImage(ctx, rt, ref, out)
}

func (m *Manager) fetchImage(ctx context.Context, rt engine.Runtime, ref string, out io.Writer) (pulledImage, error) {
	image, err := m.ensureImage(ctx, rt, ref, out)
	if err != nil {
		return pulledImage{}, err
	}
	table, err := m.loadTable(ctx, rt, image)
	if err != nil {
		return pulledImage{}, err
	}
	return pulledImage{ref: ref, image: image, table: table}, nil
}

func (m *Manager) ensureImage(ctx context.Context, rt engine.Runtime, ref string, out io.Writer) (string, error) {
	if strings.Contains(ref, "@sha256:") {
		ok, err := rt.ImageExists(ctx, ref)
		if err != nil {
			return "", err
		}
		if ok {
			return ref, nil
		}
	}
	fmt.Fprintf(out, "pulling %s\n", ref)
	pctx, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	digest, err := rt.PullImage(pctx, ref, out)
	if err != nil {
		err = fmt.Errorf("pull %s: %w", ref, err)
		if strings.Contains(ref, "@sha256:") && (cerrdefs.IsNotFound(err) || cerrdefs.IsPermissionDenied(err)) {
			return "", imageFault{err}
		}
		if ok, lerr := rt.ImageExists(ctx, ref); lerr == nil && ok && !strings.Contains(ref, "@") {
			fmt.Fprintf(out, "%v\nusing the local image %s\n", err, ref)
			return ref, nil
		}
		return "", err
	}
	return digest, nil
}

func (m *Manager) tablePath(ref string) string {
	if _, digest, ok := strings.Cut(ref, "@sha256:"); ok {
		return filepath.Join(m.paths.Edge, tablesDir, digest+".json")
	}
	name := strings.Map(func(r rune) rune {
		if r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, ref)
	return filepath.Join(m.paths.Edge, tablesDir, "tag-"+name+".json")
}

func (m *Manager) loadTable(ctx context.Context, rt engine.Runtime, ref string) (*nginxconf.Table, error) {
	path := m.tablePath(ref)
	if strings.Contains(ref, "@sha256:") {
		if raw, err := os.ReadFile(path); err == nil {
			if t, err := nginxconf.LoadTable(raw); err == nil {
				return t, nil
			}
		}
	}
	files, ok := rt.(engine.FileReader)
	if !ok {
		return nil, fmt.Errorf("read the directive table of %s: %w", ref, errors.ErrUnsupported)
	}
	rctx, cancel := context.WithTimeout(ctx, runTestWait)
	defer cancel()
	raw, err := files.ReadImageFile(rctx, engine.ContainerSpec{Image: ref, Labels: map[string]string{LabelSystem: "true", LabelRole: roleTest}}, tableInImage)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, imageFault{fmt.Errorf("the image %s has no directive table", ref)}
	}
	if err != nil {
		return nil, fmt.Errorf("read the directive table of %s: %w", ref, err)
	}
	t, err := nginxconf.LoadTable(raw)
	if err != nil {
		return nil, imageFault{fmt.Errorf("directive table of %s: %w", ref, err)}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := fsutil.WriteFileAtomic(path, raw, 0o600); err != nil {
		return nil, err
	}
	return t, nil
}

func (m *Manager) UseTable(ctx context.Context) {
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return
	}
	raw, err := os.ReadFile(m.tablePath(st.Image))
	if err != nil {
		return
	}
	if t, err := nginxconf.LoadTable(raw); err == nil {
		nginxconf.Use(t)
	}
}

func (m *Manager) dropTables(keep ...string) {
	dir := filepath.Join(m.paths.Edge, tablesDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if !slices.ContainsFunc(keep, func(ref string) bool { return filepath.Base(m.tablePath(ref)) == e.Name() }) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
