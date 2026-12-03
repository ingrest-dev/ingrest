package maint

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/mounts"
)

func fakeMountinfo(t *testing.T, lines ...string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mountinfo")
	write(t, p, strings.Join(lines, "\n")+"\n")
	old := mounts.MountinfoPath
	mounts.MountinfoPath = p
	t.Cleanup(func() { mounts.MountinfoPath = old })
}

func TestFilesystemsPlacePartsByMountTable(t *testing.T) {
	lines := []string{
		"1 0 252:13 / / rw - ext4 /dev/vda1 rw",
		"2 1 252:6 /x-test-opt /x-test-opt rw - ext4 /dev/sdb1 rw",
		"3 1 252:6 /x-test-srv /x-test-srv rw - ext4 /dev/sdb1 rw",
		"4 1 0:50 / /x-test-tmp rw - tmpfs tmpfs rw",
		"5 1 0:51 / /x-test-nfs rw - nfs4 nas:/e rw",
	}
	for i := range 10 {
		lines = append(lines, fmt.Sprintf("%d 1 252:6 /b%d /x-test-bind/%02d rw - ext4 /dev/sdb1 rw", 10+i, i, i))
	}
	tab := mounts.Group(mounts.Parse(strings.Join(lines, "\n")))
	tab.Measure(func(p string) (mounts.Usage, bool) {
		return mounts.Usage{Total: 100, Used: 10, Free: 90}, p != "/x-test-nfs"
	}, nil)
	dirPart := func(key string, paths []string, sizes ...int64) DiskPart {
		return DiskPart{Key: key, paths: paths, sizes: sizes}
	}
	enginePart := func(key string, sizes ...int64) DiskPart {
		p := dirPart(key, []string{"/x-test-opt/docker", "/x-test-home/u/.local/share/docker"}, sizes...)
		p.engine = true
		return p
	}
	parts := []DiskPart{
		enginePart(PartImages, 5, 3),
		enginePart(PartVolumes, 2, 1),
		enginePart(PartBuildCache, 4, 0),
		enginePart(PartContainerLogs, 0, 0),
		dirPart(PartJournal, []string{"/var/log/journal", "/run/log/journal"}, 5, 0),
		dirPart(PartPanel, []string{"/x-test-opt/ingrest/data"}, 1),
		dirPart(PartWebLogs, []string{"/x-test-srv/logs"}, 1),
		dirPart(PartTrash, []string{"/x-test-tmp/trash"}, 1),
		{Key: PartRecordings},
		dirPart(PartBackups, []string{"/x-test-nfs/b", "/x-test-opt/backups", "/x-test-gone"}, 0, 2, 0),
	}
	parts[4].Partial = true
	fss := filesystems(tab, parts)
	if len(fss) != 3 || fss[0].Mount != "/" || fss[1].Mount != "/x-test-nfs" || fss[2].Mount != "/x-test-opt" {
		t.Fatalf("filesystems %+v", fss)
	}
	if want := []string{PartImages, PartVolumes, PartJournal}; !slices.Equal(fss[0].Parts, want) {
		t.Fatalf("root parts %v, want %v (rootless engine root lives there, without build cache)", fss[0].Parts, want)
	}
	if !fss[1].Stale || fss[1].Total != 0 || !slices.Equal(fss[1].Parts, []string{PartBackups}) || slices.Contains(fss[0].Parts, PartBackups) {
		t.Fatalf("hung nfs %+v, want it listed as stale with its part", fss[1])
	}
	opt := fss[2]
	if want := []string{PartImages, PartVolumes, PartBuildCache, PartPanel, PartWebLogs, PartBackups}; !slices.Equal(opt.Parts, want) {
		t.Fatalf("opt parts %v, want %v", opt.Parts, want)
	}
	if len(opt.Also) != alsoLimit || opt.AlsoMore != 11-alsoLimit || opt.Also[0] != "/x-test-bind/00" {
		t.Fatalf("also %v more %d", opt.Also, opt.AlsoMore)
	}
	if fss[0].Uncounted != 1 || !fss[0].UncountedMax {
		t.Fatalf("root uncounted %d max %v, want 10 used - 9 in parts, an upper bound behind the partial journal", fss[0].Uncounted, fss[0].UncountedMax)
	}
	if fss[1].Uncounted != 0 || fss[1].UncountedMax {
		t.Fatalf("a stale filesystem has no known gap: %+v", fss[1])
	}
	if opt.Uncounted != 0 || opt.UncountedMax {
		t.Fatalf("engine sizes above used clamp the gap at 0: %+v", opt)
	}
}

func TestFilesystemsUncountedIsABoundBehindAFailedPart(t *testing.T) {
	tab := mounts.Group(mounts.Parse("1 0 252:13 / / rw - ext4 /dev/vda1 rw\n"))
	tab.Measure(func(string) (mounts.Usage, bool) { return mounts.Usage{Total: 100, Used: 10, Free: 90}, true }, nil)
	images := DiskPart{Key: PartImages, Error: "engine down", engine: true, paths: []string{"/x-test-docker"}, sizes: []int64{0}}
	fss := filesystems(tab, []DiskPart{images})
	if len(fss) != 1 || fss[0].Uncounted != 10 || !fss[0].UncountedMax {
		t.Fatalf("a part that failed to measure leaves the gap an upper bound: %+v", fss)
	}
}

