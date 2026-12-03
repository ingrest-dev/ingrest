package files

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	usageTimeout = 30 * time.Second
	usageWorkers = 4
	usageCache   = 20000
	MaxUsage     = 1000
)

type DirUsage struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size" doc:"Sum of file sizes below the directory, on its filesystem only"`
	Files   int64     `json:"files"`
	Partial bool      `json:"partial,omitempty" doc:"The walk stopped at the time limit or met unreadable directories: size is a lower bound"`
	At      time.Time `json:"at"`
}

type usageCacheMap struct {
	mu    sync.Mutex
	items map[string]DirUsage
}

func (c *usageCacheMap) get(key string) (DirUsage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u, ok := c.items[key]
	return u, ok
}

func (c *usageCacheMap) put(key string, u DirUsage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil || len(c.items) >= usageCache {
		c.items = map[string]DirUsage{}
	}
	c.items[key] = u
}

func (s *Service) cachedUsage(real, shown string) *DirUsage {
	u, ok := s.usage.get(real)
	if !ok {
		return nil
	}
	u.Path = shown
	return &u
}

func (s *Service) Usage(ctx context.Context, paths []string) ([]DirUsage, error) {
	type job struct{ shown, real string }
	var jobs []job
	for _, p := range paths {
		c, err := clean("paths", p)
		if err != nil {
			return nil, err
		}
		real := location(c)
		if s.skipTree(real) {
			continue
		}
		st, err := os.Lstat(real)
		if err != nil || !st.IsDir() {
			continue
		}
		jobs = append(jobs, job{c, real})
	}
	ctx, cancel := context.WithTimeout(ctx, usageTimeout)
	defer cancel()
	out := make([]DirUsage, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, usageWorkers)
	for i, j := range jobs {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			u := s.walkUsage(ctx, j.real)
			s.usage.put(j.real, u)
			u.Path = j.shown
			out[i] = u
		})
	}
	wg.Wait()
	return out, nil
}

func (s *Service) walkUsage(ctx context.Context, root string) DirUsage {
	u := DirUsage{}
	dev, _ := deviceOf(root)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			u.Partial = true
			return filepath.SkipAll
		}
		if err != nil {
			u.Partial = true
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p == root {
				return nil
			}
			if s.skipTree(p) {
				return filepath.SkipDir
			}
			if dv, ok := deviceOf(p); ok && dv != dev {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			u.Size += info.Size()
			u.Files++
		} else {
			u.Partial = true
		}
		return nil
	})
	u.At = s.now().UTC()
	return u
}

func deviceOf(p string) (uint64, bool) {
	st, err := os.Lstat(p)
	if err != nil {
		return 0, false
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return sys.Dev, true
}
