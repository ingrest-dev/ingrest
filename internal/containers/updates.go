package containers

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/crash"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	JobCheckUpdates = "containers.check-updates"
	JobUpdate       = "containers.update"

	checkEvery = 24 * time.Hour
)

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ContainerUpdateItem struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Runtime           string     `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Image             string     `json:"image"`
	Stack             string     `json:"stack,omitempty"`
	StackDir          string     `json:"stack_dir,omitempty" doc:"Working directory of the compose project"`
	Service           string     `json:"service,omitempty"`
	Status            string     `json:"status" enum:"current,update,pulled,pinned,local,unknown,error" doc:"update: the registry has a new digest or a newer tag the follow policy takes; pulled: the new image is local, the container still runs the old one; pinned: referenced by digest; local: built locally"`
	Kind              string     `json:"kind,omitempty" enum:"digest,tag,security" doc:"What the update changes when status is update or pulled: the digest of the same tag, the tag, or the tag to one that fixes vulnerabilities"`
	Tag               string     `json:"tag,omitempty" doc:"Tag the container runs"`
	TargetTag         string     `json:"target_tag,omitempty" doc:"Tag the update moves to when kind is tag"`
	NewestTag         string     `json:"newest_tag,omitempty" doc:"Newest tag of the same family within the major version, whether or not the follow policy takes it"`
	Skipped           []string   `json:"skipped,omitempty" doc:"Newer tags skipped after a failed update"`
	TagsError         string     `json:"tags_error,omitempty" doc:"Why the tag list could not be read"`
	TagNote           string     `json:"tag_note,omitempty" enum:"not_version,library,compose,unapplied" doc:"Why newer tags are not followed for this container: not_version: the tag is not a version like 1.2 or 1.2.3; library: the library catalog owns the tag; compose: the compose file sets the image in a way the panel cannot edit, such as a variable or a YAML anchor; unapplied: the stack has saved changes that are not applied yet"`
	SecurityFixes     int        `json:"security_fixes,omitempty" doc:"Fixable vulnerabilities at the gate severity that the security tag no longer has"`
	SecurityTag       string     `json:"security_tag,omitempty" doc:"Newer tag of the same major found to fix vulnerabilities of the running image"`
	SecurityCheckedAt *time.Time `json:"security_checked_at,omitempty"`
	SecurityError     string     `json:"security_error,omitempty"`
	LocalDigest       string     `json:"local_digest,omitempty"`
	RemoteDigest      string     `json:"remote_digest,omitempty"`
	Error             string     `json:"error,omitempty"`
	CheckedAt         *time.Time `json:"checked_at,omitempty"`
	When              string     `json:"when" enum:"notify,window" doc:"window: updated automatically in the nightly window"`
	Follow            string     `json:"follow" enum:"digest,security,patch,minor" doc:"digest: a new digest of the same tag; security: also a newer tag of the same major when a scan shows it fixes vulnerabilities; patch, minor: also newer tags of the same family up to that level, and security tags; a new major version is never taken"`
	Updatable         bool       `json:"updatable"`
	Reason            string     `json:"reason,omitempty" doc:"Why the container cannot be updated by the panel"`

	held    bool
	recheck bool
}

type ImageUpdateItem struct {
	Runtime      string    `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Image        string    `json:"image" doc:"Normalized reference, e.g. docker.io/library/nginx:1.29"`
	ImageID      string    `json:"image_id,omitempty" doc:"Local image the tag points to"`
	Status       string    `json:"status" enum:"current,update,error"`
	RemoteDigest string    `json:"remote_digest,omitempty"`
	Error        string    `json:"error,omitempty"`
	CheckedAt    time.Time `json:"checked_at"`
}

type UpdatesOverview struct {
	CheckedAt *time.Time            `json:"checked_at,omitempty"`
	Window    string                `json:"window" doc:"Server-local time window for automatic updates"`
	Items     []ContainerUpdateItem `json:"items"`
	Images    []ImageUpdateItem     `json:"images"`
	Warnings  []string              `json:"warnings,omitempty" doc:"Containers the check could not read; they are left out of the list and the window"`
}

type UpdateParams struct {
	ID       string `json:"id"`
	Runtime  string `json:"runtime,omitempty"`
	Snapshot bool   `json:"snapshot,omitempty"`
	Tag      string `json:"tag,omitempty"`
}

type updatePolicy struct {
	when, follow string
}

func (s *Service) policies(ctx context.Context) (map[string]updatePolicy, error) {
	out := map[string]updatePolicy{}
	if s.deps.Store == nil {
		return out, nil
	}
	pols, err := s.deps.Store.Q.ListUpdatePolicies(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, p := range pols {
		out[checkKey(p.Runtime, p.Name)] = updatePolicy{when: p.Policy, follow: cmp.Or(p.Follow, FollowDigest)}
	}
	return out, nil
}

func (s *Service) skips(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	if s.deps.Store == nil {
		return out, nil
	}
	rows, err := s.deps.Store.Q.ListImageSkips(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		k := checkKey(r.Runtime, r.Repo)
		out[k] = append(out[k], r.Tag)
	}
	return out, nil
}

type updTarget struct {
	h      handle
	ins    container.InspectResponse
	ref    reference.NamedTagged
	pinned bool
}

func (s *Service) window(ctx context.Context) relchan.Window {
	if s.deps.Window == nil {
		return relchan.MustWindow(relchan.DefaultWindow)
	}
	return s.deps.Window(ctx)
}

func parseTagged(image string) (reference.NamedTagged, bool, error) {
	if strings.HasPrefix(image, "sha256:") || hex64.MatchString(image) {
		return nil, false, errors.New("image id, not a reference")
	}
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return nil, false, err
	}
	if _, ok := named.(reference.Canonical); ok {
		return nil, true, nil
	}
	tagged, ok := reference.TagNameOnly(named).(reference.NamedTagged)
	if !ok {
		return nil, false, errors.New("not a tagged reference")
	}
	return tagged, false, nil
}

