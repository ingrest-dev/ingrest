package backups

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Download struct {
	Name string
	File bool
	Size int64
	run  func(ctx context.Context, w io.Writer) error
}

func (d *Download) Write(ctx context.Context, w io.Writer) error { return d.run(ctx, w) }

type lsNode struct {
	Type  string    `json:"type"`
	Path  string    `json:"path"`
	Size  int64     `json:"size"`
	UID   int       `json:"uid"`
	GID   int       `json:"gid"`
	Mode  uint32    `json:"mode"`
	Mtime time.Time `json:"mtime"`
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func downloadName(label string) string {
	n := strings.Trim(unsafeName.ReplaceAllString(label, "-"), "-.")
	if n == "" {
		return "backup"
	}
	return n
}

func (s *Service) PrepareDownload(ctx context.Context, setID, storageID, snapshot, key string, at time.Time) (*Download, error) {
	ctx, o, err := s.openSetStorage(ctx, setID, storageID, at)
	if err != nil {
		return nil, err
	}
	defer o.close()
	m, err := s.manifest(ctx, o.t, setID, snapshot)
	if err != nil {
		return nil, storageErr(o.t.view, err)
	}
	i := slices.IndexFunc(m.Items, func(it BackupItem) bool { return it.Key == key })
	if i < 0 {
		return nil, invalid("item", "the snapshot has no such item")
	}
	it := m.Items[i]
	if o.t.obj != nil {
		return s.archiveDownload(o.set, o.sp, storageID, snapshot, it, at), nil
	}
	nodes := make([]lsNode, 0, len(it.Paths))
	for _, p := range it.Paths {
		n, err := s.snapshotNode(ctx, o.t, snapshot, p)
		if err != nil {
			return nil, storageErr(o.t.view, err)
		}
		nodes = append(nodes, n)
	}
	short := short8(snapshot)
	label := it.Label
	if it.Kind == SourcePath {
		label = path.Base(label)
	}
	if len(nodes) == 1 && nodes[0].Type == "file" {
		n := nodes[0]
		base := path.Base(n.Path)
		ext := path.Ext(base)
		name := downloadName(strings.TrimSuffix(base, ext)) + "-" + short + ext
		return &Download{Name: name, File: true, Size: n.Size, run: func(ctx context.Context, w io.Writer) error {
			ctx, release, err := s.hold(ctx, o.t.view, 0, nil)
			if err != nil {
				return err
			}
			defer release()
			return s.resticOnce(ctx, o.t.repo, w, discard{}, "dump", "--no-lock", snapshot, n.Path)
		}}, nil
	}
	root := downloadName(label)
	return &Download{Name: root + "-" + short + ".tar.gz", run: func(ctx context.Context, w io.Writer) error {
		ctx, release, err := s.hold(ctx, o.t.view, 0, nil)
		if err != nil {
			return err
		}
		defer release()
		zw := gzip.NewWriter(w)
		tw := tar.NewWriter(zw)
		for _, n := range nodes {
			prefix := root
			if len(nodes) > 1 {
				prefix = root + "/" + path.Base(n.Path)
			}
			if err := s.dumpInto(ctx, o.t, snapshot, n, prefix, tw); err != nil {
				return err
			}
		}
		return errors.Join(tw.Close(), zw.Close())
	}}, nil
}

func (s *Service) snapshotNode(ctx context.Context, t target, snapshot, p string) (lsNode, error) {
	var out bytes.Buffer
	if err := s.restic(ctx, t.repo, &out, discard{}, "ls", "--json", "--no-lock", snapshot, p); err != nil {
		return lsNode{}, err
	}
	for line := range bytes.Lines(out.Bytes()) {
		var n lsNode
		if json.Unmarshal(line, &n) == nil && n.Path == p && n.Type != "" {
			return n, nil
		}
	}
	return lsNode{}, fmt.Errorf("%s is not in snapshot %s: %w", p, snapshot, errNotInSnapshot)
}

func (s *Service) dumpInto(ctx context.Context, t target, snapshot string, n lsNode, prefix string, tw *tar.Writer) error {
	if n.Type == "file" {
		if err := tw.WriteHeader(&tar.Header{Name: prefix, Mode: 0o600, Size: n.Size, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		return s.resticOnce(ctx, t.repo, tw, discard{}, "dump", "--no-lock", snapshot, n.Path)
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := s.resticOnce(ctx, t.repo, pw, discard{}, "dump", "--no-lock", "--archive", "tar", snapshot, n.Path)
		pw.CloseWithError(err)
		done <- err
	}()
	strip := strings.TrimPrefix(n.Path, "/")
	tr := tar.NewReader(pr)
	var copyErr error
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			copyErr = err
			break
		}
		rel, ok := strings.CutPrefix(strings.TrimSuffix(strings.TrimPrefix(h.Name, "/"), "/"), strip)
		if !ok || rel != "" && !strings.HasPrefix(rel, "/") {
			continue
		}
		h.Name = prefix + rel
		if h.Typeflag == tar.TypeLink {
			if lrel, ok := strings.CutPrefix(strings.TrimPrefix(h.Linkname, "/"), strip); ok {
				h.Linkname = prefix + lrel
			}
		}
		if h.Typeflag == tar.TypeDir && !strings.HasSuffix(h.Name, "/") {
			h.Name += "/"
		}
		if err := tw.WriteHeader(h); err != nil {
			copyErr = err
			break
		}
		if _, err := io.CopyN(tw, tr, h.Size); err != nil {
			copyErr = err
			break
		}
	}
	if copyErr != nil {
		pr.CloseWithError(copyErr)
	}
	_, _ = io.Copy(io.Discard, pr)
	return errors.Join(copyErr, <-done)
}
