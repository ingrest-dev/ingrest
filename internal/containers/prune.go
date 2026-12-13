package containers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	PruneContainers = "containers"
	PruneDangling   = "dangling"
	PruneImages     = "images"
	PruneNetworks   = "networks"
	PruneBuildCache = "build_cache"
	PruneVolumes    = "volumes"
)

var pruneOrder = []string{PruneContainers, PruneDangling, PruneImages, PruneNetworks, PruneBuildCache, PruneVolumes}

type PruneObject struct {
	Runtime string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Size    int64  `json:"size" doc:"Bytes; -1 when unknown"`
	Spec    string `json:"-"`
	swap    string
	refs    []string
}

type PruneCategory struct {
	Key       string        `json:"key" enum:"containers,dangling,images,networks,build_cache,volumes"`
	Count     int           `json:"count"`
	Size      int64         `json:"size" doc:"Bytes that would be freed, as far as the runtime reports it"`
	Items     []PruneObject `json:"items"`
	Young     int           `json:"young" doc:"Objects kept because they are younger than the age guard"`
	Protected int           `json:"protected" doc:"Volumes kept because a backup set includes them"`
}

type PruneOptions struct {
	MinAge *time.Duration
}

type PruneResult struct {
	Removed int      `json:"removed"`
	Freed   int64    `json:"freed"`
	Errors  []string `json:"errors"`
}

func newPruneCategories() map[string]*PruneCategory {
	cats := map[string]*PruneCategory{}
	for _, k := range pruneOrder {
		cats[k] = &PruneCategory{Key: k, Items: []PruneObject{}}
	}
	return cats
}

type pruneScan struct {
	s          *Service
	age        time.Duration
	cutoff     time.Time
	backed     map[string][]string
	noBackup   bool
	swaps      map[string]bool
	cats       map[string]*PruneCategory
	warns      []string
	cacheWarns []string
}

func (s *Service) openSwaps(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if s.deps.Store == nil {
		return out, nil
	}
	rows, err := s.deps.Store.Q.ListContainerSwaps(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID], out[r.OldID] = true, true
	}
	return out, nil
}

func (s *Service) heldImage(kind string, refs []string) bool {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	return s.heldImageLocked(kind, refs)
}

func (s *Service) heldImageLocked(kind string, refs []string) bool {
	for _, t := range refs {
		if s.held[checkKey(kind, t)] > 0 {
			return true
		}
		if n, err := NormalizeImage(t); err == nil && s.held[checkKey(kind, n)] > 0 {
			return true
		}
	}
	return false
}

func (p *pruneScan) young(key string, t time.Time) bool {
	if p.age <= 0 || t.IsZero() || t.Before(p.cutoff) {
		return false
	}
	p.cats[key].Young++
	return true
}

func (p *pruneScan) add(key string, o PruneObject) {
	c := p.cats[key]
	c.Items = append(c.Items, o)
	c.Count++
	if o.Size > 0 {
		c.Size += o.Size
	}
}

func (s *Service) PrunePreview(ctx context.Context, opts PruneOptions) ([]PruneCategory, error) {
	ctx, cancel := context.WithTimeout(ctx, listWait)
	defer cancel()
	cats, _, err := s.prunePreview(ctx, opts)
	return cats, err
}

func (s *Service) prunePreview(ctx context.Context, opts PruneOptions) ([]PruneCategory, []string, error) {
	cats, warns, cacheWarns, err := s.pruneScanAll(ctx, opts)
	return cats, append(warns, cacheWarns...), err
}

func (s *Service) pruneScanAll(ctx context.Context, opts PruneOptions) ([]PruneCategory, []string, []string, error) {
	age := s.minAge(ctx)
	if opts.MinAge != nil {
		age = *opts.MinAge
	}
	cutoff := s.now().Add(-age)
	backed, berr := s.backupSets(ctx)
	swaps, err := s.openSwaps(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open container updates cannot be read: %w", err)
	}
	total := len(s.runtimes(ctx))
	scans := make([]*pruneScan, total)
	errs := s.eachHandle(ctx, func(ctx context.Context, i int, h handle) error {
		scan := &pruneScan{s: s, age: age, cutoff: cutoff, backed: backed, noBackup: berr != nil, swaps: swaps, cats: newPruneCategories()}
		if err := scan.runtime(ctx, h); err != nil {
			return err
		}
		if i < total {
			scans[i] = scan
		}
		return nil
	})
	if total > 0 && len(errs) >= total {
		return nil, nil, nil, errors.Join(errs...)
	}
	warns := errorTexts(errs)
	if berr != nil {
		warns = append(warns, "volumes are left out because backup sets cannot be read: "+berr.Error())
	}
	var cacheWarns []string
	cats := newPruneCategories()
	for _, scan := range scans {
		if scan == nil {
			continue
		}
		warns = append(warns, scan.warns...)
		cacheWarns = append(cacheWarns, scan.cacheWarns...)
		for k, c := range scan.cats {
			merged := cats[k]
			merged.Items = append(merged.Items, c.Items...)
			merged.Count += c.Count
			merged.Size += c.Size
			merged.Young += c.Young
			merged.Protected += c.Protected
		}
	}
	out := make([]PruneCategory, 0, len(pruneOrder))
	for _, k := range pruneOrder {
		c := cats[k]
		slices.SortFunc(c.Items, func(a, b PruneObject) int { return cmp.Or(cmp.Compare(b.Size, a.Size), cmp.Compare(a.Name, b.Name)) })
		out = append(out, *c)
	}
	return out, warns, cacheWarns, nil
}