func (s *Service) updateTargets(ctx context.Context) ([]updTarget, []string, error) {
	var mu sync.Mutex
	var out []updTarget
	var warns []string
	total := len(s.runtimes(ctx))
	errs := s.eachHandle(ctx, func(ctx context.Context, _ int, h handle) error {
		ids, err := containerIDs(ctx, h)
		if err != nil {
			return err
		}
		found, ierrs := inspectAll(ctx, h, ids)
		mu.Lock()
		defer mu.Unlock()
		warns = append(warns, errorTexts(ierrs)...)
		for _, ins := range found {
			if ins.Config == nil || systemContainer(ins) {
				continue
			}
			t := updTarget{h: h, ins: ins}
			if ref, pinned, err := parseTagged(ins.Config.Image); err == nil {
				t.ref, t.pinned = ref, pinned
			}
			out = append(out, t)
		}
		return nil
	})
	if total > 0 && len(errs) >= total {
		return nil, nil, errors.Join(errs...)
	}
	warns = append(warns, errorTexts(errs)...)
	for _, w := range warns {
		slog.Warn("container update check skipped", "err", w)
	}
	return out, warns, nil
}

type digestCache struct {
	mu    sync.Mutex
	m     map[string]imageInfo
	limit time.Duration
}

type imageInfo struct {
	id      string
	digests []string
	ok      bool
}

func (c *digestCache) get(ctx context.Context, h handle, ref string) imageInfo {
	key := h.rt.Name() + "/" + ref
	c.mu.Lock()
	if v, ok := c.m[key]; ok {
		c.mu.Unlock()
		return v
	}
	c.mu.Unlock()
	var info imageInfo
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	if res, err := h.cli.ImageInspect(ctx, ref); err == nil {
		info = imageInfo{id: res.ID, ok: true}
		for _, d := range res.RepoDigests {
			if _, digest, ok := strings.Cut(d, "@"); ok && !slices.Contains(info.digests, digest) {
				info.digests = append(info.digests, digest)
			}
		}
	}
	c.mu.Lock()
	c.m[key] = info
	c.mu.Unlock()
	return info
}

func (s *Service) newDigestCache() *digestCache {
	return &digestCache{m: map[string]imageInfo{}, limit: s.limit()}
}

func (s *Service) updateBlock(ctx context.Context, kind string, t updTarget, digests []string) (string, string) {
	labels := t.ins.Config.Labels
	stack := labels[LabelProject]
	switch {
	case t.pinned:
		return "pinned", "the image is pinned by digest"
	case t.ref == nil:
		return "local", "the image reference cannot be resolved in a registry"
	case len(digests) == 0:
		return "local", "the image was built locally"
	case labels[LabelApp] != "":
		return "", ErrAppContainer.Error()
	case stack == "" && autoRemoved(t.ins):
		return "", ErrAutoRemove.Error()
	case stack != "":
		return "", s.stackBlock(ctx, stackRef(kind, labels))
	}
	return "", ""
}

func (s *Service) stackBlock(ctx context.Context, ref StackRef) string {
	if s.deps.StackManaged == nil {
		return notManaged
	}
	switch err := s.deps.StackManaged(ctx, ref); {
	case err == nil:
		return ""
	case errors.Is(err, ErrStackJoint):
		return err.Error()
	}
	return notManaged
}

const notManaged = "compose project is not managed by the panel; import the stack first"

func checkKey(runtime, image string) string { return runtime + "/" + image }

