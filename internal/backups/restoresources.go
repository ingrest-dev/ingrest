package backups

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	restoreProbe     = 60 * time.Second
	restoreParallel  = 4
	restoreSnapsKept = 50
)

type PanelRestoreSnapshot struct {
	ID    string    `json:"id"`
	Short string    `json:"short_id"`
	Time  time.Time `json:"time"`
	Panel bool      `json:"panel" doc:"The snapshot holds the panel at this server's paths"`
}

type PanelRestoreSource struct {
	ID          string                 `json:"id" doc:"Pass it to the stage call with the same keys and access"`
	Set         string                 `json:"set"`
	SetID       string                 `json:"set_id"`
	Storage     string                 `json:"storage"`
	Kind        string                 `json:"kind"`
	NeedsAccess bool                   `json:"needs_access,omitempty" doc:"The storage access text is needed to open it"`
	Problem     string                 `json:"problem,omitempty"`
	Snapshots   []PanelRestoreSnapshot `json:"snapshots"`
}

type restoreInputs struct {
	tmp     string
	sources []*restoreSource
}

type restoreSource struct {
	view PanelRestoreSource
	repo *repo
}

func (in *restoreInputs) Close() {
	if in != nil && in.tmp != "" {
		_ = os.RemoveAll(in.tmp)
	}
}

func sourceID(repo string) string {
	sum := sha256.Sum256([]byte(repo))
	return hex.EncodeToString(sum[:8])
}

func (s *Service) restoreInputs(keys, access string) (*restoreInputs, error) {
	if id, ok := strings.CutPrefix(strings.TrimSpace(keys), offerPrefix); ok {
		return s.offerInputs(id)
	}
	blocks, err := parseKeys(keys)
	if err != nil {
		return nil, invalid("keys", "%v", err)
	}
	var acc *accessText
	if strings.TrimSpace(access) != "" {
		if acc, err = parseAccess(access); err != nil {
			return nil, invalid("access", "%v", err)
		}
	}
	if err := os.MkdirAll(s.backupsDir("tmp"), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(s.backupsDir("tmp"), "panel-restore-")
	if err != nil {
		return nil, err
	}
	in := &restoreInputs{tmp: tmp}
	for _, kb := range blocks {
		in.sources = append(in.sources, s.restoreSource(tmp, kb, acc))
	}
	return in, nil
}

func (a *accessText) block(kb keyBlock, setID string) (accessBlock, bool) {
	if a == nil {
		return accessBlock{}, false
	}
	for _, b := range a.Blocks {
		if b.Kind == kb.Kind && b.Name != "" && b.Name == kb.Storage {
			return b, true
		}
	}
	for _, b := range a.Blocks {
		if b.Kind != kb.Kind || len(b.Remotes) == 0 {
			continue
		}
		r, ok := a.Remotes[b.Remotes[0]]
		_, where, cut := strings.Cut(b.Where, ":")
		if !ok || !cut {
			continue
		}
		var url string
		switch kb.Kind {
		case KindS3:
			url = "s3:" + r.Options["endpoint"] + "/" + where
		case KindSFTP:
			url = "sftp://" + r.Options["user"] + "@" + net.JoinHostPort(r.Options["host"], r.Options["port"]) + "/" + where
		}
		if url != "" && kb.Repo == strings.TrimRight(url, "/")+"/"+setID {
			return b, true
		}
	}
	return accessBlock{}, false
}

func sourceEnv(tmp, password string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmp,
		"RESTIC_CACHE_DIR=" + filepath.Join(tmp, "cache"),
		"RESTIC_PROGRESS_FPS=0.2",
		"RESTIC_PASSWORD=" + password,
		"TMPDIR=" + tmp,
	}
}