func (p *pruneScan) runtime(ctx context.Context, h handle) error {
	u, err := p.s.usage(ctx, h, true)
	if err != nil {
		return err
	}
	p.containers(ctx, h, u)
	if err := p.images(ctx, h, u); err != nil {
		return err
	}
	if err := p.networks(ctx, h, u); err != nil {
		return err
	}
	if !p.noBackup {
		if err := p.volumes(ctx, h, u); err != nil {
			return err
		}
	}
	if err := p.buildCache(ctx, h); err != nil {
		p.cacheWarns = append(p.cacheWarns, fmt.Sprintf("%s: build cache is left out: %v", h.rt.Name(), err))
	}
	return nil
}

func keptContainer(c container.Summary, ref ContainerRef, swaps map[string]bool) bool {
	switch {
	case ref.System, c.State == "running", c.State == "paused", c.State == "restarting":
		return true
	case strings.Contains(ref.Name, backupMarker):
		return true
	}
	return swaps[c.ID] || swaps[c.Labels[labelSwap]]
}

func (p *pruneScan) containers(ctx context.Context, h handle, u usage) {
	for _, c := range u.containers {
		ref := refOf(c)
		if keptContainer(c, ref, p.swaps) {
			continue
		}
		if p.age > 0 && p.young(PruneContainers, p.s.stoppedAt(ctx, h, c.ID, c.Created)) {
			continue
		}
		p.add(PruneContainers, PruneObject{Runtime: h.rt.Name(), ID: c.ID, Name: ref.Name, Size: c.SizeRw, Spec: c.Labels[LabelSpec], swap: c.Labels[labelSwap]})
	}
}

func (p *pruneScan) images(ctx context.Context, h handle, u usage) error {
	s, kind := p.s, h.rt.Name()
	images, err := h.cli.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return err
	}
	system, err := s.systemImageIDs(ctx, h)
	if err != nil {
		return err
	}
	all, err := h.cli.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return err
	}
	parents := map[string]bool{}
	for _, im := range all.Items {
		if im.ParentID != "" {
			parents[im.ParentID] = true
		}
	}
	for _, im := range images.Items {
		if len(u.images[im.ID]) > 0 || parents[im.ID] || system[im.ID] || im.Labels[LabelSystem] == "true" {
			continue
		}
		tags := slices.DeleteFunc(slices.Clone(im.RepoTags), func(t string) bool { return t == "<none>:<none>" })
		refs := slices.Concat(tags, im.RepoDigests)
		if slices.ContainsFunc(tags, releaseImage) || s.heldImage(kind, append(slices.Clip(refs), im.ID)) {
			continue
		}
		key, name := PruneImages, strings.Join(tags, ", ")
		if len(tags) == 0 {
			key, name = PruneDangling, shortID(im.ID)
		}
		if p.young(key, imageTime(ctx, h, im.ID, im.Created, p.age)) {
			continue
		}
		p.add(key, PruneObject{Runtime: kind, ID: im.ID, Name: name, Size: im.Size, refs: refs})
	}
	return nil
}

func (p *pruneScan) networks(ctx context.Context, h handle, u usage) error {
	networks, err := h.cli.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return err
	}
	for _, n := range networks.Items {
		if defaultNetworks[n.Name] || n.Labels[LabelSystem] == "true" || len(u.networks[n.Name]) > 0 {
			continue
		}
		if p.young(PruneNetworks, n.Created) {
			continue
		}
		p.add(PruneNetworks, PruneObject{Runtime: h.rt.Name(), ID: n.ID, Name: n.Name, Size: -1})
	}
	return nil
}

