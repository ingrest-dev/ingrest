package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func composeRoot(src string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode || doc.Content[0].Style&yaml.FlowStyle != 0 || len(doc.Content[0].Content) == 0 {
		return nil, errors.New("the compose file is not a block mapping")
	}
	return doc.Content[0], nil
}

func yamlName(name string) string {
	var v any
	if yaml.Unmarshal([]byte(name), &v) == nil {
		if s, ok := v.(string); ok && s == name {
			return name
		}
	}
	return `"` + name + `"`
}

func lineStart(src string, line int) int { return offsetOf(src, line, 1) }

func lineEnd(src string, off int) int {
	if i := strings.IndexByte(src[off:], '\n'); i >= 0 {
		return off + i
	}
	return len(src)
}

func setProjectName(src, name string) (string, error) {
	out, err := writeProjectName(src, name)
	if err != nil {
		return "", err
	}
	if root, err := composeRoot(out); err != nil || mapValue(root, "name") == nil || mapValue(root, "name").Value != name {
		return "", errors.New("name: could not be written to the compose file")
	}
	return out, nil
}

func writeProjectName(src, name string) (string, error) {
	root, err := composeRoot(src)
	if err != nil {
		return "", err
	}
	if v := mapValue(root, "name"); v != nil {
		quote := ""
		switch {
		case v.Kind != yaml.ScalarNode || v.Anchor != "":
			return "", errors.New("the name: of the compose file uses an unsupported YAML style")
		case v.Style == yaml.DoubleQuotedStyle:
			quote = `"`
		case v.Style == yaml.SingleQuotedStyle:
			quote = "'"
		case v.Style != 0:
			return "", errors.New("the name: of the compose file uses an unsupported YAML style")
		}
		old := quote + v.Value + quote
		off := offsetOf(src, v.Line, v.Column)
		if off < 0 || !strings.HasPrefix(src[off:], old) {
			return "", errors.New("the name: of the compose file could not be located")
		}
		return src[:off] + yamlName(name) + src[off+len(old):], nil
	}
	first := root.Content[0]
	off := lineStart(src, first.Line)
	if first.Column != 1 || off < 0 {
		return "", errors.New("the compose file is indented: add name: by hand")
	}
	return src[:off] + "name: " + yamlName(name) + "\n" + src[off:], nil
}

func volumeEntry(root *yaml.Node, key string) (*yaml.Node, *yaml.Node, *yaml.Node) {
	vols := mapValue(root, "volumes")
	if vols == nil || vols.Kind != yaml.MappingNode {
		return nil, nil, nil
	}
	for i := 0; i+1 < len(vols.Content); i += 2 {
		if vols.Content[i].Value == key {
			return vols, vols.Content[i], vols.Content[i+1]
		}
	}
	return vols, nil, nil
}

func pinVolume(src, key, name string) (string, error) {
	out, err := writeVolumeName(src, key, name)
	if err != nil {
		return "", err
	}
	if root, err := composeRoot(out); err == nil {
		if _, _, v := volumeEntry(root, key); v != nil && mapValue(v, "name") != nil && mapValue(v, "name").Value == name || out == src {
			return out, nil
		}
	}
	return "", fmt.Errorf("volume %s: pin its name by hand (name: %s)", key, name)
}

