package engine

import (
	"context"
	"fmt"
	"io"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

func RemoveUnusedImage(ctx context.Context, rt Runtime, ref string) (bool, error) {
	cli, err := APIOf(rt)
	if err != nil {
		return false, err
	}
	if repo, d, ok := strings.Cut(ref, "@"); ok {
		ref = RefRepo(repo) + "@" + d
	}
	_, err = cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{PruneChildren: true})
	switch {
	case cerrdefs.IsNotFound(err), cerrdefs.IsConflict(err):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

func Pull(ctx context.Context, rt Runtime, image string) error {
	ok, err := rt.ImageExists(ctx, image)
	if err != nil || ok {
		return err
	}
	if _, err := rt.PullImage(ctx, image, io.Discard); err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	return nil
}

func RunPulled(ctx context.Context, rt Runtime, spec ContainerSpec) (int, []byte, error) {
	if err := Pull(ctx, rt, spec.Image); err != nil {
		return 0, nil, err
	}
	return rt.RunOnce(ctx, spec)
}

func ImageVersion(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	name := ref[strings.LastIndex(ref, "/")+1:]
	_, tag, ok := strings.Cut(name, ":")
	if !ok {
		return ""
	}
	return strings.TrimPrefix(tag, "v")
}