func (p *pruneScan) buildCache(ctx context.Context, h handle) error {
	du, err := h.cli.DiskUsage(ctx, client.DiskUsageOptions{BuildCache: true, Verbose: true})
	if err != nil {
		return err
	}
	var size int64
	n := 0
	for _, r := range du.BuildCache.Items {
		if r.InUse || r.Shared {
			continue
		}
		used := r.CreatedAt
		if r.LastUsedAt != nil {
			used = *r.LastUsedAt
		}
		if p.young(PruneBuildCache, used) {
			continue
		}
		size += r.Size
		n++
	}
	if n > 0 {
		p.add(PruneBuildCache, PruneObject{Runtime: h.rt.Name(), ID: "build-cache", Name: fmt.Sprintf("%d records", n), Size: size})
	}
	return nil
}

func (p *pruneScan) volumes(ctx context.Context, h handle, u usage) error {
	kind := h.rt.Name()
	volumes, err := h.cli.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return err
	}
	sizes := p.s.volumeSizes(ctx, h)
	for _, v := range volumes.Items {
		if v.Labels[LabelSystem] == "true" || len(u.volumes[v.Name]) > 0 {
			continue
		}
		if len(p.backed[kind+"/"+v.Name]) > 0 {
			p.cats[PruneVolumes].Protected++
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, v.CreatedAt); err == nil && p.young(PruneVolumes, t) {
			continue
		}
		size, ok := sizes[v.Name]
		if !ok {
			size = -1
		}
		p.add(PruneVolumes, PruneObject{Runtime: kind, ID: v.Name, Name: v.Name, Size: size})
	}
	return nil
}

func imageTime(ctx context.Context, h handle, id string, created int64, age time.Duration) time.Time {
	t := time.Unix(created, 0)
	if age <= 0 {
		return t
	}
	res, err := h.cli.ImageInspect(ctx, id)
	switch {
	case err != nil:
		return time.Now()
	case res.Metadata.LastTagTime.After(t):
		return res.Metadata.LastTagTime
	}
	return t
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

func (s *Service) stoppedAt(ctx context.Context, h handle, id string, created int64) time.Time {
	t := time.Unix(created, 0)
	res, err := h.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return time.Now()
	}
	if res.Container.State == nil {
		return t
	}
	if f, err := time.Parse(time.RFC3339Nano, res.Container.State.FinishedAt); err == nil && f.After(t) {
		return f
	}
	return t
}

const (
	JobPrune  = "containers.prune"
	pruneLock = "containers:prune"
)

type PruneParams struct {
	Categories  []string `json:"categories"`
	MinAgeHours int      `json:"min_age_hours"`
}

func (p PruneParams) options() PruneOptions {
	return prunePreviewIn{MinAgeHours: p.MinAgeHours}.options()
}

func (s *Service) submitPrune(ctx context.Context, runner *jobs.Runner, p PruneParams) (*api.Accepted, error) {
	opts := p.options()
	if _, err := s.pruneAge(ctx, p.Categories, &opts); err != nil {
		return nil, apiErr(err)
	}
	return runner.Accept(ctx, jobs.Spec{Kind: JobPrune, Target: "prune", LockKey: pruneLock, Params: p, Actor: auth.ActorOf(ctx)})
}

func (s *Service) RunPrune(ctx context.Context, run *jobs.Run, p PruneParams) (PruneResult, error) {
	run.Logf("Removing unused %s", strings.Join(p.Categories, ", "))
	res, err := s.Prune(ctx, p.Categories, p.options())
	for _, e := range res.Errors {
		run.Logf("%s", e)
	}
	run.Logf("Removed %d objects, freed %d bytes", res.Removed, res.Freed)
	return res, err
}

func (s *Service) Prune(ctx context.Context, keys []string, opts PruneOptions) (PruneResult, error) {
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()
	res := PruneResult{Errors: []string{}}
	age, err := s.pruneAge(ctx, keys, &opts)
	if err != nil {
		return res, err
	}
	plan, warns, cacheWarns, err := s.pruneScanAll(ctx, opts)
	if err != nil {
		return res, err
	}
	res.Errors = append(res.Errors, warns...)
	if slices.Contains(keys, PruneBuildCache) {
		res.Errors = append(res.Errors, cacheWarns...)
	}
	handles := map[string]handle{}
	for _, h := range s.runtimes(ctx) {
		handles[h.rt.Name()] = h
	}
	for _, cat := range plan {
		if !slices.Contains(keys, cat.Key) {
			continue
		}
		for _, o := range cat.Items {
			h, ok := handles[o.Runtime]
			if !ok {
				continue
			}
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			freed, err := s.pruneItem(ctx, h, cat.Key, o, age)
			switch {
			case errors.Is(err, errHeld):
				continue
			case errors.Is(err, errSwapsUnread), err != nil && ctx.Err() != nil:
				return res, err
			case errors.Is(err, context.DeadlineExceeded):
				res.Errors = append(res.Errors, fmt.Sprintf("%s %s: %v; the rest was skipped", o.Runtime, o.Name, err))
				return res, nil
			case err != nil:
				res.Errors = append(res.Errors, fmt.Sprintf("%s %s: %v", o.Runtime, o.Name, err))
				continue
			}
			res.Removed++
			res.Freed += freed
		}
	}
	return res, nil
}

