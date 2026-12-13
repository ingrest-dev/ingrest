package mounts

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func fixedStat(sizes map[string]Usage) func(string) (Usage, bool) {
	return func(p string) (Usage, bool) {
		u, ok := sizes[p]
		return u, ok
	}
}

const lxc = `1150 694 252:13 / / rw,noatime shared:867 - ext4 /dev/mapper/pve-vm--200--disk--0 rw,lazytime
1158 1150 252:6 /opt /opt rw,noatime shared:868 master:49 - ext4 /dev/mapper/pve-pro rw,lazytime
1160 1150 252:6 /evo /mnt/pve/evo rw,noatime shared:869 master:49 - ext4 /dev/mapper/pve-pro rw,lazytime
1166 1150 252:6 /srv /srv rw,noatime shared:870 master:49 - ext4 /dev/mapper/pve-pro rw,lazytime
1168 1150 0:129 / /dev rw,relatime shared:871 - tmpfs none rw,size=492k
1169 1150 0:130 / /proc rw,nosuid shared:878 - proc proc rw
1170 1169 0:44 /proc/cpuinfo /proc/cpuinfo rw - fuse.lxcfs lxcfs rw
1171 1150 0:55 / /tmp rw - tmpfs tmpfs rw
1172 1150 252:6 /opt/artisan /home/artisan rw,noatime - ext4 /dev/mapper/pve-pro rw
1173 1158 0:300 / /opt/docker/overlay2/abc/merged rw - overlay overlay rw,lowerdir=/x
1174 1150 0:301 / /run/docker/netns/default rw - nsfs nsfs rw
`

func TestLXCBindMountsShareOneFilesystem(t *testing.T) {
	tab := build(Parse(lxc), fixedStat(map[string]Usage{
		"/":    {Total: 10, Used: 5, Free: 5},
		"/opt": {Total: 1200, Used: 1000, Free: 200},
	}), nil)
	got := tab.Filesystems()
	if len(got) != 2 {
		t.Fatalf("filesystems %+v, want / and /opt", got)
	}
	if got[0].Mount != "/" || got[0].Total != 10 {
		t.Fatalf("root %+v", got[0])
	}
	opt := got[1]
	if opt.Mount != "/opt" || opt.Device != "/dev/mapper/pve-pro" || opt.Total != 1200 {
		t.Fatalf("opt %+v", opt)
	}
	if want := []string{"/home/artisan", "/mnt/pve/evo", "/srv"}; !slices.Equal(opt.Also, want) {
		t.Fatalf("also %v, want %v", opt.Also, want)
	}
	for path, want := range map[string]int{
		"/opt/docker":                      1,
		"/srv/sites/a":                     1,
		"/home/artisan/x":                  1,
		"/var/lib":                         0,
		"/":                                0,
		"/tmp/x":                           -1,
		"/proc/cpuinfo":                    -1,
		"/opt/docker/overlay2/abc/merged/": -1,
	} {
		if got := tab.Owner(path); got != want {
			t.Errorf("owner(%s) = %d, want %d", path, got, want)
		}
	}
	if !tab.MountPoint("/srv") || tab.MountPoint("/srv/sites") {
		t.Fatal("mount points")
	}
}

func TestBtrfsSubvolumesAreOneFilesystem(t *testing.T) {
	raw := `30 1 0:27 /@ / rw - btrfs /dev/sda2 rw,subvol=/@
31 30 0:27 /@home /home rw - btrfs /dev/sda2 rw,subvol=/@home
32 30 0:27 / /mnt/top rw - btrfs /dev/sda2 rw,subvolid=5,subvol=/
33 30 0:27 /@/var/www /srv/www rw - btrfs /dev/sda2 rw,subvol=/@
34 30 8:1 / /boot/efi rw - vfat /dev/sda1 rw
`
	tab := build(Parse(raw), fixedStat(map[string]Usage{"/": {Total: 100, Used: 40, Free: 60}, "/boot/efi": {Total: 1, Used: 1}}), nil)
	got := tab.Filesystems()
	if len(got) != 2 || got[0].Mount != "/" || got[1].Mount != "/boot/efi" {
		t.Fatalf("filesystems %+v", got)
	}
	if want := []string{"/home", "/mnt/top", "/srv/www"}; !slices.Equal(got[0].Also, want) {
		t.Fatalf("also %v", got[0].Also)
	}
	if tab.Owner("/home/u") != 0 || tab.Owner("/boot/efi/EFI") != 1 {
		t.Fatal("owners")
	}
}