func (s *Service) restoreSource(tmp string, kb keyBlock, acc *accessText) *restoreSource {
	src := &restoreSource{view: PanelRestoreSource{ID: sourceID(kb.Repo), Set: kb.Set, Storage: kb.Storage, Kind: kb.Kind, Snapshots: []PanelRestoreSnapshot{}}}
	setID, err := repoSetID(kb.Repo)
	if err != nil {
		src.view.Problem = err.Error()
		return src
	}
	src.view.SetID = setID
	r := &repo{readOnly: true, env: sourceEnv(tmp, kb.Password)}
	useRemote := func(name string) bool {
		remote, ok := acc.remote(name)
		if !ok {
			src.view.NeedsAccess = true
			src.view.Problem = "the storage access is needed to open this storage"
			if p := acc.problem(name); p != "" {
				src.view.Problem = p
			}
			return false
		}
		r.env = append(append(r.env, rclone.BaseEnv(filepath.Join(tmp, "rclone-cache"), "")...), remote.Env()...)
		r.rclone = true
		return true
	}
	switch kb.Kind {
	case KindLocal:
		if !filepath.IsAbs(kb.Repo) {
			src.view.Problem = "the repository is not an absolute path"
			return src
		}
		if _, err := os.Stat(filepath.Join(kb.Repo, "config")); err != nil {
			src.view.Problem = "the repository folder " + kb.Repo + " is not on this server: copy it here first"
			return src
		}
		r.url = kb.Repo
	case KindREST:
		r.url = kb.Repo
		if b, ok := acc.block(kb, setID); ok && b.RestUser != "" && sameRest(b.Where+"/"+setID, kb.Repo) {
			r.env = append(r.env, "RESTIC_REST_USERNAME="+b.RestUser, "RESTIC_REST_PASSWORD="+b.RestPassword)
		}
	case KindS3, KindSFTP:
		b, ok := acc.block(kb, setID)
		if !ok || len(b.Remotes) == 0 || !strings.HasPrefix(b.Where, b.Remotes[0]+":") {
			src.view.NeedsAccess = true
			src.view.Problem = "the storage access is needed to open this storage"
			if ok && len(b.Remotes) > 0 {
				if p := acc.problem(b.Remotes[0]); p != "" {
					src.view.Problem = p
				}
			}
			return src
		}
		if !useRemote(b.Remotes[0]) {
			return src
		}
		r.url = "rclone:" + strings.TrimRight(b.Where, "/") + "/" + setID
	case KindRclone:
		name, _, ok := strings.Cut(strings.TrimPrefix(kb.Repo, "rclone:"), ":")
		if !ok || !strings.HasPrefix(kb.Repo, "rclone:") {
			src.view.Problem = "the repository is not an rclone remote"
			return src
		}
		if !useRemote(name) {
			return src
		}
		r.url = kb.Repo
	default:
		src.view.Problem = "unknown storage kind " + kb.Kind
		return src
	}
	src.repo = r
	return src
}

func (a *accessText) remote(name string) (rclone.Remote, bool) {
	if a == nil {
		return rclone.Remote{}, false
	}
	r, ok := a.Remotes[name]
	return r, ok
}

func (a *accessText) problem(name string) string {
	if a == nil {
		return ""
	}
	return a.Problems[name]
}

func (s *Service) panelSnapshot(snap resticSnapshot) bool {
	if !slices.ContainsFunc(snap.Paths, stagePath) {
		return false
	}
	for _, p := range s.deps.Panel {
		if slices.Contains(snap.Paths, p) {
			return true
		}
	}
	return false
}

func (s *Service) InspectPanelRestore(ctx context.Context, keys, access string) ([]PanelRestoreSource, error) {
	in, err := s.restoreInputs(keys, access)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	s.eachSnapshots(ctx, in, func(src *restoreSource, snaps []resticSnapshot) {
		for i, sn := range snaps {
			if i >= restoreSnapsKept {
				break
			}
			src.view.Snapshots = append(src.view.Snapshots, PanelRestoreSnapshot{ID: sn.ID, Short: sn.ShortID, Time: sn.Time, Panel: s.panelSnapshot(sn)})
		}
	})
	out := make([]PanelRestoreSource, 0, len(in.sources))
	for _, src := range in.sources {
		out = append(out, src.view)
	}
	return out, nil
}

func (s *Service) eachSnapshots(ctx context.Context, in *restoreInputs, fn func(src *restoreSource, newestFirst []resticSnapshot)) {
	sem := make(chan struct{}, restoreParallel)
	var wg sync.WaitGroup
	for _, src := range in.sources {
		if src.repo == nil {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, restoreProbe)
			defer cancel()
			var snaps []resticSnapshot
			if err := s.resticJSON(cctx, src.repo, &snaps, "snapshots", "--tag", "ingrest"); err != nil {
				src.view.Problem = restoreProblem(err)
				return
			}
			slices.SortFunc(snaps, func(a, b resticSnapshot) int { return b.Time.Compare(a.Time) })
			fn(src, snaps)
		})
	}
	wg.Wait()
}

func restoreProblem(err error) string {
	var re *ResticError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "the storage did not answer within " + restoreProbe.String()
	case errors.As(err, &re):
		switch re.Code {
		case 10:
			return "no repository at this place"
		case 12:
			return "wrong password for this repository"
		}
		if line := lastLine(re.Stderr); line != "" {
			return textx.Clip(line, 300)
		}
	}
	return textx.Clip(err.Error(), 300)
}

func sameRest(a, b string) bool {
	norm := func(u string) string {
		p, err := url.Parse(strings.TrimPrefix(u, "rest:"))
		if err != nil || p.Host == "" {
			return ""
		}
		p.Path = path.Clean("/" + p.Path)
		return p.String()
	}
	x := norm(a)
	return x != "" && x == norm(b)
}