func (s *Service) pruneAge(ctx context.Context, keys []string, opts *PruneOptions) (time.Duration, error) {
	for _, k := range keys {
		if !slices.Contains(pruneOrder, k) {
			return 0, invalid("categories", "unknown category %q", k)
		}
	}
	age := s.minAge(ctx)
	if opts.MinAge != nil {
		age = *opts.MinAge
	}
	opts.MinAge = &age
	if slices.Contains(keys, PruneVolumes) {
		if _, err := s.backupSets(ctx); err != nil {
			return 0, fmt.Errorf("volumes in backup sets cannot be told apart: %w", err)
		}
	}
	return age, nil
}

var errSwapsUnread = errors.New("open container updates cannot be read")

func (s *Service) pruneItem(ctx context.Context, h handle, key string, o PruneObject, age time.Duration) (int64, error) {
	if key != PruneContainers {
		return s.pruneHeld(ctx, h, key, o, age)
	}
	swaps, err := s.openSwaps(ctx)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errSwapsUnread, err)
	}
	if swaps[o.ID] || swaps[o.swap] {
		return 0, errHeld
	}
	freed, err := s.pruneHeld(ctx, h, key, o, age)
	if err == nil {
		s.forget(o.ID)
		s.removed(ctx, h, o.Name, o.Spec)
	}
	return freed, err
}

var errHeld = errors.New("held by an update")

func (s *Service) pruneHeld(ctx context.Context, h handle, key string, o PruneObject, age time.Duration) (int64, error) {
	if key != PruneImages && key != PruneDangling {
		return pruneOne(ctx, h, key, o, age)
	}
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if s.heldImageLocked(o.Runtime, append(slices.Clip(o.refs), o.ID)) {
		return 0, errHeld
	}
	return pruneOne(ctx, h, key, o, age)
}

func pruneWait(key string) time.Duration {
	switch key {
	case PruneContainers, PruneNetworks:
		return mutateWait
	case PruneBuildCache:
		return pruneCacheWait
	}
	return removeTimeout
}

func pruneOne(ctx context.Context, h handle, key string, o PruneObject, age time.Duration) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, pruneWait(key))
	defer cancel()
	size := max(o.Size, 0)
	var err error
	switch key {
	case PruneContainers:
		_, err = h.cli.ContainerRemove(ctx, o.ID, client.ContainerRemoveOptions{})
	case PruneDangling, PruneImages:
		err = removeImageRefs(ctx, h, o)
	case PruneNetworks:
		_, err = h.cli.NetworkRemove(ctx, o.ID, client.NetworkRemoveOptions{})
	case PruneVolumes:
		_, err = h.cli.VolumeRemove(ctx, o.ID, client.VolumeRemoveOptions{})
	case PruneBuildCache:
		var r client.BuildCachePruneResult
		opts := client.BuildCachePruneOptions{All: true}
		if age > 0 {
			opts.Filters = client.Filters{}.Add("until", age.String())
		}
		r, err = h.cli.BuildCachePrune(ctx, opts)
		size = int64(min(r.Report.SpaceReclaimed, math.MaxInt64))
	}
	if err != nil {
		return 0, runtimeErr(err)
	}
	return size, nil
}

func removeImageRefs(ctx context.Context, h handle, o PruneObject) error {
	opts := client.ImageRemoveOptions{PruneChildren: true}
	for _, ref := range o.refs {
		if strings.Contains(ref, "@") {
			continue
		}
		cur, err := h.cli.ImageInspect(ctx, ref)
		switch {
		case cerrdefs.IsNotFound(err):
			continue
		case err != nil:
			return err
		case cur.ID != o.ID:
			return fmt.Errorf("%s now points to another image", ref)
		}
		if _, err := h.cli.ImageRemove(ctx, ref, opts); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
	}
	_, err := h.cli.ImageRemove(ctx, o.ID, opts)
	if cerrdefs.IsNotFound(err) && len(o.refs) > 0 {
		return nil
	}
	return err
}

func (s *Service) systemImageIDs(ctx context.Context, h handle) (map[string]bool, error) {
	ids := map[string]bool{}
	if s.deps.SystemImages == nil {
		return ids, nil
	}
	for _, ref := range s.deps.SystemImages(ctx) {
		ins, err := h.cli.ImageInspect(ctx, ref)
		switch {
		case err == nil:
			ids[ins.ID] = true
		case !cerrdefs.IsNotFound(err):
			return nil, err
		}
	}
	return ids, nil
}

func releaseImage(tag string) bool {
	return strings.HasPrefix(strings.TrimPrefix(tag, "docker.io/"), "ingrest-app/")
}
