package maint

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/files"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	maxItems        = 50
	containerLogMin = 1 << 20
)

var pruneKeys = map[string]string{TaskDangling: "dangling", TaskBuildCache: "build_cache", TaskStopped: "containers"}

type fileItem struct {
	path string
	size int64
}

func (s *Service) rotatedWeb() []fileItem {
	if s.d.LogDir == "" {
		return nil
	}
	var out []fileItem
	for _, dir := range []string{s.d.LogDir, filepath.Join(s.d.LogDir, SiteLogDir)} {
		des, _ := os.ReadDir(dir)
		for _, d := range des {
			m := rotatedRe.FindStringSubmatch(d.Name())
			if m == nil || d.IsDir() || dir == s.d.LogDir && !slices.Contains(WebLogs, m[1]) {
				continue
			}
			if n, _ := strconv.Atoi(m[2]); n < 2 {
				continue
			}
			if fi, err := d.Info(); err == nil {
				out = append(out, fileItem{filepath.Join(dir, d.Name()), usage(fi)})
			}
		}
	}
	return out
}

func (s *Service) oldRecordings() []fileItem {
	if s.d.Recordings == "" {
		return nil
	}
	des, err := os.ReadDir(s.d.Recordings)
	if err != nil {
		return nil
	}
	cutoff := s.d.Now().Add(-RecordingsAge)
	var out []fileItem
	for _, d := range des {
		fi, err := d.Info()
		if err != nil || !fi.Mode().IsRegular() || fi.ModTime().After(cutoff) {
			continue
		}
		out = append(out, fileItem{filepath.Join(s.d.Recordings, d.Name()), usage(fi)})
	}
	return out
}

func aptFiles() []fileItem {
	var out []fileItem
	for _, pattern := range []string{"/var/cache/apt/archives/*.deb", "/var/cache/apt/archives/partial/*", "/var/cache/apt/*.bin"} {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			if fi, err := os.Lstat(m); err == nil && fi.Mode().IsRegular() {
				out = append(out, fileItem{m, usage(fi)})
			}
		}
	}
	return out
}

func (s *Service) journalTarget(ctx context.Context) string {
	st, err := s.Settings(ctx)
	if err == nil && st.Journal.MaxUse != "" {
		return st.Journal.MaxUse
	}
	return defaultVacuum
}

func parseSize(v string) int64 {
	if v == "" {
		return 0
	}
	mult := int64(1)
	switch strings.ToUpper(v[len(v)-1:]) {
	case "K":
		mult = 1 << 10
	case "M":
		mult = 1 << 20
	case "G":
		mult = 1 << 30
	}
	n, _ := strconv.ParseInt(strings.TrimRight(v, "KkMmGg"), 10, 64)
	return n * mult
}

func journalUsage(ctx context.Context) int64 {
	var total int64
	for _, d := range JournalDirs {
		n, _, _ := dirSize(ctx, d)
		total += n
	}
	return total
}

func fileTask(key string, items []fileItem, name func(string) string) CleanupTask {
	t := CleanupTask{Key: key, Items: []CleanupItem{}}
	slices.SortFunc(items, func(a, b fileItem) int { return cmp.Compare(b.size, a.size) })
	for _, it := range items {
		t.Count++
		t.Size += it.size
		if len(t.Items) < maxItems {
			t.Items = append(t.Items, CleanupItem{Name: name(it.path), Size: it.size})
		}
	}
	return t
}

const previewWait = 16 * time.Second