func TestDirsListsMountPointsWithoutCounting(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"data", "pseudo", "plain", "share", "bind"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(root, "data", "big"), strings.Repeat("d", 256<<10))
	write(t, filepath.Join(root, "plain", "f"), strings.Repeat("p", 64<<10))
	fakeMountinfo(t,
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw",
		fmt.Sprintf("2 1 8:17 / %s/data rw - ext4 /dev/sdb1 rw", root),
		fmt.Sprintf("3 1 0:5 / %s/pseudo rw - proc proc rw", root),
		fmt.Sprintf("4 1 0:60 / %s/share rw - nfs4 nas:/e rw", root),
		fmt.Sprintf("5 1 8:17 /sub %s/bind rw - ext4 /dev/sdb1 rw", root),
	)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	s, _, _ := newService(t, time.Now())
	steps := []string{root, filepath.Join(root, "data"), link, root}
	for _, path := range steps {
		d, err := s.Dirs(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		var sum int64
		for _, e := range d.Entries {
			sum += e.Size
			if e.Name == "pseudo" {
				t.Fatalf("%s: pseudo filesystem listed: %+v", path, d.Entries)
			}
			if e.Mount && (e.Size != 0 || !e.Dir) {
				t.Fatalf("%s: mount point counted: %+v", path, e)
			}
		}
		if sum != d.Size {
			t.Fatalf("%s: size %d, entries sum %d", path, d.Size, sum)
		}
		if d.Path != root && path != link {
			if len(d.Entries) != 1 || d.Entries[0].Name != "big" || d.Entries[0].Mount {
				t.Fatalf("inside the mount: %+v", d.Entries)
			}
			continue
		}
		if d.Path != root {
			t.Fatalf("%s: path %s, want the resolved %s", path, d.Path, root)
		}
		var names []string
		for _, e := range d.Entries {
			names = append(names, e.Name)
		}
		top := slices.Clone(names[:min(2, len(names))])
		slices.Sort(top)
		if len(names) != 4 || !slices.Equal(top, []string{"data", "share"}) || names[2] != "bind" || names[3] != "plain" ||
			d.Entries[0].FSUsed < d.Entries[1].FSUsed {
			t.Fatalf("%s: order %v, want mount points first, own filesystems by used space: %+v", path, names, d.Entries)
		}
		for _, e := range d.Entries[:3] {
			fs := map[string]string{"data": root + "/data", "share": root + "/share", "bind": root + "/data"}[e.Name]
			if !e.Mount || e.FS != fs || (e.FSUsed > 0) != (e.Name != "bind") {
				t.Fatalf("%s: %s belongs to %s, used shown only on its main mount: %+v", path, e.Name, fs, e)
			}
		}
		if d.Size >= 256<<10 {
			t.Fatalf("%s: root listing %+v size %d", path, d.Entries, d.Size)
		}
	}
	mounts.MountinfoPath = filepath.Join(root, "missing")
	d, err := s.Dirs(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range d.Entries {
		if e.Mount {
			t.Fatalf("without a mount table nothing on this device is a mount point: %+v", e)
		}
	}
	if len(d.Entries) != 5 || d.Size < 256<<10 {
		t.Fatalf("without a mount table every directory of the device is counted: %+v size %d", d.Entries, d.Size)
	}
}

func TestSubtractNestedKeepsTotalEqualToUnion(t *testing.T) {
	files := map[string]int64{
		"/var/log/syslog":             7,
		"/var/log/journal/a":          50,
		"/var/log/ingrest/access.log": 11,
		"/opt/data/ingrest.db":        100,
		"/opt/data/recordings/r1":     13,
		"/opt/data/trash/x":           17,
		"/opt/data/backups/repo/p":    40,
		"/opt/data/backups/loose":     9,
		"/srv/backups/p":              23,
		"/run/log/journal/b":          3,
	}
	under := func(dir string) int64 {
		var n int64
		for f, size := range files {
			if fsutil.Within(dir, f) {
				n += size
			}
		}
		return n
	}
	steps := []dirTarget{
		{PartVarLog, []string{"/var/log"}},
		{PartJournal, []string{"/var/log/journal", "/run/log/journal"}},
		{PartWebLogs, []string{"/var/log/ingrest"}},
		{PartPanel, []string{"/opt/data"}},
		{PartRecordings, []string{"/opt/data/recordings"}},
		{PartBackups, []string{"/opt/data/backups/repo", "/srv/backups"}},
		{PartTrash, []string{"/opt/data/trash"}},
		{PartAptCache, []string{"/opt/data/backups"}},
	}
	var targets []dirTarget
	for _, step := range steps {
		targets = append(targets, step)
		var parts []DiskPart
		covered := map[string]bool{}
		for _, tg := range targets {
			p := DiskPart{Key: tg.key, paths: tg.paths}
			for _, path := range tg.paths {
				n := under(path)
				p.sizes = append(p.sizes, n)
				p.Size += n
				for f := range files {
					if fsutil.Within(path, f) {
						covered[f] = true
					}
				}
			}
			parts = append(parts, p)
		}
		reversed := slices.Clone(parts)
		for i := range reversed {
			reversed[i].sizes = slices.Clone(reversed[i].sizes)
		}
		slices.Reverse(reversed)
		subtractNested(mounts.Table{}, parts)
		subtractNested(mounts.Table{}, reversed)
		for _, r := range reversed {
			if i := slices.IndexFunc(parts, func(p DiskPart) bool { return p.Key == r.Key }); parts[i].Size != r.Size {
				t.Fatalf("after %s: %s depends on the order: %d vs %d", step.key, r.Key, parts[i].Size, r.Size)
			}
		}
		own := map[string]int64{}
		for f, size := range files {
			best, bestPath := "", ""
			for _, tg := range targets {
				for _, path := range tg.paths {
					if fsutil.Within(path, f) && len(path) > len(bestPath) {
						best, bestPath = tg.key, path
					}
				}
			}
			if best != "" {
				own[best] += size
			}
		}
		var total, union int64
		for _, p := range parts {
			if p.Size != own[p.Key] {
				t.Fatalf("after %s: %s is %d, its own files hold %d", step.key, p.Key, p.Size, own[p.Key])
			}
			var paths int64
			for _, n := range p.sizes {
				paths += n
			}
			if paths != p.Size {
				t.Fatalf("after %s: %s paths hold %d, the part %d: per-filesystem sums would count nested parts twice", step.key, p.Key, paths, p.Size)
			}
			total += p.Size
		}
		for f := range covered {
			union += files[f]
		}
		if total != union {
			t.Fatalf("after %s: parts sum to %d, the directories hold %d: %+v", step.key, total, union, parts)
		}
	}
}

func TestMeasuredPartsCountEveryFileOnce(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for f, n := range map[string]int{
		"data/db": 64, "data/repo/p": 32, "data/repo/x/q": 16, "data/backups/b": 128, "srv/syslog": 8, "srv/logs/access": 24,
	} {
		path := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, path, strings.Repeat("x", n<<10))
	}
	link := filepath.Join(root, "logs-link")
	if err := os.Symlink(filepath.Join(root, "srv/logs"), link); err != nil {
		t.Fatal(err)
	}
	fakeMountinfo(t,
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw",
		fmt.Sprintf("2 1 8:17 / %s/data/backups rw - ext4 /dev/sdb1 rw", root),
		fmt.Sprintf("3 1 0:60 / %s/share rw - nfs4 nas:/e rw", root),
	)
	tab := mounts.Group(mounts.Parse(fmt.Sprintf("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:17 / %s/data/backups rw - ext4 /dev/sdb1 rw\n3 1 0:60 / %s/share rw - nfs4 nas:/e rw\n", root, root)))
	tab.Measure(func(p string) (mounts.Usage, bool) {
		return mounts.Usage{Total: 100, Used: 1, Free: 99}, p != root+"/share"
	}, nil)
	size := func(rel string) int64 {
		n, _, err := dirSizeIn(t.Context(), tab, filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	targets := []dirTarget{
		{PartPanel, []string{root + "/data"}},
		{PartBackups, []string{root + "/data/repo/x", root + "/data/backups", root + "/data/repo", root + "/data/repo/", root + "/share/b"}},
		{PartVarLog, []string{root + "/srv"}},
		{PartWebLogs, []string{link}},
	}
	want := map[string]int64{
		PartPanel:   size("data") - size("data/repo"),
		PartBackups: size("data/repo") + size("data/backups"),
		PartVarLog:  size("srv") - size("srv/logs"),
		PartWebLogs: size("srv/logs"),
	}
	for _, order := range [][]int{{0, 1, 2, 3}, {3, 2, 1, 0}, {1, 3, 0, 2}} {
		var tg []dirTarget
		for _, i := range order {
			tg = append(tg, targets[i])
		}
		parts := measureDirs(t.Context(), tab, tg)
		subtractNested(tab, parts)
		for _, p := range parts {
			if p.Size != want[p.Key] {
				t.Fatalf("order %v: %s is %d, want %d (paths %v)", order, p.Key, p.Size, want[p.Key], p.paths)
			}
		}
		b := parts[slices.IndexFunc(parts, func(p DiskPart) bool { return p.Key == PartBackups })]
		if !b.Partial || b.Error != errNotResponding {
			t.Fatalf("order %v: backups on a hung share %+v, want partial with an error", order, b)
		}
		fss := filesystems(tab, parts)
		share := fss[slices.IndexFunc(fss, func(f DiskFilesystem) bool { return f.Mount == root+"/share" })]
		if !share.Stale || !slices.Equal(share.Parts, []string{PartBackups}) {
			t.Fatalf("order %v: share %+v", order, share)
		}
	}
}
