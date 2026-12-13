package mounts

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"

	"golang.org/x/sys/unix"
)

const statTimeout = 2 * time.Second

var MountinfoPath = "/proc/self/mountinfo"

type Entry struct {
	ID     string
	Parent string
	Dev    string
	Root   string
	Mount  string
	Fstype string
	Source string
	Subvol string
}

type FS struct {
	Mount  string
	Also   []string
	Device string
	Fstype string
	Remote bool
	Stale  bool
	Total  uint64
	Used   uint64
	Free   uint64
	Inodes uint64
	IUsed  uint64
}

type Usage struct {
	Total, Used, Free, Inodes, IUsed uint64
}

type Table struct {
	entries []Entry
	visible []bool
	group   []int
	members [][]int
	fss     []FS
	points  map[string]bool
}

var pseudo = map[string]bool{
	"proc": true, "sysfs": true, "devtmpfs": true, "devpts": true, "tmpfs": true, "ramfs": true,
	"cgroup": true, "cgroup2": true, "securityfs": true, "pstore": true, "efivarfs": true, "bpf": true,
	"debugfs": true, "tracefs": true, "configfs": true, "fusectl": true, "mqueue": true, "hugetlbfs": true,
	"autofs": true, "binfmt_misc": true, "nsfs": true, "rpc_pipefs": true, "nfsd": true, "selinuxfs": true,
	"squashfs": true, "iso9660": true, "udf": true, "overlay": true, "aufs": true, "devfs": true, "rootfs": true,
	"fuse.lxcfs": true, "fuse.gvfsd-fuse": true, "fuse.portal": true, "fuse.snapfuse": true,
	"fuse.fuse-overlayfs": true, "fuse.squashfuse": true, "fuse.xdg-document-portal": true,
}

var network = map[string]bool{
	"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "smbfs": true, "ceph": true,
	"glusterfs": true, "afs": true, "davfs": true, "lustre": true, "beegfs": true, "gpfs": true,
	"fuse.sshfs": true, "fuse.rclone": true, "fuse.s3fs": true, "fuse.gcsfuse": true, "fuse.goofys": true,
	"fuse.curlftpfs": true, "fuse.glusterfs": true, "fuse.ceph-fuse": true, "fuse.juicefs": true,
	"fuse.davfs2": true, "fuse.smbnetfs": true, "fuse.mountpoint-s3": true, "fuse.geesefs": true,
}

func remote(fstype string) bool {
	return network[fstype]
}

var layered = map[string]bool{"overlay": true, "aufs": true, "fuse.fuse-overlayfs": true}

var system = []string{"/proc", "/sys", "/dev", "/snap"}

func Parse(raw string) []Entry {
	var out []Entry
	for line := range strings.SplitSeq(raw, "\n") {
		f := strings.Fields(line)
		sep := slices.Index(f, "-")
		if sep < 6 || len(f) < sep+3 {
			continue
		}
		e := Entry{ID: f[0], Parent: f[1], Dev: f[2], Root: unescape(f[3]), Mount: unescape(f[4]), Fstype: f[sep+1], Source: unescape(f[sep+2])}
		if len(f) > sep+3 {
			for o := range strings.SplitSeq(f[sep+3], ",") {
				if v, ok := strings.CutPrefix(o, "subvol="); ok {
					e.Subvol = unescape(v)
				}
			}
		}
		out = append(out, e)
	}
	return out
}

func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func storage(e Entry) bool {
	if under(e.Mount, system) {
		return false
	}
	if layered[e.Fstype] {
		return e.Mount == "/"
	}
	if e.Fstype == "zfs" && strings.Contains(e.Source, "@") {
		return false
	}
	return !pseudo[e.Fstype]
}

func under(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return fsutil.Within(d, path) })
}

func pool(e Entry) string {
	p, _, _ := strings.Cut(e.Source, "/")
	return p
}

func key(e Entry, pools map[string]Usage, datasets map[string]string) string {
	if e.Fstype != "zfs" {
		return e.Dev
	}
	if _, ok := pools[pool(e)]; ok {
		return "zfs:" + pool(e)
	}
	for ds := e.Source; ; {
		i := strings.LastIndexByte(ds, '/')
		if i < 0 {
			return e.Dev
		}
		ds = ds[:i]
		if dev, ok := datasets[ds]; ok {
			return dev
		}
	}
}

func whole(e Entry) bool {
	return e.Root == "/" || (e.Subvol != "" && e.Root == e.Subvol)
}

func depth(p string) int {
	if p == "/" {
		return 0
	}
	return strings.Count(p, "/")
}

