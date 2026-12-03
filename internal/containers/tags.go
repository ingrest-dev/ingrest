package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/distribution/reference"
)

const (
	FollowDigest   = "digest"
	FollowSecurity = "security"
	FollowPatch    = "patch"
	FollowMinor    = "minor"

	maxTagPages = 20
	tagPageSize = 1000
)

var (
	tagRe      = regexp.MustCompile(`^(v?)(\d+(?:\.\d+){1,2})(-[0-9A-Za-z][0-9A-Za-z._-]*)?$`)
	preRelease = regexp.MustCompile(`(?i)(^|[-._])(rc|alpha|beta|pre|preview|dev|nightly|snapshot|canary|edge|test|next|insiders)\d*($|[-._])`)
	nextLink   = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)
)

type tagVersion struct {
	prefix string
	nums   []int
	suffix string
}

func parseTagVersion(tag string) (tagVersion, bool) {
	m := tagRe.FindStringSubmatch(tag)
	if m == nil || preRelease.MatchString(m[3]) {
		return tagVersion{}, false
	}
	v := tagVersion{prefix: m[1], suffix: m[3]}
	for p := range strings.SplitSeq(m[2], ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return tagVersion{}, false
		}
		v.nums = append(v.nums, n)
	}
	return v, true
}

func (v tagVersion) family(o tagVersion) bool {
	return v.prefix == o.prefix && v.suffix == o.suffix && len(v.nums) == len(o.nums) && v.nums[0] == o.nums[0]
}

func (v tagVersion) compare(o tagVersion) int {
	return slices.Compare(v.nums, o.nums)
}

func (v tagVersion) patchOf(o tagVersion) bool {
	return len(v.nums) == 3 && v.nums[1] == o.nums[1]
}

type tagTargets struct {
	Patch string
	Minor string
}

func pickTags(current string, tags []string, skip func(string) bool) tagTargets {
	cur, ok := parseTagVersion(current)
	if !ok {
		return tagTargets{}
	}
	var out tagTargets
	var patch, minor tagVersion
	for _, t := range tags {
		v, ok := parseTagVersion(t)
		if !ok || !cur.family(v) || v.compare(cur) <= 0 || skip != nil && skip(t) {
			continue
		}
		if out.Minor == "" || v.compare(minor) > 0 {
			out.Minor, minor = t, v
		}
		if v.patchOf(cur) && (out.Patch == "" || v.compare(patch) > 0) {
			out.Patch, patch = t, v
		}
	}
	return out
}

func followable(tag string) bool {
	_, ok := parseTagVersion(tag)
	return ok
}

func (t tagTargets) target(follow string) string {
	switch follow {
	case FollowPatch:
		return t.Patch
	case FollowMinor:
		return t.Minor
	}
	return ""
}

func (t tagTargets) candidates() []string {
	var out []string
	for _, s := range []string{t.Minor, t.Patch} {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func (c *registryClient) Tags(ctx context.Context, ref reference.Named) ([]string, error) {
	sess, err := c.session(ctx, ref)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(fmt.Sprintf("%s://%s/v2/%s/tags/list?n=%d", c.scheme, c.host(ref), reference.Path(ref), tagPageSize))
	if err != nil {
		return nil, err
	}
	var out []string
	next := base
	for page := 0; next != nil; page++ {
		if page == maxTagPages {
			return nil, fmt.Errorf("%s lists more than %d tags", reference.Path(ref), maxTagPages*tagPageSize)
		}
		tags, link, err := sess.tagPage(ref, next.String())
		if err != nil {
			return nil, err
		}
		for _, t := range tags {
			if len(t) <= maxTagLen {
				out = append(out, t)
			}
		}
		if len(out) > maxTagPages*tagPageSize {
			return nil, fmt.Errorf("%s lists more than %d tags", reference.Path(ref), maxTagPages*tagPageSize)
		}
		next = nil
		if link != "" {
			u, err := base.Parse(link)
			if err != nil || u.Host != base.Host || u.Scheme != base.Scheme {
				return nil, fmt.Errorf("%s returned an invalid next page link", reference.Domain(ref))
			}
			next = u
		}
	}
	return out, nil
}

func (s *registrySession) tagPage(ref reference.Named, u string) ([]string, string, error) {
	resp, err := s.do(http.MethodGet, u)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := registryStatus(resp, ref, "repository "+reference.Path(ref)); err != nil {
		return nil, "", err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > maxManifest {
		return nil, "", fmt.Errorf("the tag list of %s is too large", reference.Path(ref))
	}
	var list struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, "", fmt.Errorf("tag list of %s: %w", reference.Path(ref), err)
	}
	link := ""
	if m := nextLink.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
		link = m[1]
	}
	return list.Tags, link, nil
}

const (
	maxTagLen      = 128
	maxNewerTags   = 200
	platformRounds = 10
	maxPlatforms   = 1000
)

func (s *Service) newerTags(ctx context.Context, ref reference.NamedTagged, skipped []string) ([]string, error) {
	cur, ok := parseTagVersion(ref.Tag())
	if !ok {
		return nil, nil
	}
	all, err := s.reg.Tags(ctx, ref)
	if err != nil {
		return nil, err
	}
	type parsed struct {
		tag string
		v   tagVersion
	}
	var found []parsed
	for _, t := range all {
		if v, ok := parseTagVersion(t); ok && cur.family(v) && v.compare(cur) > 0 {
			found = append(found, parsed{t, v})
		}
	}
	slices.SortFunc(found, func(a, b parsed) int { return b.v.compare(a.v) })
	var newer []string
	patches := 0
	for i, p := range found {
		switch {
		case i < maxNewerTags:
		case p.v.patchOf(cur) && patches < maxNewerTags:
			patches++
		default:
			continue
		}
		newer = append(newer, p.tag)
	}
	skip := func(t string) bool { return slices.Contains(skipped, t) }
	platform := "linux/" + runtime.GOARCH
	for range platformRounds {
		var dropped bool
		cands := append(pickTags(ref.Tag(), newer, nil).candidates(), pickTags(ref.Tag(), newer, skip).candidates()...)
		for _, c := range slices.Compact(slices.Sorted(slices.Values(cands))) {
			if s.hasPlatform(ctx, ref, c, platform) {
				continue
			}
			newer = slices.DeleteFunc(newer, func(t string) bool { return t == c })
			dropped = true
		}
		if !dropped {
			break
		}
	}
	return newer, nil
}

func (s *Service) hasPlatform(ctx context.Context, ref reference.NamedTagged, tag, platform string) bool {
	tagged, err := reference.WithTag(ref, tag)
	if err != nil {
		return true
	}
	digest, err := s.reg.Digest(ctx, tagged)
	if err != nil {
		return true
	}
	key := tagged.String() + "@" + digest
	s.platMu.Lock()
	list, ok := s.platforms[key]
	s.platMu.Unlock()
	if !ok {
		idx, err := s.reg.index(ctx, tagged)
		if err != nil {
			return true
		}
		list = idx.Platforms
		s.platMu.Lock()
		if len(s.platforms) >= maxPlatforms {
			clear(s.platforms)
		}
		s.platforms[key] = list
		s.platMu.Unlock()
	}
	return len(list) == 0 || slices.Contains(list, platform)
}
