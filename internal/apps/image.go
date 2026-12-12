package apps

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/distribution/reference"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	pullTimeout   = 30 * time.Minute
	digestTimeout = 30 * time.Second
)

func (s *Service) registryAuth(ctx context.Context, image string) (string, *registries.Auth, error) {
	if s.deps.Registries == nil {
		return "", nil, nil
	}
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return "", nil, err
	}
	host := reference.Domain(named)
	auths, err := s.deps.Registries(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("registry credentials: %w", err)
	}
	for _, a := range auths {
		if !a.Serves(host) {
			continue
		}
		buf, err := json.Marshal(map[string]string{"username": a.Username, "password": a.Password, "serveraddress": a.Host})
		if err != nil {
			return "", nil, err
		}
		return base64.URLEncoding.EncodeToString(buf), &a, nil
	}
	return "", nil, nil
}

func (s *Service) ImageDigest(ctx context.Context, sp AppSpec) (string, error) {
	rt, err := s.runtimeOf(ctx, sp.Run.Runtime)
	if err != nil {
		return "", err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return "", err
	}
	auth, _, err := s.registryAuth(ctx, sp.Build.Image)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, digestTimeout)
	defer cancel()
	res, err := cli.DistributionInspect(ctx, sp.Build.Image, client.DistributionInspectOptions{EncodedRegistryAuth: auth})
	if err != nil {
		return "", err
	}
	return digestHex(res.Descriptor.Digest.String())
}

func digestHex(d string) (string, error) {
	hex, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hex) != 64 {
		return "", fmt.Errorf("unexpected image digest %q", d)
	}
	return hex, nil
}

func (d *deployRun) pullImage(ctx context.Context) error {
	s := d.s
	image := d.spec.Build.Image
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return err
	}
	rt, err := s.runtimeOf(ctx, d.spec.Run.Runtime)
	if err != nil {
		return err
	}
	cli, err := engine.APIOf(rt)
	if err != nil {
		return err
	}
	auth, cred, err := s.registryAuth(ctx, image)
	if err != nil {
		return err
	}
	if cred != nil {
		d.logf("Using credentials for %s", cred.Host)
	}
	pin := d.rel.CommitSha
	if pin != "" && d.rel.Ref != image {
		d.logf("The image changed to %s since the release was queued, pulling its tag", image)
		pin = ""
	}
	src := image
	if pin != "" {
		src = named.Name() + "@sha256:" + pin
	}
	unlock := s.lockPull(rt.Name() + " " + named.Name())
	defer unlock()
	before, err := repoRefs(ctx, cli, named)
	if err != nil {
		return err
	}
	d.logf("Pulling %s into %s", src, rt.Name())
	pctx, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	streamed, err := pull(pctx, cli, src, auth, d.logf)
	if err != nil {
		return timedOut(pctx, ctx, "the pull", pullTimeout, fmt.Errorf("pull %s: %w", src, err))
	}
	ins, err := cli.ImageInspect(ctx, src)
	if err != nil {
		return err
	}
	sha, err := pulledDigest(named, ins.RepoDigests, streamed, pin)
	if err != nil {
		return err
	}
	d.rel.CommitSha = sha
	if err := s.deps.Store.Q.SetAppReleaseCommit(ctx, db.SetAppReleaseCommitParams{CommitSha: sha, Ref: image, ID: d.rel.ID}); err != nil {
		return err
	}
	d.logf("Image %s@sha256:%s", image, sha)
	tag := fmt.Sprintf("ingrest-app/%s:%d-%s", d.app.Name, d.rel.Seq, short(sha))
	if _, err := cli.ImageTag(ctx, client.ImageTagOptions{Source: ins.ID, Target: tag}); err != nil {
		return fmt.Errorf("tag %s: %w", tag, err)
	}
	if d.rel.Image, err = loadedImage(ctx, cli, tag); err != nil {
		return err
	}
	if err := s.deps.Store.Q.SetAppReleaseArtifact(ctx, db.SetAppReleaseArtifactParams{Image: d.rel.Image, ID: d.rel.ID}); err != nil {
		return err
	}
	for _, ref := range slices.Concat(ins.RepoTags, ins.RepoDigests) {
		n, err := reference.ParseNormalizedNamed(ref)
		if err != nil || n.Name() != named.Name() || before[n.String()] {
			continue
		}
		if _, err := cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			d.logf("warning: could not untag %s: %v", ref, err)
		}
	}
	return nil
}

func (s *Service) lockPull(key string) func() {
	v, _ := s.pullLocks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func repoRefs(ctx context.Context, cli *client.Client, named reference.Named) (map[string]bool, error) {
	res, err := cli.ImageList(ctx, client.ImageListOptions{Filters: client.Filters{}.Add("reference", reference.FamiliarName(named))})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, img := range res.Items {
		for _, ref := range slices.Concat(img.RepoTags, img.RepoDigests) {
			if n, err := reference.ParseNormalizedNamed(ref); err == nil {
				out[n.String()] = true
			}
		}
	}
	return out, nil
}

func pulledDigest(named reference.Named, repoDigests []string, streamed, pin string) (string, error) {
	var found []string
	for _, rd := range repoDigests {
		n, err := reference.ParseNormalizedNamed(rd)
		if err != nil || n.Name() != named.Name() {
			continue
		}
		if dg, ok := n.(reference.Digested); ok {
			if hex, err := digestHex(dg.Digest().String()); err == nil {
				found = append(found, hex)
			}
		}
	}
	switch {
	case pin != "":
		if pin != streamed && !slices.Contains(found, pin) {
			return "", fmt.Errorf("the pulled image does not carry the pinned digest sha256:%s", pin)
		}
		return pin, nil
	case streamed != "":
		return streamed, nil
	case len(found) == 1:
		return found[0], nil
	}
	return "", fmt.Errorf("the registry gave no digest for %s", reference.FamiliarString(named))
}

func pull(ctx context.Context, cli *client.Client, ref, auth string, logf func(string, ...any)) (string, error) {
	var digest string
	err := engine.RetryPull(ctx, logf, func() error {
		var err error
		digest, err = pullOnce(ctx, cli, ref, auth, logf)
		return err
	})
	return digest, err
}

func pullOnce(ctx context.Context, cli *client.Client, ref, auth string, logf func(string, ...any)) (string, error) {
	res, err := cli.ImagePull(ctx, ref, client.ImagePullOptions{RegistryAuth: auth})
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Close() }()
	digest := ""
	for m, err := range res.JSONMessages(ctx) {
		if err != nil {
			return "", err
		}
		if m.Error != nil {
			return "", errors.New(m.Error.Message)
		}
		if v, ok := strings.CutPrefix(m.Status, "Digest: "); ok {
			if hex, err := digestHex(strings.TrimSpace(v)); err == nil {
				digest = hex
			}
		}
		if m.ID == "" && m.Status != "" {
			logf("%s", m.Status)
		}
	}
	return digest, nil
}
