package postgres

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/hostres"
)

type walFile struct {
	name string
	size int64
}

func walTail(root *os.Root, timeline uint64) ([]walFile, error) {
	dir, err := root.Open("pg_wal")
	if err != nil {
		return nil, err
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return nil, err
	}
	done := map[string]bool{}
	if status, err := root.Open(filepath.Join("pg_wal", "archive_status")); err == nil {
		names, _ := status.Readdirnames(-1)
		_ = status.Close()
		for _, n := range names {
			if seg, ok := strings.CutSuffix(n, ".done"); ok {
				done[seg] = true
			}
		}
	}
	prefix := fmt.Sprintf("%08X", timeline)
	var out []walFile
	var newest fs.FileInfo
	last := ""
	for _, e := range entries {
		name := e.Name()
		if !segmentRe.MatchString(name) || !strings.HasPrefix(name, prefix) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		if newest == nil || info.ModTime().After(newest.ModTime()) {
			newest, last = info, name
		}
		if !done[name] {
			out = append(out, walFile{name: name, size: info.Size()})
		}
	}
	kept := out[:0]
	for _, f := range out {
		if f.name <= last {
			kept = append(kept, f)
		}
	}
	return kept, nil
}

func (s *Service) copyWALTail(ctx context.Context, run *pitrRun, dataPath string) error {
	if !run.inplace || run.p.At != nil || run.sp.Enabled != 1 || run.timeline == 0 {
		return nil
	}
	prevPath, err := volumePath(ctx, run.cli, run.swap.in.Keep)
	if err != nil {
		return err
	}
	rel := pgdataRel(int(run.target.Major))
	prev, err := openVolumeDir(prevPath, rel)
	if err != nil {
		return err
	}
	defer func() { _ = prev.Close() }()
	tail, err := walTail(prev, run.timeline)
	if err != nil || len(tail) == 0 {
		return err
	}
	var total int64
	for _, f := range tail {
		total += f.size
	}
	if err := hostres.CheckFree(dataPath, "WAL that did not reach the archive", total); err != nil {
		return err
	}
	dst, err := openVolumeDir(dataPath, filepath.Join(rel, "pg_wal"))
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	for _, f := range tail {
		if err := copyWALFile(prev, dst, f.name); err != nil {
			return fmt.Errorf("copy %s from the replaced data: %w", f.name, err)
		}
	}
	run.log.Logf("Copied %d WAL segments that did not reach the archive from the replaced data", len(tail))
	return nil
}

func openVolumeDir(volume, rel string) (*os.Root, error) {
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.OpenRoot(cmp.Or(rel, "."))
}

func copyWALFile(src, dst *os.Root, name string) error {
	in, err := src.OpenFile(filepath.Join("pg_wal", name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if fi, err := in.Stat(); err != nil {
		return err
	} else if !fi.Mode().IsRegular() || fi.Size() > maxWALFile {
		return errors.New("not a WAL segment")
	}
	out, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(in, maxWALFile))
	return errors.Join(err, out.Close())
}
