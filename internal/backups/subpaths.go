package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const maxSubpaths = 100

func normalizeSubpaths(items []string, subs map[string][]string) (map[string][]string, error) {
	if len(subs) == 0 {
		return nil, nil
	}
	out := map[string][]string{}
	for key, list := range subs {
		if !slices.Contains(items, key) {
			return nil, invalid("subpaths", "%s is not among the items", key)
		}
		if !strings.HasPrefix(key, SourcePath+":") && !strings.HasPrefix(key, SourceVolume+":") {
			return nil, invalid("subpaths", "only folders and volumes restore single paths")
		}
		if len(list) > maxSubpaths {
			return nil, invalid("subpaths", "up to %d paths per item", maxSubpaths)
		}
		clean := slices.Clone(list)
		slices.Sort(clean)
		var kept []string
		for _, p := range slices.Compact(clean) {
			if err := validSub("subpaths", p); err != nil {
				return nil, err
			}
			if len(kept) > 0 && underAny(p, kept) {
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) > 0 {
			out[key] = kept
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

type spot struct {
	root string
	live string
	snap string
	tar  string
}

func (sp spot) sub(rel string) spot {
	return spot{root: sp.live, live: filepath.Join(sp.live, rel), snap: path.Join(sp.snap, rel), tar: path.Join(sp.tar, rel)}
}

func (sp spot) linkOnTheWay() error {
	if sp.root == "" {
		return nil
	}
	if fi, err := os.Lstat(sp.root); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a link: restore it whole, not single paths in it", sp.root)
	}
	rel, err := filepath.Rel(sp.root, sp.live)
	if err != nil {
		return err
	}
	cur := sp.root
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a link: restore the folder that holds it", cur)
		}
	}
	return nil
}

func itemSpot(it BackupItem, live string) spot {
	if it.Kind == SourceVolume {
		return spot{live: live, snap: it.Paths[0]}
	}
	return spot{live: live, snap: it.Paths[0], tar: stripRoot(it.Paths[0])}
}

func itemSpots(it BackupItem, live string, subs []string) []spot {
	root := itemSpot(it, live)
	if len(subs) == 0 {
		return []spot{root}
	}
	out := make([]spot, 0, len(subs))
	for _, sub := range subs {
		out = append(out, root.sub(sub))
	}
	return out
}

func (s *Service) snapshotNodes(ctx context.Context, t target, snapshot string, paths []string) (map[string]lsNode, error) {
	var out bytes.Buffer
	if err := s.restic(ctx, t.repo, &out, discard{}, append([]string{"ls", "--json", "--no-lock", snapshot}, paths...)...); err != nil {
		return nil, err
	}
	found := map[string]lsNode{}
	for line := range bytes.Lines(out.Bytes()) {
		var n lsNode
		if json.Unmarshal(line, &n) == nil && n.Type != "" && slices.Contains(paths, n.Path) {
			found[n.Path] = n
		}
	}
	return found, nil
}

var errKeptKey = errors.New("the panel master key stays as it is: leave it out")

func (s *Service) holdsKey(p string) bool {
	if s.deps.MasterKey == "" {
		return false
	}
	fi, err := os.Lstat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	key, err := os.Stat(s.deps.MasterKey)
	return err == nil && os.SameFile(fi, key)
}

func (s *Service) archiveSpots(ctx context.Context, log Logger, t target, snapshot string, it BackupItem, spots []spot) error {
	unchanged := func(err error) error { return fmt.Errorf("%w; %w", err, errUnchanged) }
	base, rootTar := spots[0].root, itemSpot(it, "").tar
	picks := make([]string, 0, len(spots))
	lives := make([]string, 0, len(spots))
	for _, sp := range spots {
		if err := sp.linkOnTheWay(); err != nil {
			return unchanged(err)
		}
		if s.holdsKey(sp.live) {
			return unchanged(fmt.Errorf("%s: %w", sp.live, errKeptKey))
		}
		if why := s.spotProblem(sp.live); why != "" {
			return unchanged(errors.New(why))
		}
		picks = append(picks, strings.TrimPrefix(strings.TrimPrefix(sp.tar, rootTar), "/"))
		lives = append(lives, sp.live)
	}
	if err := foreignLinkIn(base); err != nil {
		return unchanged(err)
	}
	pin, root, err := pinRoot(base)
	if err != nil {
		return unchanged(err)
	}
	defer func() { _ = pin.Close() }()
	defer func() { _ = root.Close() }()
	if err := s.fenced(t, it, pin); err != nil {
		return unchanged(err)
	}
	keep, err := s.keepLive(ctx, t, lives...)
	if err != nil {
		return unchanged(err)
	}
	r, err := openItem(ctx, t.obj, t.set, snapshot, it)
	if err != nil {
		return unchanged(err)
	}
	defer r.Close()
	log.Logf("Restoring %s", strings.Join(lives, ", "))
	started := false
	picked := map[string]bool{}
	o := extractOpts{strip: rootTar, pick: picks, picked: picked, keep: keep, log: log}
	o.before = func() error {
		started = true
		return nil
	}
	o.enter = func(p string) error {
		if fi, err := root.Lstat(p); err == nil && fi.IsDir() {
			return clearIn(root, p, keep)
		}
		return nil
	}
	err = extractIn(ctx, r, root, o)
	var missing []string
	for i, p := range picks {
		if !picked[p] {
			missing = append(missing, lives[i])
		}
	}
	switch {
	case err != nil && !started:
		return unchanged(fmt.Errorf("read %s: %w", it.Label, err))
	case err != nil:
		return pin.named(err)
	case len(missing) == len(picks):
		return unchanged(notInSnapshot(missing))
	}
	return notInSnapshot(missing)
}
