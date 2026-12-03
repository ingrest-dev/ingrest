package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/distribution/reference"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func imageNode(src, service string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("the compose file is empty")
	}
	svc := mapValue(mapValue(doc.Content[0], "services"), service)
	switch {
	case svc == nil:
		return nil, fmt.Errorf("service %s is not in the compose file", service)
	case svc.Kind == yaml.AliasNode || svc.Anchor != "":
		return nil, fmt.Errorf("service %s is shared through a YAML anchor", service)
	}
	img := mapValue(svc, "image")
	switch {
	case img == nil && mapValue(svc, "<<") != nil:
		return nil, fmt.Errorf("the image of service %s comes from a YAML merge key", service)
	case img == nil:
		return nil, fmt.Errorf("service %s sets no image in the compose file", service)
	case img.Kind != yaml.ScalarNode || img.Anchor != "":
		return nil, fmt.Errorf("the image of service %s is shared through a YAML anchor", service)
	}
	return img, nil
}

func offsetOf(src string, line, col int) int {
	off := 0
	for range line - 1 {
		i := strings.IndexByte(src[off:], '\n')
		if i < 0 {
			return -1
		}
		off += i + 1
	}
	for range col - 1 {
		if off >= len(src) {
			return -1
		}
		_, n := utf8.DecodeRuneInString(src[off:])
		off += n
	}
	return off
}

func sameImage(a, b string) bool {
	na, err := reference.ParseNormalizedNamed(a)
	if err != nil {
		return false
	}
	nb, err := reference.ParseNormalizedNamed(b)
	return err == nil && na.String() == nb.String()
}

func setServiceImage(src, service, from, oldTag, newTag string) (string, error) {
	img, err := imageNode(src, service)
	if err != nil {
		return "", err
	}
	v := img.Value
	switch {
	case strings.Contains(v, "$"):
		return "", fmt.Errorf("the image of service %s uses a variable; change it in the stack", service)
	case !strings.HasSuffix(v, ":"+oldTag) || !sameImage(v, from):
		return "", fmt.Errorf("service %s sets image %s in the compose file, not %s", service, v, from)
	}
	next := strings.TrimSuffix(v, oldTag) + newTag
	off := offsetOf(src, img.Line, img.Column)
	quote := ""
	switch img.Style {
	case yaml.DoubleQuotedStyle:
		quote = `"`
	case yaml.SingleQuotedStyle:
		quote = "'"
	case 0:
	default:
		return "", fmt.Errorf("the image of service %s uses an unsupported YAML style", service)
	}
	old := quote + v + quote
	if off < 0 || !strings.HasPrefix(src[off:], old) {
		return "", fmt.Errorf("the image of service %s could not be located in the compose file", service)
	}
	out := src[:off] + quote + next + quote + src[off+len(old):]
	if img, err := imageNode(out, service); err != nil || img.Value != next {
		return "", fmt.Errorf("the image of service %s could not be changed in place", service)
	}
	return out, nil
}

func retagTarget(b StackBundle, service string) int {
	main := -1
	for i := len(b.Files) - 1; i >= 0; i-- {
		f := b.Files[i]
		if f.Kind != KindCompose {
			continue
		}
		main = i
		var doc yaml.Node
		if yaml.Unmarshal([]byte(f.Content), &doc) != nil || len(doc.Content) == 0 {
			continue
		}
		svc := mapValue(mapValue(doc.Content[0], "services"), service)
		if svc != nil && (svc.Kind == yaml.AliasNode || mapValue(svc, "image") != nil || mapValue(svc, "<<") != nil) {
			return i
		}
	}
	return main
}

func retagBundle(b StackBundle, service, from, oldTag, newTag string) (StackBundle, string, error) {
	i := retagTarget(b, service)
	if i < 0 {
		return b, "", errors.New("the stack has no compose file")
	}
	content, err := setServiceImage(b.Files[i].Content, service, from, oldTag, newTag)
	if err != nil {
		return b, "", err
	}
	next := b.clone()
	next.Files[i].Content = content
	return next, b.Files[i].Path, nil
}

func (s *Service) CheckRetag(ctx context.Context, ref ProjectRef, service, from, tag string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, cur, err := s.appliedBundle(ctx, ref)
	if err != nil {
		return err
	}
	if err := s.checkJoint(ctx, row); err != nil {
		return err
	}
	_, _, err = retagBundle(cur, service, from, tag, tag)
	return err
}