func writeVolumeName(src, key, name string) (string, error) {
	root, err := composeRoot(src)
	if err != nil {
		return "", err
	}
	volsKey := root.Content[slices.IndexFunc(root.Content, func(n *yaml.Node) bool { return n.Value == "volumes" })]
	vols, k, v := volumeEntry(root, key)
	switch {
	case k == nil:
		return "", fmt.Errorf("volume %s is not in the compose file", key)
	case vols.Style&yaml.FlowStyle != 0 || v.Kind == yaml.AliasNode || v.Anchor != "" || k.Line == 0:
		return "", fmt.Errorf("volume %s: pin its name by hand (name: %s)", key, name)
	case mapValue(v, "name") != nil:
		return src, nil
	}
	pin := "name: " + yamlName(name)
	if v.Kind == yaml.MappingNode && v.Style&yaml.FlowStyle == 0 && len(v.Content) > 0 {
		c := v.Content[0]
		off := lineStart(src, c.Line)
		if off < 0 || c.Line <= k.Line {
			return "", fmt.Errorf("volume %s: pin its name by hand (name: %s)", key, name)
		}
		return src[:off] + strings.Repeat(" ", c.Column-1) + pin + "\n" + src[off:], nil
	}
	empty := v.Kind == yaml.ScalarNode && v.Tag == "!!null" || v.Kind == yaml.MappingNode && len(v.Content) == 0
	if !empty || v.Line != 0 && v.Line != k.Line {
		return "", fmt.Errorf("volume %s: pin its name by hand (name: %s)", key, name)
	}
	start := offsetOf(src, k.Line, k.Column)
	if start < 0 {
		return "", fmt.Errorf("volume %s: pin its name by hand (name: %s)", key, name)
	}
	end := lineEnd(src, start)
	colon := strings.IndexByte(src[start:end], ':')
	if colon < 0 {
		return "", fmt.Errorf("volume %s: pin its name by hand (name: %s)", key, name)
	}
	step := max(k.Column-volsKey.Column, 2)
	head := src[:start+colon+1]
	if c := cmpComment(k, v); c != "" {
		head += " " + c
	}
	return head + "\n" + strings.Repeat(" ", k.Column-1+step) + pin + src[end:], nil
}

func cmpComment(nodes ...*yaml.Node) string {
	for _, n := range nodes {
		if n.LineComment != "" {
			return n.LineComment
		}
	}
	return ""
}

func envSetsProject(content string) bool {
	for line := range strings.Lines(content) {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if strings.HasPrefix(line, "COMPOSE_PROJECT_NAME=") || strings.HasPrefix(line, "COMPOSE_PROJECT_NAME ") {
			return true
		}
	}
	return false
}

type separation struct {
	row       db.Stack
	cur, next StackBundle
	old       []StackContainer
	nets      []string
	services  []string
	theirs    map[string]bool
	clash     bool
	out       StackSeparation
}