func (s *Service) Updates(ctx context.Context) (*UpdatesOverview, error) {
	targets, warns, err := s.updateTargets(ctx)
	if err != nil {
		return nil, err
	}
	w := s.window(ctx)
	out := &UpdatesOverview{Window: relchan.FormatClock(w.Start) + "–" + w.End(), Items: []ContainerUpdateItem{}, Images: []ImageUpdateItem{}, Warnings: warns}
	checks := map[string]db.ImageCheck{}
	policies, err := s.policies(ctx)
	if err != nil {
		return nil, err
	}
	skips, err := s.skips(ctx)
	if err != nil {
		return nil, err
	}
	if s.deps.Store != nil {
		rows, err := s.deps.Store.Q.ListImageChecks(ctx, store.LocalNode)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			checks[checkKey(r.Runtime, r.Image)] = r
			if out.CheckedAt == nil || r.CheckedAt.After(*out.CheckedAt) {
				at := r.CheckedAt
				out.CheckedAt = &at
			}
		}
	}
	cache := s.newDigestCache()
	images := map[string]bool{}
	for _, t := range targets {
		kind := t.h.rt.Name()
		name := strings.TrimPrefix(t.ins.Name, "/")
		labels := t.ins.Config.Labels
		it := ContainerUpdateItem{ID: t.ins.ID, Name: name, Runtime: kind, Image: t.ins.Config.Image, Stack: stackOf(labels[LabelProject]), StackDir: labels[LabelWorkdir], Service: labels[LabelService], When: "notify", Follow: FollowDigest, Updatable: true}
		if p, ok := policies[checkKey(kind, name)]; ok {
			it.When, it.Follow = p.when, p.follow
		}
		if t.ref != nil {
			it.Tag = t.ref.Tag()
		}
		own := cache.get(ctx, t.h, t.ins.Image)
		if len(own.digests) > 0 {
			it.LocalDigest = own.digests[0]
		}
		status, reason := s.updateBlock(ctx, kind, t, own.digests)
		if reason != "" {
			it.Status, it.Updatable, it.Reason = status, false, reason
		}
		if status == "" {
			chk, ok := checks[checkKey(kind, t.ref.String())]
			if !ok {
				it.Status = "unknown"
				out.Items = append(out.Items, it)
				images[checkKey(kind, t.ref.String())] = true
				continue
			}
			at := chk.CheckedAt
			it.CheckedAt = &at
			it.RemoteDigest = chk.RemoteDigest
			it.Status = updateStatus(ctx, cache, t, chk, own)
			if chk.Error != "" {
				it.Error = chk.Error
			}
			if it.Status == "update" || it.Status == "pulled" {
				it.Kind = "digest"
			}
			skipped := skips[checkKey(kind, t.ref.Name())]
			if chk.Error == "" {
				s.tagOffer(ctx, &it, t, chk, skipped)
			}
			if failed := digestKey(t.ref, chk.RemoteDigest); it.Kind == "digest" && slices.Contains(skipped, failed) {
				it.Skipped, it.held = append(it.Skipped, failed), true
			}
		}
		out.Items = append(out.Items, it)
		if t.ref != nil {
			images[checkKey(kind, t.ref.String())] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(checks)) {
		chk := checks[key]
		if !images[key] {
			continue
		}
		h, err := s.handle(ctx, chk.Runtime)
		if err != nil {
			continue
		}
		info := cache.get(ctx, h, chk.Image)
		im := ImageUpdateItem{Runtime: chk.Runtime, Image: chk.Image, ImageID: info.id, RemoteDigest: chk.RemoteDigest, Error: chk.Error, CheckedAt: chk.CheckedAt, Status: "update"}
		switch {
		case chk.Error != "":
			im.Status = "error"
		case slices.Contains(info.digests, chk.RemoteDigest):
			im.Status = "current"
		}
		out.Images = append(out.Images, im)
	}
	slices.SortFunc(out.Items, func(a, b ContainerUpdateItem) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func newerTags(chk db.ImageCheck) []string {
	var tags []string
	if chk.NewerTags != "" {
		_ = json.Unmarshal([]byte(chk.NewerTags), &tags)
	}
	return tags
}

const (
	noteNotVersion = "not_version"
	noteLibrary    = "library"
	noteCompose    = "compose"
	noteUnapplied  = "unapplied"
)

var (
	ErrStackUnapplied = errors.New("the stack has changes that are not applied")
	ErrStackChanged   = errors.New("the stack changed during the update")
	ErrStackJoint     = errors.New("the stack shares its compose project with other directories")
)

func digestKey(ref reference.NamedTagged, digest string) string {
	return ref.Tag() + "@" + shortID(digest)
}

func (s *Service) tagNote(ctx context.Context, kind string, t updTarget) string {
	switch {
	case t.ref == nil || t.pinned:
		return ""
	case !followable(t.ref.Tag()):
		return noteNotVersion
	}
	ref := stackRef(kind, t.ins.Config.Labels)
	switch {
	case ref.Project == "":
	case s.deps.StackLibrary != nil && s.deps.StackLibrary(ctx, ref):
		return noteLibrary
	case s.deps.StackCanTag != nil:
		err := s.deps.StackCanTag(ctx, ref, t.ins.Config.Labels[LabelService], t.ins.Config.Image, t.ref.Tag())
		if errors.Is(err, ErrStackUnapplied) {
			return noteUnapplied
		}
		if err != nil {
			return noteCompose
		}
	}
	return ""
}

func noteText(note, tag string) string {
	switch note {
	case noteLibrary:
		return "the library catalog owns the image tag; upgrade the app in Library"
	case noteCompose:
		return "the compose file sets the image in a way the panel cannot edit; change the tag in the stack"
	case noteUnapplied:
		return "the stack has changes that are not applied; apply the stack to get tag updates"
	}
	return "the tag " + tag + " is not a version like 1.2 or 1.2.3"
}

func (s *Service) tagOffer(ctx context.Context, it *ContainerUpdateItem, t updTarget, chk db.ImageCheck, skipped []string) {
	if it.Follow == FollowDigest {
		return
	}
	if it.TagNote = s.tagNote(ctx, it.Runtime, t); it.TagNote != "" {
		return
	}
	it.TagsError = chk.TagsError
	newer := newerTags(chk)
	for _, tag := range newer {
		if slices.Contains(skipped, tag) {
			it.Skipped = append(it.Skipped, tag)
		}
	}
	all := pickTags(t.ref.Tag(), newer, nil)
	it.NewestTag = all.Minor
	target := pickTags(t.ref.Tag(), newer, func(tag string) bool { return slices.Contains(skipped, tag) }).target(it.Follow)
	kind := "tag"
	if chk.SecurityCheckedAt.Valid {
		at := chk.SecurityCheckedAt.Time
		it.SecurityCheckedAt, it.SecurityError = &at, chk.SecurityError
	}
	if sec := chk.SecurityTag; sec != "" && chk.SecurityImage == t.ins.Image && !slices.Contains(skipped, sec) && newerTag(t.ref.Tag(), sec) {
		it.SecurityTag, it.SecurityFixes = sec, int(chk.SecurityFixes)
		if target == "" || !newerTag(sec, target) {
			target, kind = sec, "security"
		}
	}
	if target == "" || !it.Updatable {
		return
	}
	it.Status, it.Kind, it.TargetTag = "update", kind, target
}

func FailureConcerns(tag, target string) bool {
	if base, _, ok := strings.Cut(target, "@"); ok {
		return base == tag
	}
	return newerTag(tag, target)
}

func newerTag(cur, next string) bool {
	a, ok := parseTagVersion(cur)
	b, ok2 := parseTagVersion(next)
	return ok && ok2 && a.family(b) && b.compare(a) > 0
}

func updateStatus(ctx context.Context, cache *digestCache, t updTarget, chk db.ImageCheck, own imageInfo) string {
	switch {
	case chk.Error != "":
		return "error"
	case slices.Contains(own.digests, chk.RemoteDigest):
		return "current"
	}
	if tag := cache.get(ctx, t.h, t.ref.String()); tag.ok && tag.id != t.ins.Image && slices.Contains(tag.digests, chk.RemoteDigest) {
		return "pulled"
	}
	return "update"
}

func (s *Service) RunCheckUpdates(ctx context.Context, run *jobs.Run) (map[string]int, error) {
	targets, warns, err := s.updateTargets(ctx)
	if err != nil {
		return nil, err
	}
	logWarnings(run, "skipped", warns)
	policies, err := s.policies(ctx)
	if err != nil {
		return nil, err
	}
	skips, err := s.skips(ctx)
	if err != nil {
		return nil, err
	}
	type job struct {
		runtime string
		ref     reference.NamedTagged
		tags    bool
		sec     securityJob
	}
	seen := map[string]int{}
	var list []job
	cache := s.newDigestCache()
	for _, t := range targets {
		if t.ref == nil || t.pinned {
			continue
		}
		if len(cache.get(ctx, t.h, t.ins.Image).digests) == 0 {
			continue
		}
		kind := t.h.rt.Name()
		tags := policies[checkKey(kind, trimName(t.ins.Name))].follow
		follows := tags != "" && tags != FollowDigest && s.tagNote(ctx, kind, t) == ""
		key := checkKey(kind, t.ref.String())
		sec := securityJob{h: t.h, ref: t.ref, imageID: t.ins.Image}
		if i, ok := seen[key]; ok {
			if follows && (!list[i].tags || cache.get(ctx, t.h, t.ref.String()).id == t.ins.Image) {
				list[i].sec = sec
			}
			list[i].tags = list[i].tags || follows
			continue
		}
		seen[key] = len(list)
		list = append(list, job{runtime: kind, ref: t.ref, tags: follows, sec: sec})
	}
	run.Logf("Checking %d images", len(list))
	result := map[string]int{"checked": 0, "updates": 0, "errors": 0}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	now := store.Now()
	for _, j := range list {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer crash.Recover("containers.check-updates", nil)
			dctx := ctx
			if engine.UserOf(j.runtime) != "" {
				dctx = publicOnly(ctx)
			}
			digest, err := s.reg.Digest(dctx, j.ref)
			var newer []string
			var tagsErr error
			if j.tags && err == nil {
				newer, tagsErr = s.newerTags(dctx, j.ref, skips[checkKey(j.runtime, j.ref.Name())])
			}
			if ctx.Err() != nil {
				return
			}
			row := db.UpsertImageCheckParams{NodeID: store.LocalNode, Runtime: j.runtime, Image: j.ref.String(), RemoteDigest: digest, CheckedAt: now}
			if len(newer) > 0 {
				b, _ := json.Marshal(newer)
				row.NewerTags = string(b)
			}
			if tagsErr != nil {
				row.TagsError = tagsErr.Error()
			}
			name := reference.FamiliarString(j.ref)
			if err != nil {
				row.Error = err.Error()
				run.Logf("%s (%s): %v", name, j.runtime, err)
			} else {
				run.Logf("%s (%s): %s", name, j.runtime, shortID(digest))
			}
			if tagsErr != nil {
				run.Logf("%s (%s) tags: %v", name, j.runtime, tagsErr)
			} else if j.tags {
				run.Logf("%s (%s): %d newer tags", name, j.runtime, len(newer))
			}
			if s.deps.Store != nil {
				if err := s.deps.Store.Q.UpsertImageCheck(context.WithoutCancel(ctx), row); err != nil {
					run.Logf("save %s: %v", name, err)
				}
			}
			mu.Lock()
			result["checked"]++
			if err != nil {
				result["errors"]++
			}
			run.Progress(result["checked"] * 100 / max(1, len(list)))
			mu.Unlock()
		}()
	}
	wg.Wait()
	var secList []securityJob
	for _, j := range list {
		if j.tags {
			secList = append(secList, j.sec)
		}
	}
	s.checkSecurity(ctx, run, secList)
	if s.deps.Store != nil {
		if err := s.deps.Store.Q.PruneImageChecks(ctx, db.PruneImageChecksParams{NodeID: store.LocalNode, CheckedAt: now.Add(-30 * 24 * time.Hour)}); err != nil {
			run.Logf("prune old checks: %v", err)
		}
		if err := s.deps.Store.Q.PruneImageSkips(ctx, db.PruneImageSkipsParams{NodeID: store.LocalNode, CreatedAt: now.Add(-30 * 24 * time.Hour)}); err != nil {
			run.Logf("prune old skips: %v", err)
		}
	}
	result["updates"] = s.countUpdates(ctx, run)
	run.Logf("Done: %d checked, %d containers with updates, %d errors", result["checked"], result["updates"], result["errors"])
	s.updatesChanged()
	return result, nil
}

func (s *Service) StoredPolicy(ctx context.Context, id string) (string, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return "", err
	}
	pols, err := s.policies(ctx)
	if err != nil {
		return "", err
	}
	return pols[checkKey(h.rt.Name(), strings.TrimPrefix(ins.Name, "/"))].when, nil
}