func (s *Service) RetagService(ctx context.Context, out io.Writer, ref ProjectRef, service, from, oldTag, newTag, actor string) (func(context.Context) error, error) {
	row, cur, next, file, vid, err := s.retagFiles(ctx, ref, service, from, oldTag, newTag, actor)
	if err != nil {
		return nil, err
	}
	undo := func(ctx context.Context) error {
		rid, err := s.restoreFiles(ctx, row, next, cur, actor, fmt.Sprintf("restore %s to %s", service, oldTag))
		if err != nil {
			return err
		}
		return s.upRetagged(ctx, row, out, rid, service)
	}
	_, _ = fmt.Fprintf(out, "Service %s: image tag %s → %s in %s\n", service, oldTag, newTag, file)
	s.prepareVolumes(ctx, out, row)
	return undo, s.upRetagged(ctx, row, out, vid, service)
}

func (s *Service) retagFiles(ctx context.Context, ref ProjectRef, service, from, oldTag, newTag, actor string) (db.Stack, StackBundle, StackBundle, string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, cur, err := s.appliedBundle(ctx, ref)
	if err != nil {
		return row, cur, cur, "", "", err
	}
	if err := s.checkJoint(ctx, row); err != nil {
		return row, cur, cur, "", "", err
	}
	next, file, err := retagBundle(cur, service, from, oldTag, newTag)
	if err != nil {
		return row, cur, cur, "", "", err
	}
	if _, err := loadBundle(ctx, projectOf(row), row.Dir, setupOf(row), next); err != nil {
		return row, cur, cur, "", "", err
	}
	vid, err := s.commitFiles(ctx, row, cur, next, actor, fmt.Sprintf("update %s to %s", service, newTag), "pending")
	if err != nil {
		return row, cur, cur, "", "", err
	}
	return row, cur, next, file, vid, nil
}

func (s *Service) appliedBundle(ctx context.Context, ref ProjectRef) (db.Stack, StackBundle, error) {
	row, ok := s.byProject(ctx, ref)
	if !ok {
		return row, StackBundle{}, ErrNotFound
	}
	if prs, err := s.projects(ctx); err == nil {
		if err := s.syncLocked(ctx, row, prs); err != nil {
			slog.Warn("stack sync", "stack", row.Name, "err", err)
		}
		if fresh, err := s.row(ctx, row.ID); err == nil {
			row = fresh
		}
	}
	if err := s.allApplied(ctx, row.ID); err != nil {
		return row, StackBundle{}, err
	}
	cur, err := s.readBundle(row)
	return row, cur, err
}

func (s *Service) allApplied(ctx context.Context, id string) error {
	last, err := s.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: id, Limit: 1})
	if err != nil {
		return err
	}
	if len(last) == 1 && last[0].Status != "applied" {
		return fmt.Errorf("%w: its newest version is %s; apply the stack first", ErrUnapplied, last[0].Status)
	}
	return nil
}

func (s *Service) restoreFiles(ctx context.Context, row db.Stack, expect, prev StackBundle, actor, note string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, err := s.readBundle(row)
	if err != nil {
		return "", err
	}
	if now.hash() != expect.hash() {
		return "", fmt.Errorf("%w: restore %s from its versions", ErrChanged, row.Name)
	}
	return s.commitFiles(ctx, row, now, prev, actor, note, "pending")
}

func (s *Service) upRetagged(ctx context.Context, row db.Stack, out io.Writer, vid, service string) error {
	err := s.compose(ctx, row, out, "up", "--detach", "--no-deps", "--pull", "never", service)
	status := "applied"
	switch {
	case err != nil:
		status = "failed"
	case !s.isNewest(ctx, row.ID, vid):
		status = "saved"
	}
	if serr := s.setStatus(vid, status); serr != nil {
		_, _ = fmt.Fprintf(out, "Warning: the stack version status is not saved: %v\n", serr)
	}
	return err
}

func (s *Service) commitFiles(ctx context.Context, row db.Stack, cur, next StackBundle, actor, note, status string) (string, error) {
	if err := s.writeBundle(row, next); err != nil {
		return "", err
	}
	var vid string
	err := s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		var err error
		vid, err = s.record(ctx, q, row.ID, next, actor, note, status)
		return err
	})
	if err != nil {
		if rerr := s.writeBundle(row, cur); rerr != nil {
			err = errors.Join(err, rerr)
		}
	}
	return vid, err
}
