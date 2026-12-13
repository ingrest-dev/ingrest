package compose

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const (
	LabelNumber  = "com.docker.compose.container-number"
	LabelReplace = "com.docker.compose.replace"
	labelProject = "com.docker.compose.project"
	labelService = "com.docker.compose.service"
	labelWorkdir = "com.docker.compose.project.working_dir"
)

var (
	recreateName  = regexp.MustCompile(`^([0-9a-f]{12})_(.+)$`)
	leftoverGrace = 30 * time.Second
	defaultStop   = 10 * time.Second
)

type leftover struct {
	c         container.Summary
	name      string
	orig      string
	confirmed bool
	ready     time.Time
}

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

func DropInterrupted(ctx context.Context, out io.Writer, rt engine.Runtime, project, dir string, stops map[string]time.Duration) {
	dropInterrupted(ctx, out, rt, project, dir, stops, true)
}

func CleanInterrupted(ctx context.Context, out io.Writer, rt engine.Runtime, project, dir string, stops map[string]time.Duration) {
	dropInterrupted(ctx, out, rt, project, dir, stops, false)
}

func dropInterrupted(ctx context.Context, out io.Writer, rt engine.Runtime, project, dir string, stops map[string]time.Duration, wait bool) {
	api, err := engine.APIOf(rt)
	if err != nil {
		return
	}
	found, byName, err := findLeftovers(ctx, api, project, dir, stops)
	if err != nil {
		_, _ = fmt.Fprintf(out, "Could not check for leftovers of an interrupted apply: %v\n", err)
		return
	}
	if len(found) == 0 {
		return
	}
	if left := time.Until(slices.MaxFunc(found, func(a, b leftover) int { return a.ready.Compare(b.ready) }).ready); left > 0 && wait {
		_, _ = fmt.Fprintf(out, "Waiting %s: another compose run may still be replacing %s\n", left.Round(time.Second), found[0].name)
		select {
		case <-ctx.Done():
			return
		case <-time.After(left):
		}
		if found, byName, err = findLeftovers(ctx, api, project, dir, stops); err != nil {
			_, _ = fmt.Fprintf(out, "Could not check for leftovers of an interrupted apply: %v\n", err)
			return
		}
	}
	for _, l := range found {
		if time.Now().Before(l.ready) {
			continue
		}
		if o, ok := byName[l.orig]; ok {
			if !l.confirmed && !strings.HasPrefix(o.ID, l.name[:12]) {
				continue
			}
			if o.Labels[labelService] != l.c.Labels[labelService] || o.Labels[LabelNumber] != l.c.Labels[LabelNumber] {
				continue
			}
			_, _ = fmt.Fprintf(out, "Removing %s, left by an interrupted apply\n", l.name)
			if _, err := api.ContainerRemove(ctx, l.c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
				_, _ = fmt.Fprintf(out, "Could not remove %s: %v\n", l.name, err)
			}
			continue
		}
		if !l.confirmed {
			continue
		}
		_, _ = fmt.Fprintf(out, "Renaming %s back to %s, left by an interrupted apply\n", l.name, l.orig)
		if _, err := api.ContainerRename(ctx, l.c.ID, client.ContainerRenameOptions{NewName: l.orig}); err != nil {
			if !cerrdefs.IsNotFound(err) {
				_, _ = fmt.Fprintf(out, "Could not rename %s: %v\n", l.name, err)
			}
			continue
		}
		byName[l.orig] = l.c
	}
}

func findLeftovers(ctx context.Context, api *client.Client, project, dir string, stops map[string]time.Duration) ([]leftover, map[string]container.Summary, error) {
	res, err := api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", labelProject+"="+project)})
	if err != nil {
		return nil, nil, err
	}
	items := slices.SortedFunc(slices.Values(res.Items), func(a, b container.Summary) int { return cmp.Compare(b.Created, a.Created) })
	byName := map[string]container.Summary{}
	var found []leftover
	for _, c := range items {
		name := canonicalName(c)
		if name == "" {
			continue
		}
		byName[name] = c
		service := c.Labels[labelService]
		if c.State != container.StateCreated || service == "" {
			continue
		}
		if wd := c.Labels[labelWorkdir]; dir != "" && wd != "" && wd != dir {
			continue
		}
		m := recreateName.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		orig, replace := m[2], c.Labels[LabelReplace]
		confirmed := replace != "" && (replace == orig || project+"-"+replace == orig)
		stop := cmp.Or(stops[service], defaultStop)
		found = append(found, leftover{c: c, name: name, orig: orig, confirmed: confirmed, ready: time.Unix(c.Created, 0).Add(stop + leftoverGrace)})
	}
	return found, byName, nil
}