func TestZFSDatasetsGroupIntoPool(t *testing.T) {
	raw := `40 1 0:40 / / rw - zfs rpool/ROOT/debian rw
41 40 0:41 / /var/lib/docker rw - zfs rpool/docker rw
42 40 0:42 / /tank rw - zfs tank rw
43 40 0:41 /volumes /srv/vol rw - zfs rpool/docker rw
44 41 0:43 / /var/lib/docker/zfs/graph/abc rw - zfs rpool/docker/abc rw
45 42 0:44 / /tank/.zfs/snapshot/daily rw - zfs tank@daily rw
`
	sizes := map[string]Usage{
		"/":               {Total: 70, Used: 20, Free: 50},
		"/var/lib/docker": {Total: 80, Used: 30, Free: 50},
		"/tank":           {Total: 500, Used: 100, Free: 400},
	}
	pools := parseZFSList("rpool\t900\t100\ntank\t300\t700\nbroken line\n")
	tab := build(Parse(raw), fixedStat(sizes), pools)
	got := tab.Filesystems()
	if len(got) != 2 {
		t.Fatalf("filesystems %+v", got)
	}
	root := got[0]
	if root.Mount != "/" || root.Device != "rpool" || root.Used != 900 || root.Free != 100 || root.Total != 1000 || root.Stale {
		t.Fatalf("rpool %+v, want the pool numbers from zfs list", root)
	}
	if want := []string{"/srv/vol", "/var/lib/docker", "/var/lib/docker/zfs/graph/abc"}; !slices.Equal(root.Also, want) {
		t.Fatalf("also %v", root.Also)
	}
	if slices.Contains(got[1].Also, "/tank/.zfs/snapshot/daily") {
		t.Fatal("snapshot listed as a mount of the pool")
	}
	if tab.Owner("/var/lib/docker/image") != 0 || tab.Owner("/tank/a") != 1 {
		t.Fatal("owners")
	}

	fallback := build(Parse(raw), fixedStat(sizes), nil)
	var mounts []string
	for _, f := range fallback.Filesystems() {
		mounts = append(mounts, f.Mount)
	}
	if want := []string{"/", "/tank", "/var/lib/docker"}; !slices.Equal(mounts, want) {
		t.Fatalf("without zfs list every dataset is its own filesystem, got %v", mounts)
	}
	if f := fallback.Filesystems()[0]; f.Used != 20 || f.Total != 70 || f.Device != "rpool/ROOT/debian" {
		t.Fatalf("root dataset %+v", f)
	}
	if fallback.Owner("/srv/vol/x") != 2 || fallback.Owner("/etc") != 0 {
		t.Fatal("owners without zfs list")
	}

	stale := map[string]Usage{"rpool": {}, "tank": {}}
	for _, f := range build(Parse(raw), fixedStat(sizes), stale).Filesystems() {
		if !f.Stale || f.Used != 0 {
			t.Fatalf("pool without fresh numbers %+v, want stale", f)
		}
	}
}

func TestDockerOnSeparateDiskAndLayeredRoot(t *testing.T) {
	raw := `20 1 0:20 / / rw - overlay overlay rw,lowerdir=/ro
21 20 8:17 / /data rw - xfs /dev/sdb1 rw
22 20 8:17 /docker /var/lib/docker rw - xfs /dev/sdb1 rw
23 22 0:60 / /var/lib/docker/overlay2/x/merged rw - overlay overlay rw
24 20 7:0 / /snap/core/1 ro - squashfs /dev/loop0 ro
25 20 0:61 / /mnt/share rw - nfs4 nas:/export rw
26 20 0:62 / /mnt/sshfs rw - fuse.sshfs u@h:/ rw
27 20 8:33 / /mnt/my\040disk rw - ext4 /dev/sdc1 rw
`
	tab := build(Parse(raw), fixedStat(map[string]Usage{
		"/": {Total: 5}, "/data": {Total: 50}, "/mnt/share": {Total: 9}, "/mnt/my disk": {Total: 7},
	}), nil)
	var mounts []string
	for _, f := range tab.Filesystems() {
		mounts = append(mounts, f.Mount)
	}
	if want := []string{"/", "/data", "/mnt/my disk", "/mnt/share", "/mnt/sshfs"}; !slices.Equal(mounts, want) {
		t.Fatalf("mounts %v, want %v", mounts, want)
	}
	for _, f := range tab.Filesystems() {
		if f.Remote != (f.Mount == "/mnt/share" || f.Mount == "/mnt/sshfs") {
			t.Fatalf("%s remote %v", f.Mount, f.Remote)
		}
		if f.Stale != (f.Mount == "/mnt/sshfs") {
			t.Fatalf("%s stale %v: only the mount without usage is stale", f.Mount, f.Stale)
		}
	}
	if tab.Owner("/var/lib/docker/volumes") != 1 {
		t.Fatal("docker root belongs to /data")
	}
}