func (s *Service) SetPolicy(ctx context.Context, id, when, follow string) (*ContainerUpdateItem, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, err
	}
	if systemContainer(ins) {
		return nil, ErrSystem
	}
	if s.deps.Store == nil {
		return nil, errors.New("store is not configured")
	}
	kind, name := h.rt.Name(), strings.TrimPrefix(ins.Name, "/")
	follow = cmp.Or(follow, FollowDigest)
	pols, err := s.policies(ctx)
	if err != nil {
		return nil, err
	}
	before := cmp.Or(pols[checkKey(kind, name)].follow, FollowDigest)
	if when == "notify" && follow == FollowDigest {
		err = s.deps.Store.Q.DeleteUpdatePolicy(ctx, db.DeleteUpdatePolicyParams{NodeID: store.LocalNode, Runtime: kind, Name: name})
	} else {
		err = s.deps.Store.Q.UpsertUpdatePolicy(ctx, db.UpsertUpdatePolicyParams{NodeID: store.LocalNode, Runtime: kind, Name: name, Policy: when, Follow: follow, UpdatedAt: store.Now()})
	}
	if err != nil {
		return nil, err
	}
	s.updatesChanged()
	return &ContainerUpdateItem{ID: ins.ID, Name: name, Runtime: kind, When: when, Follow: follow, recheck: follow != before && follow != FollowDigest}, nil
}