func (s *Service) separation(ctx context.Context, row db.Stack) (*separation, error) {
	if row.Project == "" || row.Project == row.Name {
		if dirs, joint := s.jointDirs(ctx, row); joint {
			return nil, jointErr(row, dirs)
		}
		return nil, invalid("project", "stack %s already runs under a compose project of its own", row.Name)
	}
	prs, err := s.projects(ctx)
	if err != nil {
		return nil, err
	}
	if dirs := prs.dirs(row.Runtime, row.Name); len(dirs) > 0 {
		return nil, invalid("project", "compose project %s already runs from %s: rename the stack first", row.Name, strings.Join(dirs, ", "))
	}
	rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID != row.ID && projectOf(r) == row.Name {
			return nil, invalid("project", "stack %s already uses compose project %s", r.Name, row.Name)
		}
	}
	cur, err := s.readBundle(row)
	if err != nil {
		return nil, err
	}
	st := setupOf(row)
	p, err := loadBundle(ctx, row.Project, row.Dir, st, cur)
	if err != nil {
		return nil, err
	}
	sp := &separation{row: row, cur: cur, next: cur.clone(), services: slices.Sorted(maps.Keys(p.Services))}
	sp.out = StackSeparation{Project: row.Project, Name: row.Name, Volumes: []string{}, Notes: []string{}}
	main := -1
	for i, f := range cur.Files {
		switch {
		case f.Kind == KindEnv && envSetsProject(f.Content):
			return nil, invalid("project", "%s sets COMPOSE_PROJECT_NAME: change it there to %s by hand", f.Path, row.Name)
		case f.Kind != KindCompose:
			continue
		case main < 0:
			main = i
		default:
			if root, err := composeRoot(f.Content); err == nil && mapValue(root, "name") != nil {
				return nil, invalid("project", "%s sets name: change it there to %s by hand", f.Path, row.Name)
			}
		}
	}
	if main < 0 {
		return nil, errors.New("the stack has no compose file")
	}
	if sp.next.Files[main].Content, err = setProjectName(cur.Files[main].Content, row.Name); err != nil {
		return nil, invalid("project", "%s: %v", cur.Files[main].Path, err)
	}
	api, err := s.api(ctx, row.Runtime)
	if err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(p.Volumes)) {
		v := p.Volumes[key]
		if bool(v.External) || v.Name == "" {
			continue
		}
		if _, err := api.VolumeInspect(ctx, v.Name, client.VolumeInspectOptions{}); cerrdefs.IsNotFound(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		at := -1
		for i, f := range sp.next.Files {
			if f.Kind != KindCompose {
				continue
			}
			if root, err := composeRoot(f.Content); err == nil {
				if _, k, _ := volumeEntry(root, key); k != nil {
					at = i
					break
				}
			}
		}
		if at < 0 {
			return nil, invalid("project", "volume %s is not declared in the compose files: pin its name %s by hand", key, v.Name)
		}
		pinned, err := pinVolume(sp.next.Files[at].Content, key, v.Name)
		if err != nil {
			return nil, invalid("project", "%s: %v", sp.next.Files[at].Path, err)
		}
		if pinned != sp.next.Files[at].Content {
			sp.next.Files[at].Content = pinned
			sp.out.Volumes = append(sp.out.Volumes, v.Name)
		}
	}
	if _, err := loadBundle(ctx, row.Name, row.Dir, st, sp.next); err != nil {
		return nil, invalid("project", "the edited compose files do not load: %v", err)
	}
	for i, f := range sp.next.Files {
		if f.Kind == KindCompose {
			d, _ := diffText(f.Path, cur.Files[i].Content, f.Content)
			sp.out.Diff += d
		}
	}
	if pr := prs.forRow(row); pr != nil {
		sp.old = pr.containers
	}
	theirs := map[string]bool{}
	sp.theirs = theirs
	for _, dir := range prs.others(row.Runtime, row.Project, row.Dir) {
		pr := prs.of(row.Runtime, row.Project, dir)
		for n := range pr.services {
			if slices.Contains(sp.services, n) {
				sp.clash = true
			}
		}
		for _, c := range pr.containers {
			for _, n := range c.nets {
				theirs[n] = true
			}
		}
	}
	var names []string
	for _, c := range sp.old {
		names = append(names, c.Name)
		for _, n := range c.nets {
			if strings.HasPrefix(n, row.Project+"_") && !slices.Contains(sp.nets, n) {
				sp.nets = append(sp.nets, n)
			}
		}
	}
	slices.Sort(sp.nets)
	note := func(format string, args ...any) { sp.out.Notes = append(sp.out.Notes, fmt.Sprintf(format, args...)) }
	if len(names) > 0 {
		note("The containers of %s (%s) are removed and created again under compose project %s: the stack restarts once and container names change.", row.Dir, strings.Join(names, ", "), row.Name)
	}
	for _, n := range sp.nets {
		if theirs[n] {
			note("Network %s is shared with containers from other directories of compose project %s: after the separation the stack joins %s_%s and no longer reaches them over it.", n, row.Project, row.Name, strings.TrimPrefix(n, row.Project+"_"))
		}
	}
	if len(sp.out.Volumes) > 0 {
		note("Named volumes keep their data: the compose file names them explicitly (%s).", strings.Join(sp.out.Volumes, ", "))
	}
	if err := s.allApplied(ctx, row.ID); err != nil {
		note("The files have changes that are not running yet: the separation starts them.")
	}
	note("Docker Compose run by hand in %s uses project %s as well: name: is in %s.", row.Dir, row.Name, cur.Files[main].Path)
	return sp, nil
}

func (s *Service) api(ctx context.Context, runtime string) (client.APIClient, error) {
	rt, err := s.runtime(ctx, runtime)
	if err != nil {
		return nil, err
	}
	p, ok := rt.(engine.APIProvider)
	if !ok {
		return nil, errors.New("the runtime has no API")
	}
	return p.API(), nil
}

