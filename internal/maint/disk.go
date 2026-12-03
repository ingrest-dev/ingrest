package maint

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/mounts"
)

const (
	dirsLimit   = 200
	scanTimeout = 30 * time.Second
	partTimeout = 20 * time.Second
)

func usage(fi fs.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512
	}
	return fi.Size()
}

func device(fi fs.FileInfo) (uint64, bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Dev, true
	}
	return 0, false
}

func entryInfo(d fs.DirEntry, err error) (fs.FileInfo, bool) {
	if err != nil || d == nil {
		return nil, false
	}
	info, ierr := d.Info()
	return info, ierr == nil
}

const alsoLimit = 8

func crosses(tab mounts.Table, dev uint64) func(string, fs.FileInfo) bool {
	return func(p string, info fs.FileInfo) bool {
		if dv, ok := device(info); ok && dv != dev {
			return true
		}
		return tab.MountPoint(p)
	}
}

func dirSize(ctx context.Context, root string) (int64, bool, error) {
	tab, _ := mounts.Load()
	return dirSizeIn(ctx, tab, root)
}

func dirSizeIn(ctx context.Context, tab mounts.Table, root string) (int64, bool, error) {
	d, err := scanDir(ctx, tab, mounts.Resolve(root))
	return d.size, d.partial, err
}

type scanned struct {
	size    int64
	dev     uint64
	partial bool
}

func scanDir(ctx context.Context, tab mounts.Table, root string) (scanned, error) {
	fi, err := os.Lstat(root)
	if err != nil {
		return scanned{}, err
	}
	dev, _ := device(fi)
	if !fi.IsDir() {
		return scanned{size: usage(fi), dev: dev}, nil
	}
	other := crosses(tab, dev)
	out := scanned{dev: dev}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			out.partial = true
			return filepath.SkipAll
		}
		info, ok := entryInfo(d, werr)
		if !ok {
			return nil
		}
		if d.IsDir() && p != root && other(p, info) {
			return filepath.SkipDir
		}
		out.size += usage(info)
		return nil
	})
	return out, err
}

func (s *Service) Overview(ctx context.Context) ([]DiskFilesystem, []DiskPart, error) {
	tab, err := mounts.Read(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read the mount table: %w", err)
	}
	var dirs, engine []DiskPart
	var wg sync.WaitGroup
	wg.Go(func() { dirs = measureDirs(ctx, tab, s.dirTargets(ctx)) })
	wg.Go(func() { engine = s.engineParts(ctx) })
	wg.Wait()
	parts := slices.Concat(dirs, engine)
	subtractNested(tab, parts)
	slices.SortFunc(parts, func(a, b DiskPart) int { return cmp.Compare(b.Size, a.Size) })
	fss := filesystems(tab, parts)
	if s.d.FillDays != nil {
		withDays(fss, s.d.FillDays(ctx))
	}
	store.LogErr("save the disk scan", s.saveScan(ctx, parts))
	return fss, parts, nil
}

type dirTarget struct {
	key   string
	paths []string
}

func (s *Service) dirTargets(ctx context.Context) []dirTarget {
	out := []dirTarget{
		{PartJournal, JournalDirs},
		{PartVarLog, []string{"/var/log"}},
		{PartAptCache, []string{"/var/cache/apt"}},
	}
	for key, dir := range map[string]string{PartWebLogs: s.d.LogDir, PartRecordings: s.d.Recordings, PartTrash: s.d.TrashDir, PartPanel: s.d.DataDir} {
		if dir != "" {
			out = append(out, dirTarget{key, []string{dir}})
		}
	}
	if s.d.Backups != nil {
		if paths := s.d.Backups(ctx); len(paths) > 0 {
			out = append(out, dirTarget{PartBackups, paths})
		}
	}
	return out
}

const errNotResponding = "the filesystem is not responding"

func measureDirs(ctx context.Context, tab mounts.Table, targets []dirTarget) []DiskPart {
	parts := make([]DiskPart, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			pctx, cancel := context.WithTimeout(ctx, partTimeout)
			defer cancel()
			parts[i] = measureDir(pctx, tab, t)
		})
	}
	wg.Wait()
	return parts
}