func (s *Service) Preview(ctx context.Context) []CleanupTask {
	ctx, cancel := context.WithTimeout(ctx, previewWait)
	defer cancel()
	tasks := make([]CleanupTask, len(Tasks))
	var wg sync.WaitGroup
	set := func(t CleanupTask) {
		tasks[slices.Index(Tasks, t.Key)] = t
	}
	set(fileTask(TaskWebLogs, s.rotatedWeb(), filepath.Base))
	set(fileTask(TaskRecordings, s.oldRecordings(), filepath.Base))
	set(fileTask(TaskAptCache, aptFiles(), filepath.Base))
	wg.Go(func() {
		t := CleanupTask{Key: TaskJournal, Items: []CleanupItem{}}
		target := parseSize(s.journalTarget(ctx))
		if used := journalUsage(ctx); used > target {
			t.Size, t.Count = used-target, 1
		}
		set(t)
	})
	wg.Go(func() {
		t := CleanupTask{Key: TaskTrash, Items: []CleanupItem{}}
		if s.d.Trash != nil {
			items, err := s.d.Trash.Trash()
			if err != nil {
				t.Error = err.Error()
			}
			slices.SortFunc(items, func(a, b files.TrashItem) int { return cmp.Compare(b.Size, a.Size) })
			for _, it := range items {
				t.Count++
				t.Size += it.Size
				if len(t.Items) < maxItems {
					t.Items = append(t.Items, CleanupItem{Name: it.Path, Size: it.Size})
				}
			}
		}
		set(t)
	})
	wg.Go(func() {
		t := CleanupTask{Key: TaskContainerLogs, Items: []CleanupItem{}}
		if s.d.Containers != nil {
			logs, err := s.d.Containers.LogFiles(ctx)
			if err != nil {
				t.Error = err.Error()
			}
			for _, l := range truncatable(logs) {
				t.Count++
				t.Size += l.Size
				if len(t.Items) < maxItems {
					t.Items = append(t.Items, CleanupItem{Name: l.Name, Size: l.Size})
				}
			}
		}
		set(t)
	})
	wg.Go(func() {
		cats := map[string]containers.PruneCategory{}
		errText := ""
		if s.d.Containers != nil {
			list, err := s.d.Containers.PrunePreview(ctx, containers.PruneOptions{})
			if err != nil {
				errText = err.Error()
			}
			for _, c := range list {
				cats[c.Key] = c
			}
		}
		for _, key := range []string{TaskDangling, TaskBuildCache, TaskStopped} {
			c := cats[pruneKeys[key]]
			t := CleanupTask{Key: key, Count: c.Count, Size: c.Size, Items: []CleanupItem{}, Error: errText}
			for _, it := range c.Items {
				if len(t.Items) >= maxItems {
					break
				}
				name := it.Name
				if name == "" {
					name = it.ID
				}
				t.Items = append(t.Items, CleanupItem{Name: it.Runtime + ": " + name})
			}
			if key == TaskBuildCache && s.d.BuildKit != nil {
				if n, err := s.d.BuildKit(ctx); err != nil {
					t.Error = err.Error()
				} else if n > 0 {
					t.Count++
					t.Size += n
					t.Items = append(t.Items, CleanupItem{Name: "BuildKit (ingrest-buildkit)", Size: n})
				}
			}
			set(t)
		}
	})
	wg.Wait()
	return tasks
}

func truncatable(logs []containers.ContainerLogFile) []containers.ContainerLogFile {
	var out []containers.ContainerLogFile
	for _, l := range logs {
		if !l.Limited && l.Size >= containerLogMin {
			out = append(out, l)
		}
	}
	return out
}

func NormalizeTasks(keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, invalid("tasks", "select at least one task")
	}
	var out []string
	for _, k := range Tasks {
		if slices.Contains(keys, k) {
			out = append(out, k)
		}
	}
	for _, k := range keys {
		if !slices.Contains(Tasks, k) {
			return nil, invalid("tasks", "unknown task %q", k)
		}
	}
	return out, nil
}

func (s *Service) Cleanup(ctx context.Context, keys []string, out io.Writer) (CleanupResult, error) {
	keys, err := NormalizeTasks(keys)
	if err != nil {
		return CleanupResult{}, err
	}
	if !s.cleaning.TryLock() {
		return CleanupResult{}, ErrBusy
	}
	defer s.cleaning.Unlock()
	res := CleanupResult{Tasks: map[string]int64{}, Errors: []string{}}
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	for _, key := range keys {
		if ctx.Err() != nil {
			break
		}
		freed, err := s.runTask(ctx, key, logf)
		res.Tasks[key] = freed
		res.Freed += freed
		if err != nil {
			res.Errors = append(res.Errors, key+": "+err.Error())
			logf("%s: error: %v", key, err)
		}
		logf("%s: freed %s", key, fsutil.HumanBytes(freed))
	}
	logf("Total freed: %s", fsutil.HumanBytes(res.Freed))
	s.changed("runCleanup", strings.Join(keys, ","))
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if len(res.Errors) == len(keys) {
		return res, errors.New(strings.Join(res.Errors, "; "))
	}
	return res, nil
}