func better(a, b Entry) int {
	if wa, wb := whole(a), whole(b); wa != wb {
		if wa {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(depth(a.Mount), depth(b.Mount)), cmp.Compare(len(a.Mount), len(b.Mount)), cmp.Compare(a.Mount, b.Mount))
}

func ancestors(p string) []string {
	var out []string
	for p != "/" && p != "." && p != "" {
		out = append(out, p)
		p = filepath.Dir(p)
	}
	return append(out, "/")
}

func visibility(entries []Entry) []bool {
	byID := map[string]int{}
	byPath := map[string][]int{}
	for i, e := range entries {
		byID[e.ID] = i
		byPath[e.Mount] = append(byPath[e.Mount], i)
	}
	chain := func(i int) map[int]bool {
		seen := map[int]bool{}
		for {
			p, ok := byID[entries[i].Parent]
			if !ok || seen[p] {
				return seen
			}
			seen[p] = true
			i = p
		}
	}
	out := make([]bool, len(entries))
	for i, e := range entries {
		out[i] = true
		var parents map[int]bool
		for _, a := range ancestors(e.Mount) {
			for _, j := range byPath[a] {
				if j <= i {
					continue
				}
				if parents == nil {
					parents = chain(i)
				}
				if !parents[j] {
					out[i] = false
				}
			}
		}
	}
	for _, e := range entries {
		if p, ok := byID[e.Parent]; ok && entries[p].Mount == e.Mount {
			out[p] = false
		}
	}
	return out
}

func Group(entries []Entry) Table {
	return group(entries, nil)
}

func group(entries []Entry, pools map[string]Usage) Table {
	t := Table{entries: entries, visible: visibility(entries), group: make([]int, len(entries)), points: map[string]bool{}}
	byKey := map[string]int{}
	datasets := map[string]string{}
	for i, e := range entries {
		if t.visible[i] && e.Fstype == "zfs" && storage(e) {
			datasets[e.Source] = e.Dev
		}
	}
	for i, e := range entries {
		t.group[i] = -1
		if !t.visible[i] {
			continue
		}
		t.points[e.Mount] = true
		if !storage(e) {
			continue
		}
		k := key(e, pools, datasets)
		g, ok := byKey[k]
		if !ok {
			g = len(t.members)
			byKey[k] = g
			t.members = append(t.members, nil)
		}
		t.members[g] = append(t.members[g], i)
	}
	for _, m := range t.members {
		slices.SortStableFunc(m, func(a, b int) int { return better(entries[a], entries[b]) })
	}
	slices.SortFunc(t.members, func(a, b []int) int { return cmp.Compare(entries[a[0]].Mount, entries[b[0]].Mount) })
	for g, m := range t.members {
		rep := entries[m[0]]
		f := FS{Mount: rep.Mount, Device: rep.Source, Fstype: rep.Fstype, Remote: remote(rep.Fstype), Stale: true}
		if _, ok := pools[pool(rep)]; ok && rep.Fstype == "zfs" {
			f.Device = pool(rep)
		}
		for _, i := range m {
			t.group[i] = g
			if p := entries[i].Mount; p != f.Mount && !slices.Contains(f.Also, p) {
				f.Also = append(f.Also, p)
			}
		}
		slices.Sort(f.Also)
		t.fss = append(t.fss, f)
	}
	return t
}

func (t *Table) Measure(stat func(path string) (Usage, bool), pools map[string]Usage) {
	usage := make([]Usage, len(t.fss))
	stated := make([]bool, len(t.fss))
	var wg sync.WaitGroup
	for g, m := range t.members {
		rep := t.entries[m[0]]
		if u, ok := pools[pool(rep)]; ok && rep.Fstype == "zfs" {
			usage[g], stated[g] = u, u.Total > 0
			continue
		}
		wg.Go(func() { usage[g], stated[g] = stat(rep.Mount) })
	}
	wg.Wait()
	keep := make([]int, len(t.fss))
	var fss []FS
	var members [][]int
	for g := range t.fss {
		u := usage[g]
		f := t.fss[g]
		if stated[g] && u.Total == 0 {
			keep[g] = -1
			continue
		}
		f.Stale = !stated[g]
		if !f.Stale {
			f.Total, f.Used, f.Free, f.Inodes, f.IUsed = u.Total, u.Used, u.Free, u.Inodes, u.IUsed
		}
		keep[g] = len(fss)
		fss = append(fss, f)
		members = append(members, t.members[g])
	}
	for i, g := range t.group {
		if g >= 0 {
			t.group[i] = keep[g]
		}
	}
	t.fss, t.members = fss, members
}

func Load() (Table, error) {
	raw, err := os.ReadFile(MountinfoPath)
	if err != nil {
		return Table{}, err
	}
	return Group(Parse(string(raw))), nil
}

func Read(ctx context.Context) (Table, error) {
	raw, err := os.ReadFile(MountinfoPath)
	if err != nil {
		return Table{}, err
	}
	entries := Parse(string(raw))
	var pools map[string]Usage
	fresh := true
	if slices.ContainsFunc(entries, func(e Entry) bool { return e.Fstype == "zfs" && storage(e) }) {
		pools, fresh = zfsPools(ctx)
	}
	t := group(entries, pools)
	if !fresh {
		unknown := make(map[string]Usage, len(pools))
		for k := range pools {
			unknown[k] = Usage{}
		}
		pools = unknown
	}
	t.Measure(func(p string) (Usage, bool) { return statOK(ctx, p) }, pools)
	return t, nil
}

var zfsCommand = []string{"zfs", "list", "-Hp", "-d", "0", "-o", "name,used,available"}

var lastPools struct {
	sync.Mutex
	pools  map[string]Usage
	logged time.Time
}

func zfsPools(ctx context.Context) (map[string]Usage, bool) {
	ctx, cancel := context.WithTimeout(ctx, statTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, zfsCommand[0], zfsCommand[1:]...).Output()
	lastPools.Lock()
	defer lastPools.Unlock()
	if err == nil {
		lastPools.pools = parseZFSList(string(out))
		return lastPools.pools, true
	}
	if lastPools.pools != nil && time.Since(lastPools.logged) > time.Hour {
		lastPools.logged = time.Now()
		slog.Warn("zfs list failed, pool sizes are stale", "err", err)
	}
	return lastPools.pools, false
}

func parseZFSList(raw string) map[string]Usage {
	pools := map[string]Usage{}
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 {
			continue
		}
		used, err1 := strconv.ParseUint(f[1], 10, 64)
		free, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		pools[f[0]] = Usage{Total: used + free, Used: used, Free: free}
	}
	return pools
}

