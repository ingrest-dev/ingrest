package stacks

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const labelNumber = "com.docker.compose.container-number"

var recreateName = regexp.MustCompile(`^[0-9a-f]{12}_(.+)$`)

func canonicalName(c container.Summary) string {
	for _, n := range c.Names {
		if strings.LastIndex(n, "/") == 0 {
			return n[1:]
		}
	}
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return ""
}

func dropInterrupted(ctx context.Context, out io.Writer, rt engine.Runtime, row db.Stack, named map[string]string) {
	p, ok := rt.(engine.APIProvider)
	if !ok {
		return
	}
	api := p.API()
	project := projectOf(row)
	res, err := api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelProject+"="+project)})
	if err != nil {
		_, _ = fmt.Fprintf(out, "Could not check for leftovers of an interrupted apply: %v\n", err)
		return
	}
	byName := map[string]container.Summary{}
	for _, c := range res.Items {
		if n := canonicalName(c); n != "" {
			byName[n] = c
		}
	}
	for _, c := range res.Items {
		service := c.Labels[LabelService]
		if c.State != container.StateCreated || service == "" {
			continue
		}
		if dir := c.Labels[LabelWorkdir]; dir != "" && dir != row.Dir {
			continue
		}
		name := canonicalName(c)
		m := recreateName.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		orig, number := m[1], c.Labels[labelNumber]
		if o, ok := byName[orig]; ok {
			if o.Labels[LabelService] != service || o.Labels[labelNumber] != number {
				continue
			}
			_, _ = fmt.Fprintf(out, "Removing %s, left by an interrupted apply\n", name)
			if _, err := api.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
				_, _ = fmt.Fprintf(out, "Could not remove %s: %v\n", name, err)
			}
			continue
		}
		if orig != project+"-"+service+"-"+number && (named[service] == "" || orig != named[service]) {
			continue
		}
		_, _ = fmt.Fprintf(out, "Renaming %s back to %s, left by an interrupted apply\n", name, orig)
		if _, err := api.ContainerRename(ctx, c.ID, client.ContainerRenameOptions{NewName: orig}); err != nil && !cerrdefs.IsNotFound(err) {
			_, _ = fmt.Fprintf(out, "Could not rename %s: %v\n", name, err)
			continue
		}
		byName[orig] = c
	}
}