func removeFiles(items []fileItem, logf func(string, ...any)) (int64, error) {
	var freed int64
	var errs []error
	for _, it := range items {
		if err := os.Remove(it.path); err != nil {
			errs = append(errs, err)
			continue
		}
		logf("removed %s (%s)", it.path, fsutil.HumanBytes(it.size))
		freed += it.size
	}
	return freed, errors.Join(errs...)
}

func (s *Service) runTask(ctx context.Context, key string, logf func(string, ...any)) (int64, error) {
	switch key {
	case TaskWebLogs:
		s.mu.Lock()
		defer s.mu.Unlock()
		return removeFiles(s.rotatedWeb(), logf)
	case TaskRecordings:
		return removeFiles(s.oldRecordings(), logf)
	case TaskAptCache:
		before := sumItems(aptFiles())
		err := s.d.Host.AptClean(ctx)
		return max(0, before-sumItems(aptFiles())), err
	case TaskJournal:
		before := journalUsage(ctx)
		st, _ := s.Settings(ctx)
		err := s.d.Host.JournalVacuum(ctx, s.journalTarget(ctx), st.Journal.MaxAgeDays, writerFunc(func(p []byte) {
			for _, l := range strings.Split(strings.TrimSpace(string(p)), "\n") {
				if l != "" {
					logf("journalctl: %s", l)
				}
			}
		}))
		return max(0, before-journalUsage(ctx)), err
	case TaskTrash:
		if s.d.Trash == nil {
			return 0, nil
		}
		items, err := s.d.Trash.Trash()
		if err != nil {
			return 0, err
		}
		var size int64
		for _, it := range items {
			size += it.Size
		}
		n, err := s.d.Trash.EmptyTrash()
		logf("deleted %d trash items", n)
		if n == len(items) {
			return size, err
		}
		return 0, err
	case TaskContainerLogs:
		logs, err := s.d.Containers.LogFiles(ctx)
		if err != nil {
			return 0, err
		}
		var freed int64
		var errs []error
		for _, l := range truncatable(logs) {
			n, err := s.d.Containers.TruncateLog(ctx, l.Runtime, l.ID)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", l.Name, err))
				continue
			}
			logf("truncated the log of %s (%s)", l.Name, fsutil.HumanBytes(n))
			freed += n
		}
		return freed, errors.Join(errs...)
	case TaskDangling, TaskBuildCache, TaskStopped:
		r, err := s.d.Containers.Prune(ctx, []string{pruneKeys[key]}, containers.PruneOptions{})
		if err != nil {
			return 0, err
		}
		logf("removed %d objects", r.Removed)
		var errs []error
		if len(r.Errors) > 0 {
			errs = append(errs, errors.New(strings.Join(r.Errors, "; ")))
		}
		if key == TaskBuildCache && s.d.PruneBK != nil {
			n, err := s.d.PruneBK(ctx)
			if err != nil {
				errs = append(errs, fmt.Errorf("buildkit: %w", err))
			} else {
				logf("BuildKit cache: freed %s", fsutil.HumanBytes(n))
			}
			r.Freed += n
		}
		return r.Freed, errors.Join(errs...)
	}
	return 0, invalid("tasks", "unknown task %q", key)
}

func sumItems(items []fileItem) int64 {
	var n int64
	for _, it := range items {
		n += it.size
	}
	return n
}

type writerFunc func(p []byte)

func (f writerFunc) Write(p []byte) (int, error) {
	f(p)
	return len(p), nil
}
