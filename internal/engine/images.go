package engine

import (
	"context"
	"strings"

	"github.com/moby/moby/client"
)

type SystemImage struct {
	Name    string
	Ref     string
	ImageID string
	Digests []string
	Known   bool
}

func SystemImages(ctx context.Context, rt Runtime, label string) ([]SystemImage, error) {
	cli, err := APIOf(rt)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	res, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", label+"=true")})
	if err != nil {
		return nil, err
	}
	out := make([]SystemImage, 0, len(res.Items))
	for _, c := range res.Items {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		si := SystemImage{Name: name, Ref: c.Image, ImageID: c.ImageID}
		if ins, err := cli.ImageInspect(ctx, c.ImageID); err == nil {
			si.Digests, si.Known = ins.RepoDigests, true
		}
		out = append(out, si)
	}
	return out, nil
}

func PinnedDigest(ref string) string {
	_, d, ok := strings.Cut(ref, "@")
	if !ok || !strings.HasPrefix(d, "sha256:") {
		return ""
	}
	return d
}

func RunsPinned(si SystemImage) bool {
	want := PinnedDigest(si.Ref)
	if want == "" || !si.Known {
		return true
	}
	for _, d := range si.Digests {
		if PinnedDigest(d) == want {
			return true
		}
	}
	return false
}