func (s *Service) CheckUpdate(ctx context.Context, id string) (string, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return "", err
	}
	if ins.Config == nil {
		return "", ErrNotFound
	}
	if systemContainer(ins) {
		return "", ErrSystem
	}
	if err := s.notSwapping(ctx, ins); err != nil {
		return "", err
	}
	t := updTarget{h: h, ins: ins}
	if ref, pinned, err := parseTagged(ins.Config.Image); err == nil {
		t.ref, t.pinned = ref, pinned
	}
	own := s.newDigestCache().get(ctx, h, ins.Image)
	if _, reason := s.updateBlock(ctx, h.rt.Name(), t, own.digests); reason != "" {
		return "", &RuntimeError{Err: errors.New(reason)}
	}
	return trimName(ins.Name), nil
}

func (s *Service) RunUpdate(ctx context.Context, run *jobs.Run, p UpdateParams) error {
	ctx = withRuntime(ctx, p.Runtime)
	h, ins, err := s.find(ctx, p.ID)
	if err != nil {
		return err
	}
	if _, err := s.CheckUpdate(ctx, ins.ID); err != nil {
		return err
	}
	kind, name := h.rt.Name(), trimName(ins.Name)
	ref, _, err := parseTagged(ins.Config.Image)
	if err != nil {
		return err
	}
	target := ref
	if p.Tag != "" {
		if target, err = s.tagRef(ctx, kind, ins, p.Tag); err != nil {
			return err
		}
		run.Logf("Moving %s from tag %s to %s", name, ref.Tag(), p.Tag)
	}
	defer s.hold(kind, target.String())()
	defer s.hold(kind, ins.Image)()
	defer s.updatesChanged()
	_, settle, err := s.markTag(ctx, h, target.String())
	if err != nil {
		return err
	}
	defer settle()
	pulled, err := s.Pull(ctx, run, PullParams{Image: target.String(), Runtime: kind})
	if err != nil {
		return err
	}
	failKey, previous := p.Tag, pulled.Previous
	if p.Tag == "" {
		failKey, previous = "", ins.Image
		if pulled.Digest != "" {
			failKey = digestKey(ref, pulled.Digest)
		}
	}
	failed := func(err error) error {
		if failKey == "" || !newImageFailed(err) || !s.recordFailure(ctx, run, kind, ref, failKey, err) {
			return err
		}
		if p.Tag != "" {
			run.Logf("Tag %s is skipped from now on; a newer tag is offered after the next check", p.Tag)
		} else {
			run.Logf("The nightly window skips %s from now on; update by hand to retry", failKey)
		}
		return err
	}
	done := func() error {
		if failKey != "" {
			s.clearFailure(ctx, run, kind, ref, failKey)
		}
		return nil
	}
	check := func() error {
		if s.deps.CheckImage == nil {
			return nil
		}
		err := s.deps.CheckImage(ctx, run.Logf, kind, target.String(), name)
		if err != nil {
			restoreTag(ctx, run, h, target.String(), previous)
			return failed(err)
		}
		return nil
	}
	tag, err := h.cli.ImageInspect(ctx, target.String())
	if err != nil {
		return runtimeErr(err)
	}
	if p.Tag == "" && tag.ID == ins.Image {
		run.Logf("%s already runs the latest image", name)
		return done()
	}
	if project := ins.Config.Labels[LabelProject]; project != "" {
		if err := check(); err != nil {
			return err
		}
		if err := s.snapshot(ctx, run, p, kind, ins); err != nil {
			return err
		}
		if err := s.updateService(ctx, run, h, ins, ref, p.Tag, previous); err != nil {
			return failed(err)
		}
		return done()
	}
	if err := check(); err != nil {
		return err
	}
	if err := s.snapshot(ctx, run, p, kind, ins); err != nil {
		return err
	}
	base, err := imageBase(ctx, h, ins.Image)
	if err != nil {
		return err
	}
	fresh, err := h.cli.ContainerInspect(ctx, ins.ID, client.ContainerInspectOptions{})
	if err != nil {
		return runtimeErr(err)
	}
	ins = fresh.Container
	opts := cloneOptions(ins, base, imageRef(reference.FamiliarString(target)))
	running := ins.State != nil && ins.State.Running
	var spec *db.ContainerSpec
	if p.Tag != "" {
		if spec, err = s.retagSpec(ctx, ins, ref, target); err != nil {
			return err
		}
	}
	if _, err = s.replace(ctx, run, h, ins, opts, running, spec, s.waitUpdated); err != nil {
		return replaceFailed(ctx, run, h, p.Tag == "", target.String(), previous, err, failed)
	}
	run.Logf("Updated %s to %s", opts.Name, shortID(tag.ID))
	return done()
}