func measureDir(ctx context.Context, tab mounts.Table, t dirTarget) DiskPart {
	p := DiskPart{Key: t.key}
	if len(t.paths) == 1 {
		p.Path = t.paths[0]
	}
	var roots []string
	for _, path := range t.paths {
		if !tab.Stale(path) {
			path = mounts.Resolve(path)
		}
		if tab.Stale(path) {
			p.Partial, p.Error = true, errNotResponding
			p.paths, p.sizes, p.devs = append(p.paths, filepath.Clean(path)), append(p.sizes, 0), append(p.devs, 0)
			continue
		}
		roots = append(roots, path)
	}
	for k, path := range roots {
		if slices.ContainsFunc(roots[:k], func(q string) bool { return fsutil.Within(q, path) }) ||
			slices.ContainsFunc(roots[k+1:], func(q string) bool { return q != path && fsutil.Within(q, path) }) {
			continue
		}
		d, err := scanDir(ctx, tab, path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			p.Error = err.Error()
		}
		p.paths, p.sizes, p.devs = append(p.paths, path), append(p.sizes, d.size), append(p.devs, d.dev)
		p.Size += d.size
		p.Partial = p.Partial || d.partial
	}
	return p
}

func (s *Service) engineParts(ctx context.Context) []DiskPart {
	if s.d.Containers == nil {
		return nil
	}
	var (
		items          []containers.DiskUsageItem
		files          []containers.ContainerLogFile
		usageErr, lerr error
		wg             sync.WaitGroup
	)
	wg.Go(func() { items, usageErr = s.d.Containers.DiskUsage(ctx) })
	wg.Go(func() { files, lerr = s.d.Containers.LogFiles(ctx) })
	wg.Wait()
	errText := ""
	if usageErr != nil {
		errText = usageErr.Error()
	}
	roots := map[string]string{}
	keys := []string{PartImages, PartVolumes, PartBuildCache, PartContainers}
	parts := make([]DiskPart, len(keys))
	for i, k := range keys {
		parts[i] = DiskPart{Key: k, Error: errText, engine: true}
	}
	for _, it := range items {
		if it.Error != "" {
			for i := range parts {
				parts[i].Error = it.Error
			}
		}
		roots[it.Runtime] = it.Root
		for i, n := range []int64{it.Images, it.Volumes, it.BuildCache, it.Containers} {
			parts[i].add(it.Root, n)
		}
	}
	logs := DiskPart{Key: PartContainerLogs, engine: true}
	if lerr != nil {
		logs.Error = lerr.Error()
	}
	for _, l := range files {
		logs.add(roots[l.Runtime], l.Size)
	}
	return append(parts, logs)
}

func (p *DiskPart) add(root string, n int64) {
	p.Size += n
	if root == "" {
		return
	}
	if i := slices.Index(p.paths, root); i >= 0 {
		p.sizes[i] += n
		return
	}
	dev := uint64(0)
	if fi, err := os.Lstat(root); err == nil {
		dev, _ = device(fi)
	}
	p.paths, p.sizes, p.devs = append(p.paths, root), append(p.sizes, n), append(p.devs, dev)
}

func subtractNested(tab mounts.Table, parts []DiskPart) {
	type dir struct {
		part int
		idx  int
		path string
		dev  uint64
		size int64
	}
	var dirs []dir
	for i, p := range parts {
		for j, path := range p.paths {
			d := dir{part: i, idx: j, path: filepath.Clean(path), size: p.sizes[j]}
			if j < len(p.devs) {
				d.dev = p.devs[j]
			}
			dirs = append(dirs, d)
		}
	}
	inside := func(outer, inner string) bool { return outer != inner && fsutil.Within(outer, inner) }
	walked := func(out, in dir) bool {
		if parts[out.part].engine || (out.dev != 0 && in.dev != 0 && out.dev != in.dev) {
			return false
		}
		for p := in.path; p != out.path && p != "/"; p = filepath.Dir(p) {
			if tab.MountPoint(p) {
				return false
			}
		}
		return true
	}
	for _, in := range dirs {
		parent := -1
		for k, out := range dirs {
			if out.part != in.part && inside(out.path, in.path) && (parent < 0 || inside(dirs[parent].path, out.path)) {
				parent = k
			}
		}
		if parent >= 0 && walked(dirs[parent], in) {
			p := &parts[dirs[parent].part]
			p.Size = max(0, p.Size-in.size)
			p.sizes[dirs[parent].idx] = max(0, p.sizes[dirs[parent].idx]-in.size)
			p.Partial = p.Partial || parts[in.part].Partial
		}
	}
}