func (t Table) Filesystems() []FS {
	return slices.Clone(t.fss)
}

func (t Table) entry(path string) int {
	best := -1
	for i, e := range t.entries {
		if !t.visible[i] || !fsutil.Within(e.Mount, path) {
			continue
		}
		if best < 0 || len(e.Mount) >= len(t.entries[best].Mount) {
			best = i
		}
	}
	return best
}

func Resolve(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, rest)
		}
		rest = filepath.Join(filepath.Base(path), rest)
		path = parent
	}
}

func (t Table) Owner(path string) int {
	return t.Holding(Resolve(path))
}

func (t Table) Holding(path string) int {
	i := t.entry(filepath.Clean(path))
	if i < 0 {
		return -1
	}
	return t.group[i]
}

func (t Table) Stale(path string) bool {
	g := t.Holding(path)
	return g >= 0 && t.fss[g].Stale
}

func (t Table) Below(dir string) []string {
	dir = filepath.Clean(dir)
	var out []string
	for i, e := range t.entries {
		if t.visible[i] && e.Mount != dir && fsutil.Within(dir, e.Mount) && !slices.Contains(out, e.Mount) {
			out = append(out, e.Mount)
		}
	}
	return out
}

func (t Table) MountPoint(path string) bool {
	return t.points[filepath.Clean(path)]
}

type statCall struct {
	start time.Time
	done  chan struct{}
	u     Usage
	err   error
}

var ErrNotResponding = errors.New("the filesystem is not responding")

func (c *statCall) run(path string) {
	defer func() {
		inflight.Delete(path)
		close(c.done)
	}()
	var st unix.Statfs_t
	if c.err = statfs(path, &st); c.err != nil {
		return
	}
	var ok bool
	if c.u, ok = usageOf(st); !ok {
		c.err = errors.New("no block size")
	}
}

var (
	inflight sync.Map
	statfs   = unix.Statfs
)

func usageOf(st unix.Statfs_t) (Usage, bool) {
	bs := st.Frsize
	if bs <= 0 {
		bs = st.Bsize
	}
	if bs <= 0 {
		return Usage{}, false
	}
	b := uint64(bs)
	return Usage{
		Total:  st.Blocks * b,
		Used:   (st.Blocks - st.Bfree) * b,
		Free:   st.Bavail * b,
		Inodes: st.Files,
		IUsed:  st.Files - st.Ffree,
	}, true
}

func gone(err error) bool {
	return errors.Is(err, unix.ENOTCONN) || errors.Is(err, unix.ESTALE) || errors.Is(err, unix.EIO) ||
		errors.Is(err, unix.EHOSTDOWN) || errors.Is(err, unix.ETIMEDOUT) || errors.Is(err, unix.EHOSTUNREACH)
}

func statOK(ctx context.Context, path string) (Usage, bool) {
	u, err := StatPath(ctx, path)
	return u, !gone(err) && !errors.Is(err, ErrNotResponding)
}

func StatPath(ctx context.Context, path string) (Usage, error) {
	c := &statCall{start: time.Now(), done: make(chan struct{})}
	if v, busy := inflight.LoadOrStore(path, c); busy {
		if prev, ok := v.(*statCall); ok {
			c = prev
		}
		if time.Since(c.start) >= statTimeout {
			return Usage{}, ErrNotResponding
		}
	} else {
		go c.run(path)
	}
	ctx, cancel := context.WithTimeout(ctx, statTimeout-time.Since(c.start))
	defer cancel()
	select {
	case <-c.done:
		return c.u, c.err
	case <-ctx.Done():
		return Usage{}, ErrNotResponding
	}
}

func Bytes(v uint64) int64 {
	return int64(min(v, math.MaxInt64))
}
