package maint

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const rotateCheck = 10 * time.Second

var (
	SiteLogDir = "sites"
	WebLogs    = []string{"access.log", "stream.log", "error.log", "waf.log"}
	truncated  = map[string]bool{"waf.log": true}
	rotatedRe  = regexp.MustCompile(`^(.+\.log)\.(\d+)(\.gz)?$`)
	errNoEdge  = errors.New("web server log directory is not set")
)

func (s *Service) rotateDue(ctx context.Context) {
	if s.d.LogDir == "" {
		return
	}
	st, err := s.Settings(ctx)
	if err != nil {
		slog.Error("load maintenance settings", "err", err)
		return
	}
	now := s.d.Now()
	last := s.lastRotation(ctx)
	daily := st.Web.Daily && !last.IsZero() && dayOf(last.In(now.Location())) != dayOf(now)
	if last.IsZero() {
		s.setLastRotation(ctx, now)
	}
	limit := int64(st.Web.MaxSizeMB) << 20
	var due []string
	for _, name := range s.webLogs() {
		fi, err := os.Stat(filepath.Join(s.d.LogDir, name))
		if err != nil || fi.Size() == 0 {
			continue
		}
		if daily || fi.Size() >= limit {
			due = append(due, name)
		}
	}
	if daily {
		s.setLastRotation(ctx, now)
	}
	if len(due) == 0 {
		return
	}
	if _, err := s.Rotate(ctx, due, st.Web); err != nil {
		slog.Error("rotate web server logs", "err", err)
	}
}

func (s *Service) webLogs() []string { return LogNames(s.d.LogDir) }

func LogNames(dir string) []string {
	names := slices.Clone(WebLogs)
	des, _ := os.ReadDir(filepath.Join(dir, SiteLogDir))
	for _, d := range des {
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".log") {
			names = append(names, SiteLogDir+"/"+d.Name())
		}
	}
	return names
}

func dayOf(t time.Time) string { return t.Format(time.DateOnly) }

func (s *Service) RotateNow(ctx context.Context) ([]string, error) {
	st, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range s.webLogs() {
		if fi, err := os.Stat(filepath.Join(s.d.LogDir, name)); err == nil && fi.Size() > 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		if s.d.Reopen != nil {
			return []string{}, s.d.Reopen(ctx)
		}
		return []string{}, nil
	}
	s.setLastRotation(ctx, s.d.Now())
	return s.Rotate(ctx, names, st.Web)
}

func (s *Service) Rotate(ctx context.Context, names []string, cfg WebLogSettings) ([]string, error) {
	if s.d.LogDir == "" {
		return nil, errNoEdge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	done, err := RotateLogs(ctx, s.d.LogDir, names, cfg, s.d.Reopen)
	if len(done) > 0 {
		s.changed("rotateWebLogs", "")
	}
	return done, err
}

func RotateLogs(ctx context.Context, dir string, names []string, cfg WebLogSettings, reopen func(context.Context) error) ([]string, error) {
	var done []string
	var errs []error
	for _, name := range names {
		stale, _ := filepath.Glob(filepath.Join(dir, name) + ".*.gz.tmp")
		for _, t := range stale {
			_ = os.Remove(t)
		}
		if err := shift(filepath.Join(dir, name), cfg.Keep); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		done = append(done, name)
	}
	if len(done) > 0 && reopen != nil {
		if err := reopen(ctx); err != nil {
			slog.Warn("reopen web server logs", "err", err)
		}
	}
	for _, name := range done {
		path := filepath.Join(dir, name)
		if cfg.Compress {
			if err := compress(path + ".2"); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
		if cfg.KeepMB > 0 {
			if err := prune(path, int64(cfg.KeepMB)<<20); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
	}
	return done, errors.Join(errs...)
}

func shift(path string, keep int) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	existing := rotated(path)
	for n, p := range existing {
		if n >= keep {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			delete(existing, n)
		}
	}
	for n := keep - 1; n >= 1; n-- {
		p, ok := existing[n]
		if !ok {
			continue
		}
		next := path + "." + strconv.Itoa(n+1)
		if filepath.Ext(p) == ".gz" {
			next += ".gz"
		}
		if err := os.Rename(p, next); err != nil {
			return err
		}
	}
	if truncated[filepath.Base(path)] {
		return copyTruncate(path, path+".1")
	}
	return os.Rename(path, path+".1")
}

func rotated(path string) map[int]string {
	existing := map[int]string{}
	matches, _ := filepath.Glob(path + ".*")
	for _, m := range matches {
		sm := rotatedRe.FindStringSubmatch(filepath.Base(m))
		if sm == nil || sm[1] != filepath.Base(path) {
			continue
		}
		n, _ := strconv.Atoi(sm[2])
		existing[n] = m
	}
	return existing
}

func trimRotated(path string, cfg WebLogSettings) error {
	for n, p := range rotated(path) {
		if n > cfg.Keep {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	if cfg.KeepMB > 0 {
		return prune(path, int64(cfg.KeepMB)<<20)
	}
	return nil
}

func prune(path string, budget int64) error {
	existing := rotated(path)
	var total int64
	for _, n := range slices.Sorted(maps.Keys(existing)) {
		fi, err := os.Stat(existing[n])
		if err != nil {
			continue
		}
		total += fi.Size()
		if n == 1 || total <= budget {
			continue
		}
		if err := os.Remove(existing[n]); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyTruncate(path, dst string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return os.Truncate(path, 0)
}

func compress(path string) error {
	in, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := path + ".gz.tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	err = errors.Join(err, zw.Close(), out.Close())
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path+".gz"); err != nil {
		return err
	}
	return os.Remove(path)
}