func replaceFailed(ctx context.Context, run *jobs.Run, h handle, sameTag bool, image, previous string, err error, failed func(error) error) error {
	if errors.Is(err, errUnrecorded) {
		return err
	}
	if sameTag {
		restoreTag(ctx, run, h, image, previous)
	}
	return failed(err)
}

func (s *Service) retagSpec(ctx context.Context, ins container.InspectResponse, ref, target reference.NamedTagged) (*db.ContainerSpec, error) {
	id := ins.Config.Labels[LabelSpec]
	if id == "" || s.deps.Store == nil {
		return nil, nil
	}
	rec, err := s.deps.Store.Q.GetContainerSpec(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f ContainerForm
	if err := json.Unmarshal([]byte(rec.Spec), &f); err != nil {
		return nil, err
	}
	if named, err := reference.ParseNormalizedNamed(f.Image); err == nil && named.Name() == ref.Name() && strings.HasSuffix(f.Image, ":"+ref.Tag()) {
		f.Image = strings.TrimSuffix(f.Image, ref.Tag()) + target.Tag()
	} else {
		f.Image = reference.FamiliarString(target)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	rec.Spec = string(b)
	return &rec, nil
}

func (s *Service) updateService(ctx context.Context, run *jobs.Run, h handle, ins container.InspectResponse, ref reference.NamedTagged, newTag, previous string) error {
	sref, svc := stackRef(h.rt.Name(), ins.Config.Labels), ins.Config.Labels[LabelService]
	project := sref.Project
	verify := func() error {
		if ins.State == nil || !ins.State.Running {
			return nil
		}
		return s.verifyService(ctx, h, sref, svc)
	}
	if newTag != "" {
		if s.deps.StackRetag == nil {
			return errors.New("stack tag updates are not configured")
		}
		undo, err := s.deps.StackRetag(ctx, run, sref, svc, ins.Config.Image, ref.Tag(), newTag, run.Actor())
		if undo == nil {
			return err
		}
		if err == nil {
			err = verify()
		} else {
			err = startFailed(err)
		}
		if err != nil {
			run.Logf("Rolling back: %v", err)
			if uerr := undo(context.WithoutCancel(ctx)); uerr != nil {
				run.Logf("Rollback failed: %v", uerr)
				if !errors.Is(uerr, ErrStackChanged) {
					err = notTheImage(err)
				}
				err = fmt.Errorf("%w; rollback failed: %w", err, uerr)
			}
			return err
		}
		run.Logf("Updated service %s of stack %s to %s", svc, project, newTag)
		return nil
	}
	run.Logf("Recreating service %s of stack %s", svc, project)
	err := s.deps.StackUpdate(ctx, run, sref, svc)
	if errors.Is(err, ErrStackUnapplied) {
		restoreTag(ctx, run, h, ref.String(), previous)
		return notTheImage(err)
	}
	if err == nil {
		err = verify()
	} else {
		err = startFailed(err)
	}
	if err == nil {
		return nil
	}
	run.Logf("Rolling back: %v", err)
	if !restoreTag(ctx, run, h, ref.String(), previous) {
		return fmt.Errorf("%w; rollback failed: the tag %s was not moved back", notTheImage(err), ref.String())
	}
	if uerr := s.deps.StackUpdate(context.WithoutCancel(ctx), run, sref, svc); uerr != nil {
		run.Logf("Rollback failed: %v", uerr)
		err = fmt.Errorf("%w; rollback failed: %w", notTheImage(err), uerr)
	}
	return err
}

func (s *Service) verifyService(ctx context.Context, h handle, ref StackRef, svc string) error {
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelProject+"="+ref.Project, LabelService+"="+svc, labelOneoff+"=False")})
	if err != nil {
		return runtimeErr(err)
	}
	if ref.Dir != "" {
		res.Items = slices.DeleteFunc(res.Items, func(c container.Summary) bool { return c.Labels[LabelWorkdir] != ref.Dir })
	}
	if len(res.Items) == 0 {
		return verifyFailed("service %s has no container after the update", svc)
	}
	for _, c := range res.Items {
		if err := s.waitUpdated(ctx, h, c.ID); err != nil {
			return fmt.Errorf("%s: %w", trimName(firstName(c.Names)), err)
		}
	}
	return nil
}

