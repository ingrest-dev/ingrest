package containers

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const JobPull = "containers.pull"

type RegistryCred struct {
	Host     string
	Username string
	Password string
}

type PullParams struct {
	Image      string `json:"image"`
	Runtime    string `json:"runtime"`
	RegistryID string `json:"registry_id,omitempty"`
}

type PullResult struct {
	Image    string `json:"image"`
	ID       string `json:"id"`
	Digest   string `json:"digest,omitempty"`
	Previous string `json:"-"`
}

func NormalizeImage(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || len(ref) > 512 {
		return "", invalid("image", "enter an image reference such as nginx:1.29 or ghcr.io/org/app:tag")
	}
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", invalid("image", "%v", err)
	}
	return reference.TagNameOnly(named).String(), nil
}

func (s *Service) CheckPull(ctx context.Context, p *PullParams) error {
	image, err := NormalizeImage(p.Image)
	if err != nil {
		return err
	}
	p.Image = image
	if _, err := s.handle(ctx, p.Runtime); err != nil {
		return err
	}
	if p.RegistryID != "" && s.deps.Registry != nil {
		named, err := reference.ParseNormalizedNamed(image)
		if err != nil {
			return invalid("image", "%v", err)
		}
		if _, err := s.deps.Registry(ctx, p.RegistryID, reference.Domain(named)); err != nil {
			return invalid("registry_id", "%v", err)
		}
	}
	return nil
}

func (s *Service) registryAuth(ctx context.Context, p PullParams) (string, *RegistryCred, error) {
	if s.deps.Registry == nil {
		return "", nil, nil
	}
	named, err := reference.ParseNormalizedNamed(p.Image)
	if err != nil {
		return "", nil, err
	}
	cred, err := s.deps.Registry(ctx, p.RegistryID, reference.Domain(named))
	if err != nil || cred == nil {
		return "", nil, err
	}
	buf, err := json.Marshal(map[string]string{"username": cred.Username, "password": cred.Password, "serveraddress": cred.Host})
	if err != nil {
		return "", nil, err
	}
	return base64.URLEncoding.EncodeToString(buf), cred, nil
}

type layerState struct {
	status  string
	current int64
	total   int64
	logged  time.Time
}

type pullProgress struct {
	logf     func(format string, args ...any)
	progress func(pct int)
	layers   map[string]*layerState
	order    []string
	pct      int
	now      func() time.Time
}

func (p *pullProgress) handle(m jsonstream.Message) {
	if len(m.ID) < 12 || !isHex(m.ID) {
		switch {
		case m.Status == "":
		case m.ID != "":
			p.logf("%s: %s", m.ID, m.Status)
		default:
			p.logf("%s", m.Status)
		}
		return
	}
	l, ok := p.layers[m.ID]
	if !ok {
		l = &layerState{}
		p.layers[m.ID] = l
		p.order = append(p.order, m.ID)
	}
	status := m.Status
	if m.Progress != nil && m.Progress.Total > 0 {
		if strings.HasPrefix(status, "Downloading") || strings.HasPrefix(status, "Copying") {
			l.total = m.Progress.Total
			l.current = m.Progress.Current
		}
	}
	switch status {
	case "Download complete", "Pull complete", "Already exists", "Verifying Checksum":
		if l.total > 0 {
			l.current = l.total
		}
	}
	now := p.now()
	if status != l.status || now.Sub(l.logged) >= time.Second {
		if l.total > 0 {
			p.logf("%s: %s %d/%d", m.ID, status, l.current, l.total)
		} else {
			p.logf("%s: %s", m.ID, status)
		}
		l.status = status
		l.logged = now
	}
	var cur, total int64
	for _, id := range p.order {
		ls := p.layers[id]
		if ls.status == "Already exists" {
			continue
		}
		cur += ls.current
		total += ls.total
	}
	if total > 0 {
		if pct := int(cur * 99 / total); pct > p.pct {
			p.pct = pct
			p.progress(pct)
		}
	}
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return s != ""
}

func (s *Service) Pull(ctx context.Context, run *jobs.Run, p PullParams) (*PullResult, error) {
	h, err := s.handle(ctx, p.Runtime)
	if err != nil {
		return nil, err
	}
	auth, cred, err := s.registryAuth(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("registry credentials: %w", err)
	}
	if cred != nil {
		run.Logf("Using credentials for %s", cred.Host)
	}
	previous := ""
	if cur, err := h.cli.ImageInspect(ctx, p.Image); err == nil {
		previous = cur.ID
	}
	run.Logf("Pulling %s into %s", p.Image, p.Runtime)
	if err := engine.RetryPull(ctx, run.Logf, func() error { return pullStream(ctx, run, h, p.Image, auth) }); err != nil {
		return nil, err
	}
	ins, err := h.cli.ImageInspect(ctx, p.Image)
	if err != nil {
		return nil, runtimeErr(err)
	}
	out := &PullResult{Image: p.Image, ID: ins.ID, Previous: previous}
	out.Digest = repoDigest(ins.RepoDigests, p.Image)
	run.Progress(100)
	run.Logf("Done: %s %s", shortID(out.ID), out.Digest)
	return out, nil
}

func pullStream(ctx context.Context, run *jobs.Run, h handle, image, auth string) error {
	res, err := h.cli.ImagePull(ctx, image, client.ImagePullOptions{RegistryAuth: auth})
	if err != nil {
		return runtimeErr(err)
	}
	defer func() { _ = res.Close() }()
	prog := &pullProgress{logf: run.Logf, progress: run.Progress, layers: map[string]*layerState{}, now: time.Now}
	for m, err := range res.JSONMessages(ctx) {
		if err != nil {
			return err
		}
		if m.Error != nil {
			return errors.New(m.Error.Message)
		}
		prog.handle(m)
	}
	return nil
}

func restoreTag(ctx context.Context, run *jobs.Run, h handle, image, previous string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	var err error
	if previous != "" {
		_, err = h.cli.ImageTag(ctx, client.ImageTagOptions{Source: previous, Target: image})
	} else {
		_, err = h.cli.ImageRemove(ctx, image, client.ImageRemoveOptions{})
	}
	if err != nil {
		run.Logf("Warning: %s still points to the refused image: %v", image, err)
		return false
	}
	run.Logf("The tag %s no longer points to the refused image", image)
	return true
}

func repoDigest(digests []string, image string) string {
	want, err := reference.ParseNormalizedNamed(image)
	first := ""
	for _, d := range digests {
		repo, digest, ok := strings.Cut(d, "@")
		if !ok {
			continue
		}
		first = cmp.Or(first, digest)
		if n, perr := reference.ParseNormalizedNamed(repo); err == nil && perr == nil && n.Name() == want.Name() {
			return digest
		}
	}
	return first
}