func (s *Service) Separation(ctx context.Context, id string) (*StackSeparation, error) {
	row, err := s.fresh(ctx, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sp, err := s.separation(ctx, row)
	if err != nil {
		return nil, err
	}
	return &sp.out, nil
}

func (s *Service) CheckSeparate(ctx context.Context, id string) error {
	_, err := s.Separation(ctx, id)
	return err
}

func (s *Service) RunSeparate(ctx context.Context, out io.Writer, p JobParams, actor string) error {
	row, err := s.fresh(ctx, p.StackID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	sp, err := s.separation(ctx, row)
	var vid string
	if err == nil {
		vid, err = s.commitSeparation(ctx, row, sp.cur, sp.next, "", actor, fmt.Sprintf("separate from compose project %s", row.Project))
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, n := range sp.out.Notes {
		_, _ = fmt.Fprintln(out, n)
	}
	own := row
	own.Project = ""
	err = s.removeContainers(ctx, out, row.Runtime, sp.old)
	if err == nil {
		s.prepareVolumes(ctx, out, own)
		err = s.compose(ctx, own, out, "up", "--detach", "--remove-orphans", "--pull", "missing")
	}
	if err == nil {
		if serr := s.setStatus(vid, "applied"); serr != nil {
			_, _ = fmt.Fprintf(out, "Warning: the stack version status is not saved: %v\n", serr)
		}
		s.dropNetworks(ctx, out, row.Runtime, sp.nets, sp.theirs)
		_, _ = fmt.Fprintf(out, "Stack %s runs under compose project %s now\n", row.Name, row.Name)
		return nil
	}
	_ = s.setStatus(vid, "failed")
	_, _ = fmt.Fprintf(out, "The separation failed: %v\nRolling back to compose project %s\n", err, row.Project)
	return errors.Join(err, s.undoSeparation(ctx, out, sp, own, actor))
}

func (s *Service) commitSeparation(ctx context.Context, row db.Stack, cur, next StackBundle, project, actor, note string) (string, error) {
	if err := s.writeBundle(row, next); err != nil {
		return "", err
	}
	var vid string
	err := s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		var err error
		if vid, err = s.record(ctx, q, row.ID, next, actor, note, "pending"); err != nil {
			return err
		}
		return q.SetStackProject(ctx, db.SetStackProjectParams{Project: project, UpdatedAt: store.Now(), ID: row.ID})
	})
	if err != nil {
		if rerr := s.writeBundle(row, cur); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return "", err
	}
	return vid, nil
}

func (s *Service) undoSeparation(ctx context.Context, out io.Writer, sp *separation, own db.Stack, actor string) error {
	ctx = context.WithoutCancel(ctx)
	if err := s.compose(ctx, own, out, "down", "--remove-orphans"); err != nil {
		_, _ = fmt.Fprintf(out, "Warning: removing the new containers failed: %v\n", err)
	}
	s.mu.Lock()
	now, err := s.readBundle(sp.row)
	var rid string
	switch {
	case err != nil:
	case now.hash() != sp.next.hash():
		err = fmt.Errorf("%w: restore %s from its versions", ErrChanged, sp.row.Name)
	default:
		rid, err = s.commitSeparation(ctx, sp.row, now, sp.cur, sp.row.Project, actor, "restore after a failed separation")
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if sp.clash {
		_ = s.setStatus(rid, "saved")
		return fmt.Errorf("a service of %s also runs from another directory of compose project %s: start the stack by hand with docker compose up -d in %s", sp.row.Dir, sp.row.Project, sp.row.Dir)
	}
	err = s.compose(ctx, sp.row, out, append([]string{"up", "--detach", "--pull", "missing"}, sp.services...)...)
	status := "applied"
	if err != nil {
		status = "failed"
	}
	_ = s.setStatus(rid, status)
	return err
}

func (s *Service) removeContainers(ctx context.Context, out io.Writer, runtime string, list []StackContainer) error {
	if len(list) == 0 {
		return nil
	}
	api, err := s.api(ctx, runtime)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range list {
		_, _ = fmt.Fprintf(out, "Removing %s\n", c.Name)
		if _, err := api.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil && !cerrdefs.IsNotFound(err) && !cerrdefs.IsNotModified(err) {
			_, _ = fmt.Fprintf(out, "stop %s: %v\n", c.Name, err)
		}
		if _, err := api.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("remove %s: %w", c.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) dropNetworks(ctx context.Context, out io.Writer, runtime string, nets []string, theirs map[string]bool) {
	if len(nets) == 0 {
		return
	}
	api, err := s.api(ctx, runtime)
	if err != nil {
		return
	}
	for _, n := range nets {
		if theirs[n] {
			continue
		}
		if _, err := api.NetworkRemove(ctx, n, client.NetworkRemoveOptions{}); err == nil {
			_, _ = fmt.Fprintf(out, "Removed network %s\n", n)
		} else if !cerrdefs.IsNotFound(err) {
			_, _ = fmt.Fprintf(out, "Network %s stays: %v\n", n, err)
		}
	}
}