func firstName(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func (s *Service) tagRef(ctx context.Context, kind string, ins container.InspectResponse, tag string) (reference.NamedTagged, error) {
	ref, _, err := parseTagged(ins.Config.Image)
	if err != nil {
		return nil, &RuntimeError{Err: err}
	}
	if note := s.tagNote(ctx, kind, updTarget{ins: ins, ref: ref}); note != "" {
		return nil, &RuntimeError{Err: errors.New(noteText(note, ref.Tag()))}
	}
	cur, _ := parseTagVersion(ref.Tag())
	next, ok := parseTagVersion(tag)
	switch {
	case !ok || !cur.family(next):
		return nil, &RuntimeError{Err: fmt.Errorf("tag %s is not in the family of %s within the same major version", tag, ref.Tag())}
	case next.compare(cur) <= 0:
		return nil, &RuntimeError{Err: fmt.Errorf("tag %s is not newer than %s", tag, ref.Tag())}
	}
	return reference.WithTag(ref, tag)
}

func logWarnings(run *jobs.Run, what string, warns []string) {
	for _, w := range warns {
		run.Logf("Warning: %s %s", what, w)
	}
}

func (s *Service) countUpdates(ctx context.Context, run *jobs.Run) int {
	ov, err := s.Updates(ctx)
	if err != nil {
		run.Logf("Warning: the update list is not read back: %v", err)
		return 0
	}
	n := 0
	for _, it := range ov.Items {
		if it.Status == "update" || it.Status == "pulled" {
			n++
		}
	}
	return n
}

func (s *Service) offeredTag(ctx context.Context, id string) (string, error) {
	ov, err := s.Updates(ctx)
	if err != nil {
		return "", err
	}
	for _, it := range ov.Items {
		if it.ID == id && it.Kind != "digest" && it.TargetTag != "" {
			return it.TargetTag, nil
		}
	}
	return "", nil
}

func (s *Service) clearFailure(ctx context.Context, run *jobs.Run, kind string, ref reference.NamedTagged, target string) {
	if s.deps.Store == nil {
		return
	}
	if err := s.deps.Store.Q.DeleteImageSkip(context.WithoutCancel(ctx), db.DeleteImageSkipParams{NodeID: store.LocalNode, Runtime: kind, Repo: ref.Name(), Tag: target}); err != nil {
		run.Logf("Warning: the earlier failure of %s is not cleared: %v", target, err)
	}
}

func (s *Service) lockFor(ctx context.Context, kind, name string, ref StackRef) string {
	if ref.Project != "" && s.deps.StackID != nil {
		if id, ok := s.deps.StackID(ctx, ref); ok {
			return "stack:" + id
		}
	}
	return containerLock(kind, name)
}

type FailedUpdate struct {
	Runtime string
	Repo    string
	Target  string
	Reason  string
}

func (s *Service) FailedUpdates(ctx context.Context, since time.Time) ([]FailedUpdate, error) {
	if s.deps.Store == nil {
		return nil, nil
	}
	rows, err := s.deps.Store.Q.ListImageSkips(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	var out []FailedUpdate
	for _, r := range rows {
		if !r.CreatedAt.Before(since) {
			out = append(out, FailedUpdate{Runtime: r.Runtime, Repo: r.Repo, Target: r.Tag, Reason: r.Reason})
		}
	}
	return out, nil
}

func (s *Service) recordFailure(ctx context.Context, run *jobs.Run, kind string, ref reference.NamedTagged, target string, cause error) bool {
	if s.deps.Store == nil {
		return false
	}
	reason := textx.Cut(cause.Error(), 500)
	err := s.deps.Store.Q.AddImageSkip(context.WithoutCancel(ctx), db.AddImageSkipParams{NodeID: store.LocalNode, Runtime: kind, Repo: ref.Name(), Tag: target, Reason: reason, CreatedAt: store.Now()})
	if err != nil {
		run.Logf("Warning: the failed update to %s is not recorded: %v", target, err)
		return false
	}
	return true
}

func (s *Service) snapshot(ctx context.Context, run *jobs.Run, p UpdateParams, kind string, ins container.InspectResponse) error {
	if !p.Snapshot || s.deps.Snapshot == nil {
		return nil
	}
	var names []string
	for _, m := range ins.Mounts {
		if m.Type == mount.TypeVolume && m.Name != "" {
			names = append(names, m.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return s.deps.Snapshot(ctx, run, "update:"+strings.TrimPrefix(ins.Name, "/"), kind, names)
}

func cloneOptions(ins container.InspectResponse, base *container.Config, image string) client.ContainerCreateOptions {
	cfg := *ins.Config
	cfg.Image = image
	cfg.Labels = maps.Clone(cfg.Labels)
	cfg.Volumes = maps.Clone(cfg.Volumes)
	cfg.ExposedPorts = maps.Clone(cfg.ExposedPorts)
	if len(ins.ID) >= 12 && cfg.Hostname == ins.ID[:12] {
		cfg.Hostname = ""
	}
	cfg.Env = slices.DeleteFunc(slices.Clone(cfg.Env), func(kv string) bool {
		return base != nil && slices.Contains(base.Env, kv)
	})
	if base != nil {
		if slices.Equal(cfg.Cmd, base.Cmd) {
			cfg.Cmd = nil
		}
		if slices.Equal(cfg.Entrypoint, base.Entrypoint) {
			cfg.Entrypoint = nil
		}
		if cfg.WorkingDir == base.WorkingDir {
			cfg.WorkingDir = ""
		}
		if cfg.User == base.User {
			cfg.User = ""
		}
		if reflect.DeepEqual(cfg.Healthcheck, base.Healthcheck) {
			cfg.Healthcheck = nil
		}
		labels := map[string]string{}
		for k, v := range cfg.Labels {
			if bv, ok := base.Labels[k]; !ok || bv != v {
				labels[k] = v
			}
		}
		cfg.Labels = labels
		ports := network.PortSet{}
		for p := range cfg.ExposedPorts {
			if _, ok := base.ExposedPorts[p]; !ok {
				ports[p] = struct{}{}
			}
		}
		cfg.ExposedPorts = ports
		vols := map[string]struct{}{}
		for v := range cfg.Volumes {
			if _, ok := base.Volumes[v]; !ok {
				vols[v] = struct{}{}
			}
		}
		cfg.Volumes = vols
	}
	var hc container.HostConfig
	if ins.HostConfig != nil {
		hc = *ins.HostConfig
	}
	hc.Binds = slices.Clone(hc.Binds)
	hc.Mounts = slices.Clone(hc.Mounts)
	for _, m := range ins.Mounts {
		if m.Type != mount.TypeVolume || !hex64.MatchString(m.Name) {
			continue
		}
		if i := slices.IndexFunc(hc.Mounts, func(x mount.Mount) bool { return x.Source == "" && x.Target == m.Destination }); i >= 0 {
			hc.Mounts[i].Source = m.Name
			continue
		}
		listed := slices.ContainsFunc(hc.Binds, func(b string) bool { return strings.HasPrefix(b, m.Name+":") }) ||
			slices.ContainsFunc(hc.Mounts, func(x mount.Mount) bool { return x.Source == m.Name || x.Target == m.Destination })
		if !listed {
			hc.Mounts = append(hc.Mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Name, Target: m.Destination, ReadOnly: !m.RW})
		}
	}
	opts := client.ContainerCreateOptions{Config: &cfg, HostConfig: &hc, Name: trimName(ins.Name)}
	mode := string(hc.NetworkMode)
	if ins.NetworkSettings != nil && mode != "host" && mode != "none" && !strings.HasPrefix(mode, "container:") {
		eps := map[string]*network.EndpointSettings{}
		for name, ep := range ins.NetworkSettings.Networks {
			if ep == nil || name == "bridge" {
				continue
			}
			short := ins.ID[:min(12, len(ins.ID))]
			eps[name] = &network.EndpointSettings{
				IPAMConfig: ep.IPAMConfig,
				Links:      ep.Links,
				DriverOpts: ep.DriverOpts,
				MacAddress: ep.MacAddress,
				Aliases:    slices.DeleteFunc(slices.Clone(ep.Aliases), func(a string) bool { return a == short || a == ins.ID }),
			}
		}
		if len(eps) > 0 {
			opts.NetworkingConfig = &network.NetworkingConfig{EndpointsConfig: eps}
		}
	}
	return opts
}

func (s *Service) updatesChanged() {
	s.broker.Publish(TopicEvents, "image", ContainerEvent{Type: "image", Action: "update-check", At: time.Now()})
}

func (s *Service) hasUserContainers(ctx context.Context) bool {
	list, err := s.Cached(ctx, 2*time.Minute)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(list, func(c ContainerSummary) bool { return !c.System })
}

func (s *Service) windowPolicies(ctx context.Context) bool {
	pols, err := s.policies(ctx)
	return err != nil || slices.ContainsFunc(slices.Collect(maps.Values(pols)), func(p updatePolicy) bool { return p.when == "window" })
}

func (s *Service) UpdatesTask(runner *jobs.Runner) systasks.Task {
	return systasks.Task{Key: "containers.updates", Every: checkEvery, First: 5 * time.Minute, Pausable: true, Run: func(ctx context.Context, manual bool) error {
		if !manual && !s.hasUserContainers(ctx) {
			return nil
		}
		_, err := runner.Submit(ctx, jobs.Spec{Kind: JobCheckUpdates, Target: "images", LockKey: "containers:updates", Actor: "system"})
		return err
	}}
}

func (s *Service) WindowUpdates(ctx context.Context, runner *jobs.Runner) ([]string, error) {
	if !s.windowPolicies(ctx) {
		return nil, nil
	}
	ov, err := s.Updates(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	services := map[string]bool{}
	for _, it := range ov.Items {
		if it.When != "window" || !it.Updatable || it.held || (it.Status != "update" && it.Status != "pulled") {
			continue
		}
		if it.Stack != "" && it.Service != "" {
			key := it.Runtime + "/" + it.Stack + "/" + it.StackDir + "/" + it.Service
			if services[key] {
				continue
			}
			services[key] = true
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobUpdate, Target: it.Name, LockKey: s.lockFor(ctx, it.Runtime, it.Name, StackRef{Runtime: it.Runtime, Project: it.Stack, Dir: it.StackDir}), Params: UpdateParams{ID: it.ID, Runtime: it.Runtime, Snapshot: true, Tag: it.TargetTag}, Actor: "system"})
		if err != nil {
			slog.Warn("schedule container update", "container", it.Name, "err", err)
			continue
		}
		ids = append(ids, j.ID)
	}
	return ids, nil
}