func TestLaterMountOnSamePathWins(t *testing.T) {
	raw := `1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / /data rw - ext4 /dev/sda2 rw
3 1 8:3 / /data rw - ext4 /dev/sda3 rw
`
	tab := build(Parse(raw), fixedStat(map[string]Usage{"/": {Total: 1}, "/data": {Total: 2}}), nil)
	if fs := tab.Filesystems(); len(fs) != 2 || fs[1].Device != "/dev/sda3" {
		t.Fatalf("filesystems %+v, want the top mount of /data only", fs)
	}
	if g := tab.Owner("/data/x"); g < 0 || tab.Filesystems()[g].Mount != "/data" {
		t.Fatalf("owner %d", g)
	}
}

func TestParseSkipsBrokenLines(t *testing.T) {
	if got := Parse("garbage\n1 2 3\n\n"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestConcurrentStatSharesOneCall(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	oks := make(chan bool, n)
	for range n {
		go func() {
			_, ok := statOK(t.Context(), dir)
			oks <- ok
		}()
	}
	for range n {
		if !<-oks {
			t.Fatal("a concurrent stat of the same path failed")
		}
	}
}

func TestMountUnderLaterParentMountIsHidden(t *testing.T) {
	raw := `1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / /data/x rw - ext4 /dev/sdb1 rw
3 1 8:3 / /data rw - ext4 /dev/sdc1 rw
4 3 8:4 / /data/y rw - ext4 /dev/sdd1 rw
5 1 0:9 / /run/media/u/usb rw - exfat /dev/sde1 rw
6 1 0:10 / /run/user/0 rw - tmpfs tmpfs rw
`
	tab := build(Parse(raw), fixedStat(map[string]Usage{"/": {Total: 1}, "/data": {Total: 2}, "/data/x": {Total: 3}, "/data/y": {Total: 4}, "/run/media/u/usb": {Total: 5}}), nil)
	var mounts []string
	for _, f := range tab.Filesystems() {
		mounts = append(mounts, f.Mount)
	}
	if want := []string{"/", "/data", "/data/y", "/run/media/u/usb"}; !slices.Equal(mounts, want) {
		t.Fatalf("mounts %v, want %v", mounts, want)
	}
	if tab.MountPoint("/data/x") || !tab.MountPoint("/data/y") {
		t.Fatal("hidden /data/x still counts as a mount point")
	}
	if g := tab.Owner("/data/x/f"); g < 0 || tab.Filesystems()[g].Mount != "/data" {
		t.Fatalf("owner of a path under hidden /data/x: %d", g)
	}
}

func TestBtrfsSubvolWithSpaceIsWhole(t *testing.T) {
	raw := `30 1 0:27 /@ / rw - btrfs /dev/sda2 rw,subvol=/@
31 30 0:27 /my\040vol /a rw - btrfs /dev/sda2 rw,subvol=/my\040vol
32 30 0:27 /@/deep/dir /b rw - btrfs /dev/sda2 rw,subvol=/@
`
	e := Parse(raw)
	if e[1].Subvol != "/my vol" || !whole(e[1]) || whole(e[2]) {
		t.Fatalf("entries %+v", e)
	}
}

func TestUsageUsesFragmentSize(t *testing.T) {
	u, ok := usageOf(unix.Statfs_t{Bsize: 4096, Frsize: 1024, Blocks: 100, Bfree: 40, Bavail: 30, Files: 10, Ffree: 4})
	if !ok || u.Total != 102400 || u.Used != 61440 || u.Free != 30720 || u.Inodes != 10 || u.IUsed != 6 {
		t.Fatalf("usage %+v", u)
	}
	if u, ok := usageOf(unix.Statfs_t{Bsize: 512, Blocks: 2}); !ok || u.Total != 1024 {
		t.Fatalf("Bsize fallback %+v", u)
	}
	if _, ok := usageOf(unix.Statfs_t{}); ok {
		t.Fatal("zero block size accepted")
	}
}

func TestHungStatIsNotWaitedOnTwice(t *testing.T) {
	release := make(chan struct{})
	calls := 0
	old := statfs
	statfs = func(path string, st *unix.Statfs_t) error {
		calls++
		if path == "/hung" {
			<-release
		}
		st.Bsize, st.Blocks = 1, 1
		return nil
	}
	t.Cleanup(func() { statfs = old })
	steps := []func(){
		func() {
			if _, ok := statOK(t.Context(), "/hung"); ok {
				t.Fatal("hung stat answered")
			}
		},
		func() {
			start := time.Now()
			if _, ok := statOK(t.Context(), "/hung"); ok || time.Since(start) > statTimeout/4 {
				t.Fatalf("second stat of a hung path waited %v", time.Since(start))
			}
		},
		func() {
			close(release)
			for _, busy := inflight.Load("/hung"); busy; _, busy = inflight.Load("/hung") {
				time.Sleep(time.Millisecond)
			}
		},
		func() {
			if _, ok := statOK(t.Context(), "/hung"); !ok {
				t.Fatal("recovered path still fails")
			}
		},
	}
	for i, step := range steps {
		step()
		if i != 0 && i != 1 {
			if _, busy := inflight.Load("/hung"); busy {
				t.Fatalf("step %d left a call in flight", i)
			}
		}
	}
	if calls != 2 {
		t.Fatalf("statfs calls %d, want 2", calls)
	}
}

func TestResolveKeepsMissingTail(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if got, want := Resolve(filepath.Join(dir, "link", "missing", "f")), filepath.Join(dir, "real", "missing", "f"); got != want {
		t.Fatalf("resolve %s, want %s", got, want)
	}
	if got := Resolve("/"); got != "/" {
		t.Fatal(got)
	}
}

func TestAnsweredEmptyFilesystemIsDropped(t *testing.T) {
	raw := `20 1 8:1 / / rw - ext4 /dev/sda1 rw
21 20 0:62 / /mnt/fuse rw - fuse.sshfs u@h:/ rw
22 20 0:63 / /mnt/hung rw - nfs4 nas:/e rw
23 20 8:17 / /x-test-data rw - xfs /dev/sdb1 rw
`
	stats := []map[string]bool{
		{"/": true, "/mnt/fuse": true, "/x-test-data": true},
		{"/": true, "/mnt/fuse": true, "/mnt/hung": true, "/x-test-data": true},
		{"/": true, "/x-test-data": true},
	}
	for step, answered := range stats {
		tab := build(Parse(raw), func(p string) (Usage, bool) {
			if p == "/mnt/fuse" {
				return Usage{}, answered[p]
			}
			return Usage{Total: 10, Used: 4, Free: 6}, answered[p]
		}, nil)
		fss := tab.Filesystems()
		for _, f := range fss {
			if f.Mount == "/mnt/fuse" && answered["/mnt/fuse"] {
				t.Fatalf("step %d: empty answered filesystem listed: %+v", step, f)
			}
			if f.Stale != !answered[f.Mount] {
				t.Fatalf("step %d: %s stale %v", step, f.Mount, f.Stale)
			}
		}
		for _, p := range []string{"/", "/x-test-data/a", "/mnt/hung/b", "/mnt/fuse/c"} {
			i := tab.Owner(p)
			if i < 0 {
				continue
			}
			if want := tab.entries[tab.entry(p)].Mount; fss[i].Mount != want {
				t.Fatalf("step %d: owner of %s is %s, want %s", step, p, fss[i].Mount, want)
			}
		}
	}
}

func TestStatErrorAnswersEmpty(t *testing.T) {
	old := statfs
	t.Cleanup(func() { statfs = old })
	raw := `1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 0:40 / /mnt/share rw - nfs4 nas:/e rw
3 1 0:41 / /mnt/ssh rw - fuse.sshfs u@h:/ rw
4 1 0:42 / /mnt/user rw - fuse.rclone r: rw`
	for i, step := range []struct {
		err  error
		want string
	}{
		{nil, "/mnt/share /mnt/ssh /mnt/user"},
		{unix.ESTALE, "/mnt/share*"},
		{unix.ENOTCONN, "/mnt/share*"},
		{unix.EIO, "/mnt/share*"},
		{unix.EACCES, ""},
		{unix.EPERM, ""},
		{nil, "/mnt/share /mnt/ssh /mnt/user"},
	} {
		statfs = func(p string, st *unix.Statfs_t) error {
			if p == "/mnt/share" && step.err != nil {
				return step.err
			}
			st.Bsize, st.Blocks, st.Bfree, st.Bavail = 1, 100, 50, 50
			return nil
		}
		tab := Group(Parse(raw))
		tab.Measure(func(p string) (Usage, bool) { return statOK(t.Context(), p) }, nil)
		var got []string
		for _, f := range tab.Filesystems() {
			if f.Mount == "/" {
				continue
			}
			if f.Stale {
				got = append(got, f.Mount+"*")
				continue
			}
			got = append(got, f.Mount)
		}
		want := step.want
		if step.err != nil {
			want = strings.TrimSpace(want + " /mnt/ssh /mnt/user")
		}
		if strings.Join(got, " ") != want {
			t.Fatalf("step %d (%v): %v, want %s", i, step.err, got, want)
		}
	}
}

func build(entries []Entry, stat func(path string) (Usage, bool), pools map[string]Usage) Table {
	t := group(entries, pools)
	t.Measure(stat, pools)
	return t
}

func TestLXCSubvolsWithoutZFSListStayApart(t *testing.T) {
	raw := `100 1 0:50 / / rw - zfs rpool/data/subvol-200-disk-0 rw
101 100 0:51 / /srv rw - zfs rpool/data/subvol-200-disk-1 rw
`
	sizes := map[string]Usage{"/": {Total: 8, Used: 2, Free: 6}, "/srv": {Total: 100, Used: 95, Free: 5}}
	for i, pools := range []map[string]Usage{nil, parseZFSList("rpool\t900\t100\n"), nil} {
		tab := build(Parse(raw), fixedStat(sizes), pools)
		got := tab.Filesystems()
		if pools == nil {
			if len(got) != 2 || got[1].Mount != "/srv" || got[1].Used != 95 || tab.Owner("/srv/x") != 1 || tab.Owner("/etc") != 0 {
				t.Fatalf("step %d: %+v", i, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Used != 900 || tab.Owner("/srv/x") != 0 {
			t.Fatalf("step %d with zfs list: %+v", i, got)
		}
	}
}

func TestMountBeneathKeepsTheTopMount(t *testing.T) {
	for _, raw := range []string{
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:2 / /data rw - ext4 /dev/sdb1 rw\n3 2 8:3 / /data rw - ext4 /dev/sdc1 rw\n",
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n3 4 8:3 / /data rw - ext4 /dev/sdc1 rw\n4 1 8:2 / /data rw - ext4 /dev/sdb1 rw\n",
	} {
		tab := build(Parse(raw), fixedStat(map[string]Usage{"/": {Total: 1}, "/data": {Total: 2}}), nil)
		fs := tab.Filesystems()
		if len(fs) != 2 || fs[1].Device != "/dev/sdc1" {
			t.Fatalf("filesystems %+v, want sdc1 on /data", fs)
		}
		if g := tab.Owner("/data/f"); g != 1 {
			t.Fatalf("owner %d", g)
		}
	}
}

func TestOnlyNetworkFilesystemsAreRemote(t *testing.T) {
	for fstype, want := range map[string]bool{
		"nfs4": true, "cifs": true, "fuse.sshfs": true, "fuse.rclone": true,
		"ext4": false, "zfs": false, "fuse.mergerfs": false, "virtiofs": false, "9p": false, "exfat": false,
	} {
		if remote(fstype) != want {
			t.Errorf("%s remote %v, want %v", fstype, !want, want)
		}
	}
}

func TestBelowListsMountsInsideAFolder(t *testing.T) {
	tab := Group(Parse(lxc))
	for dir, want := range map[string][]string{
		"/opt":          {"/opt/docker/overlay2/abc/merged"},
		"/opt/":         {"/opt/docker/overlay2/abc/merged"},
		"/opt/docker":   {"/opt/docker/overlay2/abc/merged"},
		"/srv":          nil,
		"/op":           nil,
		"/proc":         {"/proc/cpuinfo"},
		"/home/artisan": nil,
		"/run/docker":   {"/run/docker/netns/default"},
	} {
		if got := tab.Below(dir); !slices.Equal(got, want) {
			t.Errorf("Below(%s) = %v, want %v", dir, got, want)
		}
	}
	if got := tab.Below("/"); len(got) != 10 {
		t.Errorf("Below(/) = %v", got)
	}
	over := Group(Parse(`1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / /srv/data/x rw - ext4 /dev/sdb1 rw
3 1 8:3 / /srv/data rw - ext4 /dev/sdc1 rw
4 3 8:4 / /srv/data/y rw - ext4 /dev/sdd1 rw
`))
	if got := over.Below("/srv/data"); !slices.Equal(got, []string{"/srv/data/y"}) {
		t.Errorf("a mount hidden under /srv/data counts: %v", got)
	}
	if got := over.Below("/srv"); !slices.Equal(got, []string{"/srv/data", "/srv/data/y"}) {
		t.Errorf("Below(/srv) = %v", got)
	}
}