func withDays(fss []DiskFilesystem, days map[string]float64) {
	for i := range fss {
		if d, ok := days[fss[i].Mount]; ok {
			fss[i].Days = &d
		}
	}
}

func filesystems(tab mounts.Table, parts []DiskPart) []DiskFilesystem {
	out := []DiskFilesystem{}
	for _, f := range tab.Filesystems() {
		d := DiskFilesystem{Mount: f.Mount, Also: f.Also, Device: f.Device, Fstype: f.Fstype, Stale: f.Stale, Total: f.Total, Used: f.Used, Free: f.Free, Parts: []string{}}
		if len(d.Also) > alsoLimit {
			d.AlsoMore = len(d.Also) - alsoLimit
			d.Also = d.Also[:alsoLimit]
		}
		out = append(out, d)
	}
	counted := make([]int64, len(out))
	for _, p := range parts {
		for j, path := range p.paths {
			i := tab.Holding(path)
			if i < 0 {
				continue
			}
			counted[i] += p.sizes[j]
			out[i].UncountedMax = out[i].UncountedMax || p.Partial || p.Error != ""
			if p.sizes[j] == 0 && (p.engine || len(p.paths) > 1) && !tab.Stale(path) {
				continue
			}
			if !slices.Contains(out[i].Parts, p.Key) {
				out[i].Parts = append(out[i].Parts, p.Key)
			}
		}
	}
	for i := range out {
		if out[i].Stale {
			out[i].UncountedMax = false
			continue
		}
		out[i].Uncounted = max(0, mounts.Bytes(out[i].Used)-counted[i])
	}
	return out
}

func (s *Service) Dirs(ctx context.Context, path string) (DiskDirs, error) {
	if !filepath.IsAbs(path) {
		return DiskDirs{}, invalid("path", "must be an absolute path")
	}
	path = mounts.Resolve(path)
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return DiskDirs{}, invalid("path", "no such directory")
		}
		return DiskDirs{}, err
	}
	if !fi.IsDir() {
		return DiskDirs{}, invalid("path", "not a directory")
	}
	dev, _ := device(fi)
	tab, terr := mounts.Read(ctx)
	if terr != nil {
		tab = mounts.Table{}
	}
	fss := tab.Filesystems()
	other := crosses(tab, dev)
	des, err := os.ReadDir(path)
	if err != nil {
		return DiskDirs{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	out := DiskDirs{Path: path, Entries: []DiskEntry{}}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 4)
	)
	for _, d := range des {
		full := filepath.Join(path, d.Name())
		info, err := d.Info()
		if err != nil {
			continue
		}
		if !d.IsDir() {
			mu.Lock()
			out.Entries = append(out.Entries, DiskEntry{Name: d.Name(), Path: full, Size: usage(info)})
			mu.Unlock()
			continue
		}
		if other(full, info) {
			if g := tab.Owner(full); g >= 0 {
				e := DiskEntry{Name: d.Name(), Path: full, Dir: true, Mount: true, FS: fss[g].Mount}
				if !fss[g].Stale && mounts.Resolve(fss[g].Mount) == full {
					e.FSUsed = mounts.Bytes(fss[g].Used)
				}
				mu.Lock()
				out.Entries = append(out.Entries, e)
				mu.Unlock()
			}
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			n, partial, _ := dirSizeIn(ctx, tab, full)
			mu.Lock()
			out.Entries = append(out.Entries, DiskEntry{Name: d.Name(), Path: full, Dir: true, Size: n, Partial: partial})
			out.Partial = out.Partial || partial
			mu.Unlock()
		})
	}
	wg.Wait()
	slices.SortFunc(out.Entries, func(a, b DiskEntry) int {
		if a.Mount != b.Mount {
			if a.Mount {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.FSUsed, a.FSUsed), cmp.Compare(b.Size, a.Size), cmp.Compare(a.Name, b.Name))
	})
	for _, e := range out.Entries {
		out.Size += e.Size
	}
	if len(out.Entries) > dirsLimit {
		for _, e := range out.Entries[dirsLimit:] {
			out.Other += e.Size
		}
		out.Entries = out.Entries[:dirsLimit]
	}
	return out, nil
}
