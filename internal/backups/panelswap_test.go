package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type swapRig struct {
	root, data string
	journal    SwapJournal
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(body, "->"); ok {
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
}

func newSwapRig(t *testing.T) *swapRig {
	t.Helper()
	root := t.TempDir()
	r := &swapRig{root: root, data: filepath.Join(root, "data")}
	writeTree(t, root, map[string]string{
		"etc/config.yaml":                       "listen: old",
		"etc/master.key":                        "old key",
		"etc/tls/cert.pem":                      "old cert",
		"etc/current":                           "->tls/cert.pem",
		"edge/certs/a.pem":                      "a",
		"data/ingrest.db":                       "old db",
		"data/ingrest.db-wal":                   "old wal",
		"data/updates/previous/release.json":    `{"confirmed":true}`,
		"etc.pre-restore/stale":                 "older generation",
		"data/ingrest.db.pre-restore":           "older db",
		"etc.restore-new/config.yaml":           "listen: new",
		"etc.restore-new/master.key":            "new key",
		"etc.restore-new/tls/cert.pem":          "new cert",
		"edge/certs.restore-new/b.pem":          "b",
		"edge/acme.restore-new/account.json":    "acct",
		"edge/acme.restore-new/orders/one.json": "1",
		"data/ingrest.db.restore-new":           "new db",
	})
	if err := os.Chmod(filepath.Join(root, "etc"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "edge/acme.restore-new"), 0o750); err != nil {
		t.Fatal(err)
	}
	r.journal = SwapJournal{Actor: "admin", SetID: "set-1", Set: "panel", Snapshot: "abcd1234", Database: filepath.Join(r.data, "ingrest.db"), Dirs: []SwapDir{
		{Path: filepath.Join(root, "etc")}, {Path: filepath.Join(root, "edge/certs")}, {Path: filepath.Join(root, "edge/acme")},
	}}
	return r
}

func (r *swapRig) prepare(t *testing.T) {
	t.Helper()
	if err := PrepareSwap(t.Context(), r.data, r.journal); err != nil {
		t.Fatal(err)
	}
}

func (r *swapRig) live(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, top := range []string{"etc", "edge/certs", "edge/acme", "data/updates"} {
		_ = filepath.WalkDir(filepath.Join(r.root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return fs.SkipDir
			}
			rel, _ := filepath.Rel(r.root, p)
			if rel == "data/updates/.lock" {
				return nil
			}
			fi, err := os.Lstat(p)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case fi.Mode()&fs.ModeSymlink != 0:
				target, _ := os.Readlink(p)
				out[rel] = "link " + target
			case fi.IsDir():
				out[rel] = fmt.Sprintf("dir %v", fi.Mode().Perm())
			default:
				b, _ := os.ReadFile(p)
				out[rel] = fmt.Sprintf("file %v %s", fi.Mode().Perm(), b)
			}
			return nil
		})
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if b, err := os.ReadFile(filepath.Join(r.data, "ingrest.db"+suffix)); err == nil {
			out["db"+suffix] = string(b)
		}
	}
	return out
}

func (r *swapRig) state(t *testing.T) *SwapJournal {
	t.Helper()
	j, err := newSwapper(r.data).load()
	if err != nil || j == nil {
		t.Fatalf("journal %v %v", j, err)
	}
	return j
}

func (r *swapRig) leftovers(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, p := range []string{"etc.restore-new", "edge/certs.restore-new", "edge/acme.restore-new", "data/ingrest.db.restore-new", "edge/acme.pre-restore"} {
		if exists(filepath.Join(r.root, p)) {
			out = append(out, p)
		}
	}
	return out
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		t.Fatal(err)
	}
	return st.Ino
}

type countingRename struct {
	mu     sync.Mutex
	calls  int
	failAt int
}

func (c *countingRename) rename(a, b string) error {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()
	if n == c.failAt {
		return fmt.Errorf("injected failure at rename %d (%s)", n, filepath.Base(a))
	}
	return os.Rename(a, b)
}

func TestPanelSwapPutsFilesInPlaceAndBack(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	etcIno := inode(t, filepath.Join(r.root, "etc"))
	r.prepare(t)
	w := newSwapper(r.data)
	j := r.state(t)
	if err := w.swap(j); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"etc":                       "dir -rwx------",
		"etc/config.yaml":           "file -rw-r----- listen: new",
		"etc/master.key":            "file -rw-r----- new key",
		"etc/tls":                   "dir -rwxr-xr-x",
		"etc/tls/cert.pem":          "file -rw-r----- new cert",
		"edge/certs":                "dir -rwxr-xr-x",
		"edge/certs/b.pem":          "file -rw-r----- b",
		"edge/acme":                 "dir -rwxr-x---",
		"edge/acme/account.json":    "file -rw-r----- acct",
		"edge/acme/orders":          "dir -rwxr-xr-x",
		"edge/acme/orders/one.json": "file -rw-r----- 1",
		"data/updates":              "dir -rwxr-xr-x",
		"db":                        "new db",
	}
	if got := r.live(t); !maps.Equal(got, want) {
		t.Fatalf("after the swap\n got %v\nwant %v", got, want)
	}
	if inode(t, filepath.Join(r.root, "etc")) != etcIno {
		t.Fatal("the swap replaced the etc folder itself: bind mounts would keep the old one")
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Fatalf("left after the swap: %v", left)
	}
	if b, _ := os.ReadFile(filepath.Join(r.root, "etc.pre-restore/master.key")); string(b) != "old key" {
		t.Fatalf("old key not kept: %q", b)
	}
	if exists(filepath.Join(r.root, "etc.pre-restore/stale")) {
		t.Fatal("an older generation was kept")
	}
	if b, _ := os.ReadFile(filepath.Join(r.data, "ingrest.db-wal.pre-restore")); string(b) != "old wal" {
		t.Fatalf("old wal not kept: %q", b)
	}
	if exists(filepath.Join(r.data, "updates/previous")) || !exists(filepath.Join(r.data, "restore/updates-previous.pre-restore/release.json")) {
		t.Fatal("the update rollback point still points at the replaced database")
	}
	if j := r.state(t); j.State != swapSwapped || !j.Dirs[2].Created || !j.Previous {
		t.Fatalf("journal %+v", j)
	}

	j = r.state(t)
	if err := w.undo(j); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("after undo\n got %v\nwant %v", got, before)
	}
	if inode(t, filepath.Join(r.root, "etc")) != etcIno {
		t.Fatal("undo replaced the etc folder itself")
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Fatalf("left after undo: %v", left)
	}
	if j := r.state(t); j.State != swapUndone {
		t.Fatalf("journal %+v", j)
	}
	if _, err := UndoSwap(t.Context(), r.data, "again"); err == nil {
		t.Fatal("a second undo ran")
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("after a second undo\n got %v\nwant %v", got, before)
	}
}

func TestPanelSwapFailureAtEveryStepLeavesTheOldPanel(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	count := &countingRename{}
	w := newSwapper(r.data)
	w.rename = count.rename
	if err := w.swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	swapRenames := count.calls
	count.calls = 0
	if err := w.undo(r.state(t)); err != nil {
		t.Fatal(err)
	}
	undoRenames := count.calls
	if swapRenames < 10 || undoRenames < 10 {
		t.Fatalf("renames: swap %d, undo %d", swapRenames, undoRenames)
	}

	for i := 1; i <= swapRenames; i++ {
		for _, crash := range []bool{false, true} {
			t.Run(fmt.Sprintf("swap rename %d crash %v", i, crash), func(t *testing.T) {
				r := newSwapRig(t)
				before := r.live(t)
				r.prepare(t)
				w := newSwapper(r.data)
				w.rename = (&countingRename{failAt: i}).rename
				if err := w.swap(r.state(t)); err == nil {
					t.Fatal("no failure")
				}
				if crash {
					if err := RecoverSwap(t.Context(), r.data); err != nil {
						t.Fatal(err)
					}
				} else if err := w.undo(r.state(t)); err != nil {
					t.Fatal(err)
				}
				if got := r.live(t); !maps.Equal(got, before) {
					t.Fatalf("\n got %v\nwant %v", got, before)
				}
				j := r.state(t)
				if j.State != swapUndone || crash && j.Failure == "" {
					t.Fatalf("journal %+v", j)
				}
				if left := r.leftovers(t); len(left) != 0 {
					t.Fatalf("left: %v", left)
				}
			})
		}
	}

	for i := 1; i <= undoRenames; i++ {
		t.Run(fmt.Sprintf("undo rename %d", i), func(t *testing.T) {
			r := newSwapRig(t)
			before := r.live(t)
			r.prepare(t)
			w := newSwapper(r.data)
			if err := w.swap(r.state(t)); err != nil {
				t.Fatal(err)
			}
			w.rename = (&countingRename{failAt: i}).rename
			if err := w.undo(r.state(t)); err == nil {
				t.Fatal("no failure")
			}
			if j := r.state(t); j.State != swapUndoing {
				t.Fatalf("journal after a failed undo %+v", j)
			}
			if err := RecoverSwap(t.Context(), r.data); err != nil {
				t.Fatal(err)
			}
			if got := r.live(t); !maps.Equal(got, before) {
				t.Fatalf("\n got %v\nwant %v", got, before)
			}
		})
	}
}

func TestPanelSwapUndoAfterTheRestoredPanelRan(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	r.prepare(t)
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	writeTree(t, r.root, map[string]string{
		"data/ingrest.db-wal":         "restored wal",
		"data/ingrest.db-shm":         "restored shm",
		"edge/certs/issued-later.pem": "x",
		"etc/tls/extra.pem":           "y",
	})
	if done, err := newSwapper(r.data).confirm(t.Context()); !done || err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSwap(t.Context(), r.data, "by hand"); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}
	if j := r.state(t); j.State != swapUndone || j.Failure != "by hand" {
		t.Fatalf("journal %+v", j)
	}
	for name, want := range map[string]string{
		"edge/certs.post-restore/issued-later.pem": "x",
		"etc.post-restore/tls/extra.pem":           "y",
		"etc.post-restore/master.key":              "new key",
		"edge/acme.post-restore/account.json":      "acct",
		"data/ingrest.db.post-restore":             "new db",
		"data/ingrest.db-wal.post-restore":         "restored wal",
	} {
		if b, err := os.ReadFile(filepath.Join(r.root, name)); err != nil || string(b) != want {
			t.Fatalf("%s = %q %v: what the restored panel wrote is lost", name, b, err)
		}
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Fatalf("left: %v", left)
	}
	writeTree(t, r.root, map[string]string{"etc.restore-new/a": "n", "edge/certs.restore-new/a": "n", "edge/acme.restore-new/a": "n", "data/ingrest.db.restore-new": "n"})
	r.prepare(t)
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"etc.post-restore", "edge/certs.post-restore", "data/ingrest.db.post-restore", "data/ingrest.db-wal.post-restore"} {
		if exists(filepath.Join(r.root, name)) {
			t.Fatalf("%s kept past the next restore", name)
		}
	}
}

func TestPanelSwapUndoBeforeConfirmKeepsNoCopy(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSwap(t.Context(), r.data, ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"etc.post-restore", "edge/certs.post-restore", "edge/acme.post-restore", "data/ingrest.db.post-restore"} {
		if exists(filepath.Join(r.root, name)) {
			t.Fatalf("%s kept for a restore that never ran", name)
		}
	}
}

func TestPrepareSwapRefusesAnUnconfirmedUpdate(t *testing.T) {
	r := newSwapRig(t)
	writeTree(t, r.root, map[string]string{"data/updates/previous/release.json": `{"confirmed":false}`})
	if err := PrepareSwap(t.Context(), r.data, r.journal); !errors.Is(err, ErrUpdateUnconfirmed) {
		t.Fatalf("prepared over an unconfirmed update: %v", err)
	}
	if _, err := newSwapper(r.data).load(); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(r.data, "restore", swapFile)) {
		t.Fatal("journal written")
	}
}

func TestRecoverSwapDuringAnUpdate(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	r.prepare(t)
	j := r.state(t)
	w := newSwapper(r.data)
	w.rename = (&countingRename{failAt: 1 << 30}).rename
	if err := w.swap(j); err != nil {
		t.Fatal(err)
	}
	j = r.state(t)
	j.State = swapSwapping
	if err := w.save(j); err != nil {
		t.Fatal(err)
	}
	unlock, err := newSwapper(r.data).updatesLock()
	if err != nil {
		t.Fatal(err)
	}
	err = RecoverSwap(t.Context(), r.data)
	unlock()
	if err != nil {
		t.Fatalf("the panel would not start during an update: %v", err)
	}
	got := r.live(t)
	for _, m := range []map[string]string{got, before} {
		delete(m, "data/updates/previous")
		delete(m, "data/updates/previous/release.json")
	}
	if !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}
	if j := r.state(t); j.State != swapUndone || !j.Previous {
		t.Fatalf("journal %+v", j)
	}
	if !exists(filepath.Join(r.data, "restore/updates-previous.pre-restore/release.json")) {
		t.Fatal("the rollback point was dropped")
	}
	if err := RecoverSwap(t.Context(), r.data); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.data, "updates/previous/release.json")); string(b) != `{"confirmed":true}` || r.state(t).Previous {
		t.Fatalf("rollback point not put back after the update: %q %+v", b, r.state(t))
	}
}

func TestUndoneRollbackPointWaitsForTheUpdate(t *testing.T) {
	for _, settle := range []string{"report", "prepare"} {
		for _, newer := range []bool{false, true} {
			r := newSwapRig(t)
			r.prepare(t)
			w := newSwapper(r.data)
			if err := w.swap(r.state(t)); err != nil {
				t.Fatal(err)
			}
			unlock, err := newSwapper(r.data).updatesLock()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := UndoSwap(t.Context(), r.data, ""); err != nil {
				t.Fatal(err)
			}
			if err := PrepareSwap(t.Context(), r.data, r.journal); !errors.Is(err, ErrUpdateRunning) {
				t.Fatalf("prepared over a rollback point still aside: %v", err)
			}
			if newer {
				writeTree(t, r.root, map[string]string{"data/updates/previous/release.json": `{"confirmed":true,"newer":true}`})
			}
			unlock()
			switch settle {
			case "report":
				s := newTestService(t)
				s.deps.Data = r.data
				s.ReportSwap(t.Context())
			case "prepare":
				writeTree(t, r.root, map[string]string{"etc.restore-new/a": "n", "edge/certs.restore-new/a": "n", "edge/acme.restore-new/a": "n", "data/ingrest.db.restore-new": "n"})
				r.prepare(t)
			}
			want := `{"confirmed":true}`
			if newer {
				want = `{"confirmed":true,"newer":true}`
			}
			if b, _ := os.ReadFile(filepath.Join(r.data, "updates/previous/release.json")); string(b) != want {
				t.Fatalf("%s newer=%v: rollback point %q", settle, newer, b)
			}
			if settle == "report" && r.state(t).Previous {
				t.Fatalf("%s newer=%v: journal %+v", settle, newer, r.state(t))
			}
		}
	}
}

func TestUndoInterruptedSwap(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	r.prepare(t)
	w := newSwapper(r.data)
	w.rename = (&countingRename{failAt: 5}).rename
	if err := w.swap(r.state(t)); err == nil {
		t.Fatal("no injected failure")
	}
	if j := r.state(t); j.State != swapSwapping {
		t.Fatalf("journal %+v", j)
	}
	if _, err := UndoSwap(t.Context(), r.data, ""); err == nil {
		t.Fatal("undid while the helper may still run")
	}
	j, err := UndoInterruptedSwap(t.Context(), r.data)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != swapUndone || !strings.Contains(j.Failure, "interrupted") {
		t.Fatalf("journal %+v", j)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}
}

func TestPrepareSwapRefuses(t *testing.T) {
	r := newSwapRig(t)
	for name, mod := range map[string]func(j *SwapJournal){
		"relative dir":   func(j *SwapJournal) { j.Dirs[0].Path = "etc" },
		"unclean dir":    func(j *SwapJournal) { j.Dirs[0].Path += "/" },
		"root":           func(j *SwapJournal) { j.Dirs[0].Path = "/" },
		"twice":          func(j *SwapJournal) { j.Dirs[1].Path = j.Dirs[0].Path },
		"no new content": func(j *SwapJournal) { j.Dirs[0].Path = filepath.Join(r.root, "nothing") },
		"no new db":      func(j *SwapJournal) { j.Database = filepath.Join(r.data, "other.db") },
		"nested":         func(j *SwapJournal) { j.Dirs[1].Path = filepath.Join(j.Dirs[0].Path, "tls") },
		"holds the db":   func(j *SwapJournal) { j.Dirs[0].Path = r.data },
		"holds journal":  func(j *SwapJournal) { j.Dirs[0].Path = r.root },
	} {
		for _, d := range []string{"etc/tls.restore-new", "data.restore-new", "../" + filepath.Base(r.root) + ".restore-new"} {
			if err := os.MkdirAll(filepath.Join(r.root, d), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		j := r.journal
		j.Dirs = slices.Clone(j.Dirs)
		mod(&j)
		if err := PrepareSwap(t.Context(), r.data, j); err == nil {
			t.Fatalf("%s: prepared", name)
		}
	}
	r.prepare(t)
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if err := PrepareSwap(t.Context(), r.data, r.journal); !errors.Is(err, ErrSwapBusy) {
		t.Fatalf("prepared over a swapped panel: %v", err)
	}
}

type fakeHost struct {
	mu       sync.Mutex
	calls    []string
	stopErr  error
	startErr error
	onStart  func(n int)
	onStop   func()
	starts   int
}

func (h *fakeHost) Stop(context.Context) error {
	h.mu.Lock()
	h.calls = append(h.calls, "stop")
	fn, err := h.onStop, h.stopErr
	h.mu.Unlock()
	if fn != nil {
		fn()
	}
	return err
}

func (h *fakeHost) Start(context.Context) error {
	h.mu.Lock()
	h.calls = append(h.calls, "start")
	h.starts++
	n, fn, err := h.starts, h.onStart, h.startErr
	h.mu.Unlock()
	if fn != nil {
		fn(n)
	}
	return err
}

func (h *fakeHost) log() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, ",")
}

func TestRunSwap(t *testing.T) {
	defer func(poll time.Duration) { swapPoll = poll }(swapPoll)
	swapPoll = 10 * time.Millisecond

	t.Run("confirmed", func(t *testing.T) {
		r := newSwapRig(t)
		r.prepare(t)
		h := &fakeHost{}
		h.onStart = func(n int) {
			go func() {
				time.Sleep(50 * time.Millisecond)
				_, _ = newSwapper(r.data).confirm(context.Background())
			}()
		}
		if err := RunSwap(t.Context(), r.data, h, 5*time.Second, io.Discard); err != nil {
			t.Fatal(err)
		}
		if h.log() != "stop,start" || r.state(t).State != swapConfirmed || r.live(t)["db"] != "new db" {
			t.Fatalf("calls %s, journal %+v", h.log(), r.state(t))
		}
	})

	t.Run("never confirmed", func(t *testing.T) {
		r := newSwapRig(t)
		before := r.live(t)
		r.prepare(t)
		h := &fakeHost{}
		err := RunSwap(t.Context(), r.data, h, 200*time.Millisecond, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "did not run cleanly") {
			t.Fatalf("run: %v", err)
		}
		if h.log() != "stop,start,stop,start" {
			t.Fatalf("calls %s", h.log())
		}
		if got := r.live(t); !maps.Equal(got, before) {
			t.Fatalf("\n got %v\nwant %v", got, before)
		}
		if j := r.state(t); j.State != swapUndone || !strings.Contains(j.Failure, "did not run cleanly") {
			t.Fatalf("journal %+v", j)
		}
	})

	t.Run("restored panel does not start", func(t *testing.T) {
		r := newSwapRig(t)
		before := r.live(t)
		r.prepare(t)
		h := &fakeHost{}
		h.onStart = func(n int) {
			h.mu.Lock()
			h.startErr = nil
			if n == 1 {
				h.startErr = errors.New("start failed")
			}
			h.mu.Unlock()
		}
		if err := RunSwap(t.Context(), r.data, h, 5*time.Second, io.Discard); err == nil {
			t.Fatal("no error")
		}
		if got := r.live(t); !maps.Equal(got, before) || h.log() != "stop,start,stop,start" {
			t.Fatalf("calls %s\n got %v\nwant %v", h.log(), got, before)
		}
	})

	t.Run("panel does not stop", func(t *testing.T) {
		r := newSwapRig(t)
		before := r.live(t)
		r.prepare(t)
		h := &fakeHost{stopErr: errors.New("stop failed")}
		if err := RunSwap(t.Context(), r.data, h, 5*time.Second, io.Discard); err == nil {
			t.Fatal("no error")
		}
		if got := r.live(t); !maps.Equal(got, before) || h.log() != "stop,start" {
			t.Fatalf("calls %s\n got %v", h.log(), got)
		}
		if j := r.state(t); j.State != swapFailed || !strings.Contains(j.Failure, "stop failed") {
			t.Fatalf("journal %+v", j)
		}
		if left := r.leftovers(t); len(left) != 0 {
			t.Fatalf("restored copies left: %v", left)
		}
	})

	t.Run("swap fails", func(t *testing.T) {
		r := newSwapRig(t)
		before := r.live(t)
		r.prepare(t)
		h := &fakeHost{}
		w := newSwapper(r.data)
		w.rename = (&countingRename{failAt: 7}).rename
		if err := w.run(t.Context(), h, 5*time.Second, io.Discard); err == nil {
			t.Fatal("no error")
		}
		if got := r.live(t); !maps.Equal(got, before) || h.log() != "stop,start" {
			t.Fatalf("calls %s\n got %v\nwant %v", h.log(), got, before)
		}
		if j := r.state(t); j.State != swapUndone || !strings.Contains(j.Failure, "injected failure") {
			t.Fatalf("journal %+v", j)
		}
	})
}

func TestConfirmSwapOnlyFromSwapped(t *testing.T) {
	defer func(d time.Duration) { swapConfirmAfter = d }(swapConfirmAfter)
	swapConfirmAfter = time.Millisecond
	r := newSwapRig(t)
	r.prepare(t)
	ConfirmSwap(t.Context(), r.data)
	if j := r.state(t); j.State != swapPrepared {
		t.Fatalf("confirmed a prepared restore: %+v", j)
	}
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	ConfirmSwap(t.Context(), r.data)
	if j := r.state(t); j.State != swapConfirmed || j.Confirmed == nil {
		t.Fatalf("journal %+v", j)
	}
}

func TestReportSwapOnce(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	w := newSwapper(s.deps.Data)
	if err := os.MkdirAll(w.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.save(&SwapJournal{State: swapUndone, Actor: "admin", SetID: "set-1", Set: "panel", Snapshot: "abcd1234", Failure: "did not run cleanly"}); err != nil {
		t.Fatal(err)
	}
	s.ReportSwap(ctx)
	raw, err := s.deps.Store.Q.GetSetting(ctx, restoreFailedSetting)
	var f RestoreFailure
	if err != nil || json.Unmarshal([]byte(raw), &f) != nil || f.Error != "did not run cleanly" || f.Set != "panel" || f.Actor != "admin" {
		t.Fatalf("failure %q %v", raw, err)
	}
	if got := s.RestoreFailed(ctx); got == nil || got.Error != f.Error || got.SetID != "set-1" {
		t.Fatalf("restore failed %+v", got)
	}
	if got, err := s.DismissRestoreFailed(ctx); err != nil || got == nil || got.Snapshot != "abcd1234" {
		t.Fatalf("dismiss %+v %v", got, err)
	}
	if got, err := s.DismissRestoreFailed(ctx); err != nil || got != nil || s.RestoreFailed(ctx) != nil {
		t.Fatalf("second dismiss %+v %v", got, err)
	}
	s.ReportSwap(ctx)
	if _, err := s.deps.Store.Q.GetSetting(ctx, restoreFailedSetting); err == nil {
		t.Fatal("reported twice")
	}
	if err := w.save(&SwapJournal{State: swapConfirmed}); err != nil {
		t.Fatal(err)
	}
	s.ReportSwap(ctx)
	if _, err := s.deps.Store.Q.GetSetting(ctx, restoreFailedSetting); err == nil {
		t.Fatal("a confirmed restore was reported as failed")
	}
}

func TestSwapMoveNeverReplaces(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"src/a": "new", "dst/a": "old"})
	if err := newSwapper(root).moveAll(filepath.Join(root, "src"), filepath.Join(root, "dst")); err == nil {
		t.Fatal("moved over an existing entry")
	}
	for name, want := range map[string]string{"src/a": "new", "dst/a": "old"} {
		if b, _ := os.ReadFile(filepath.Join(root, name)); string(b) != want {
			t.Fatalf("%s = %q", name, b)
		}
	}
}

func TestPanelSwapLeavesAnUnconfirmedUpdateAlone(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	r.prepare(t)
	writeTree(t, r.root, map[string]string{"data/updates/previous/release.json": `{"confirmed":false}`})
	w := newSwapper(r.data)
	if err := w.swap(r.state(t)); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("swap over an unconfirmed update: %v", err)
	}
	if err := w.undo(r.state(t)); err != nil {
		t.Fatal(err)
	}
	before["data/updates/previous/release.json"] = `file -rw-r----- {"confirmed":false}`
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}

	r = newSwapRig(t)
	r.prepare(t)
	f, err := os.OpenFile(filepath.Join(r.data, "updates/.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := newSwapper(r.data).swap(r.state(t)); err == nil || !strings.Contains(err.Error(), "update is running") {
		t.Fatalf("swap during an update: %v", err)
	}
}

func TestRecoverSwapAfterTheDeadline(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	r.prepare(t)
	w := newSwapper(r.data)
	j := r.state(t)
	soon := time.Now().Add(time.Hour)
	j.Deadline = &soon
	if err := w.swap(j); err != nil {
		t.Fatal(err)
	}
	if err := RecoverSwap(t.Context(), r.data); err != nil || r.state(t).State != swapSwapped {
		t.Fatalf("undone before the deadline: %v %+v", err, r.state(t))
	}
	j = r.state(t)
	past := time.Now().Add(-time.Minute)
	j.Deadline = &past
	if err := w.save(j); err != nil {
		t.Fatal(err)
	}
	if err := RecoverSwap(t.Context(), r.data); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}
	if j := r.state(t); j.State != swapUndone || !strings.Contains(j.Failure, "did not run cleanly") {
		t.Fatalf("journal %+v", j)
	}

	if err := os.WriteFile(w.journal(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecoverSwap(t.Context(), r.data); err == nil {
		t.Fatal("the panel starts over an unreadable restore journal")
	}
}

func TestRunSwapKeepsARestoredPanelThatDoesNotStop(t *testing.T) {
	defer func(poll time.Duration) { swapPoll = poll }(swapPoll)
	swapPoll = 10 * time.Millisecond
	r := newSwapRig(t)
	r.prepare(t)
	h := &fakeHost{}
	h.onStart = func(int) {
		h.mu.Lock()
		h.stopErr = errors.New("stop timed out")
		h.mu.Unlock()
	}
	if err := RunSwap(t.Context(), r.data, h, 100*time.Millisecond, io.Discard); err == nil {
		t.Fatal("no error")
	}
	if j := r.state(t); j.State != swapSwapped || j.Deadline == nil || r.live(t)["db"] != "new db" {
		t.Fatalf("a restored panel that still runs was taken apart: %+v", j)
	}
}

func TestRunSwapRefusesBeforeStoppingThePanel(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	writeTree(t, r.root, map[string]string{"data/updates/previous/release.json": `{"confirmed":false}`})
	before := r.live(t)
	h := &fakeHost{}
	if err := RunSwap(t.Context(), r.data, h, time.Second, io.Discard); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(h.log(), "stop") || r.state(t).State != swapFailed {
		t.Fatalf("calls %s, journal %+v", h.log(), r.state(t))
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("a refused restore changed the panel\n got %v\nwant %v", got, before)
	}
	if left := r.leftovers(t); len(left) != 0 {
		t.Fatalf("restored copies left: %v", left)
	}
}

func TestPanelSwapCreatedFolderKeepsItsMode(t *testing.T) {
	r := newSwapRig(t)
	if err := os.Chmod(filepath.Join(r.root, "edge/acme.restore-new"), 0o2750|fs.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	r.prepare(t)
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(r.root, "edge/acme"))
	if err != nil || fi.Mode()&(fs.ModePerm|fs.ModeSetgid) != 0o750|fs.ModeSetgid {
		t.Fatalf("created folder mode %v %v", fi.Mode(), err)
	}
}

func TestUndoSwapWaitsForTheSwap(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	w := newSwapper(r.data)
	j := r.state(t)
	j.State = swapSwapping
	if err := w.save(j); err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSwap(t.Context(), r.data, "by hand"); err == nil || r.state(t).State != swapSwapping {
		t.Fatalf("undo during the swap: %v", err)
	}
}

func TestPanelSwapMovesTheRestoredWAL(t *testing.T) {
	r := newSwapRig(t)
	writeTree(t, r.root, map[string]string{"data/ingrest.db.restore-new-wal": "new wal", "data/ingrest.db.restore-new-shm": "new shm"})
	before := r.live(t)
	r.prepare(t)
	w := newSwapper(r.data)
	if err := w.swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); got["db"] != "new db" || got["db-wal"] != "new wal" || got["db-shm"] != "new shm" {
		t.Fatalf("after the swap %v", got)
	}
	if err := w.undo(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("after undo\n got %v\nwant %v", got, before)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if exists(filepath.Join(r.data, "ingrest.db.restore-new"+suffix)) {
			t.Fatalf("restore-new%s left", suffix)
		}
	}
}

func TestPanelSwapWaitsForAnUpdateWithoutARollbackPoint(t *testing.T) {
	r := newSwapRig(t)
	if err := os.RemoveAll(filepath.Join(r.data, "updates")); err != nil {
		t.Fatal(err)
	}
	before := r.live(t)
	r.prepare(t)
	w := newSwapper(r.data)
	unlock, err := newSwapper(r.data).updatesLock()
	if err != nil {
		t.Fatal(err)
	}
	err = w.swap(r.state(t))
	unlock()
	if err == nil || !strings.Contains(err.Error(), "update is running") {
		t.Fatalf("swapped during an update: %v", err)
	}
	got := r.live(t)
	delete(got, "data/updates")
	if !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}
}

func TestPrepareSwapRefusesMounts(t *testing.T) {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Skip(err)
	}
	points := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) > 4 {
			points[f[4]] = true
		}
	}
	tmp := os.TempDir()
	var point, holder string
	for _, p := range slices.Sorted(maps.Keys(points)) {
		if p == "/" || strings.ContainsAny(p, `\ `) || fsutil.Within(p, tmp) {
			continue
		}
		if point == "" {
			point = p
		}
		if parent := filepath.Dir(p); parent != "/" && !points[parent] && holder == "" && !fsutil.Within(parent, tmp) {
			holder = parent
		}
	}
	for name, path := range map[string]string{"mount point": point, "holds a mount": holder} {
		if path == "" {
			continue
		}
		r := newSwapRig(t)
		j := r.journal
		j.Dirs = []SwapDir{{Path: path}}
		err := PrepareSwap(t.Context(), r.data, j)
		if err == nil || !strings.Contains(err.Error(), "mount") {
			t.Fatalf("%s %s: %v", name, path, err)
		}
	}
	if holder == "" {
		t.Log("no folder that holds a mount without being one")
	}
}

func TestRunSwapDeadlineCountsFromTheStart(t *testing.T) {
	defer func(poll time.Duration) { swapPoll = poll }(swapPoll)
	swapPoll = 10 * time.Millisecond
	r := newSwapRig(t)
	r.prepare(t)
	w := newSwapper(r.data)
	w.rename = func(a, b string) error {
		if strings.HasSuffix(a, ".restore-new") && filepath.Base(b) == "ingrest.db" {
			time.Sleep(400 * time.Millisecond)
		}
		return os.Rename(a, b)
	}
	const timeout = time.Second
	h := &fakeHost{}
	var left time.Duration
	h.onStart = func(int) {
		left = time.Until(*r.state(t).Deadline)
		_, _ = newSwapper(r.data).confirm(context.Background())
	}
	if err := w.run(t.Context(), h, timeout, io.Discard); err != nil {
		t.Fatal(err)
	}
	if left < timeout-200*time.Millisecond {
		t.Fatalf("the restored panel got %s of %s", left, timeout)
	}
}

func EndSwap(ctx context.Context, data string) error {
	_, err := endSwap(ctx, "/", data)
	return err
}

func TestEndSwapAfterAnInPlaceRestore(t *testing.T) {
	ctx := t.Context()
	if err := EndSwap(ctx, t.TempDir()); err != nil {
		t.Fatalf("no journal: %v", err)
	}
	r := newSwapRig(t)
	r.prepare(t)
	w := newSwapper(r.data)
	if err := w.swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if err := EndSwap(ctx, r.data); err == nil {
		t.Fatal("ended a swapped restore before it was confirmed")
	}
	if _, err := w.confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if err := EndSwap(ctx, r.data); err != nil {
		t.Fatal(err)
	}
	if j := r.state(t); j.State != swapEnded || !j.Reported {
		t.Fatalf("journal %+v", j)
	}
	writeTree(t, r.root, map[string]string{"etc/master.key.cli": "cli key"})
	after := r.live(t)
	if _, err := UndoSwap(ctx, r.data, ""); err == nil {
		t.Fatal("undid over an in-place restore")
	}
	if err := RecoverSwap(ctx, r.data); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, after) {
		t.Fatalf("\n got %v\nwant %v", got, after)
	}
	if err := EndSwap(ctx, r.data); err != nil {
		t.Fatalf("a second end: %v", err)
	}
	writeTree(t, r.root, map[string]string{"etc.restore-new/a": "next", "edge/certs.restore-new/a": "next", "edge/acme.restore-new/a": "next", "data/ingrest.db.restore-new": "next db"})
	r.prepare(t)
}

func TestManualUndoIsNoFailure(t *testing.T) {
	s := newTestService(t)
	r := newSwapRig(t)
	s.deps.Data = r.data
	r.prepare(t)
	if err := newSwapper(r.data).swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSwap(t.Context(), r.data, ""); err != nil {
		t.Fatal(err)
	}
	s.tick(t.Context())
	if raw, err := s.deps.Store.Q.GetSetting(t.Context(), restoreFailedSetting); err == nil {
		t.Fatalf("a manual undo was reported as failed: %s", raw)
	}
	j := r.state(t)
	j.Failure = "did not run cleanly"
	if err := newSwapper(r.data).save(j); err != nil {
		t.Fatal(err)
	}
	s.tick(t.Context())
	if _, err := s.deps.Store.Q.GetSetting(t.Context(), restoreFailedSetting); err != nil {
		t.Fatalf("tick did not report the failure: %v", err)
	}
}

func TestDroppedPreparedSwapLeavesNoCopies(t *testing.T) {
	for name, drop := range map[string]func(r *swapRig) error{
		"undo": func(r *swapRig) error { _, err := UndoSwap(t.Context(), r.data, ""); return err },
		"end":  func(r *swapRig) error { return EndSwap(t.Context(), r.data) },
	} {
		r := newSwapRig(t)
		before := r.live(t)
		r.prepare(t)
		if err := drop(r); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if left := r.leftovers(t); len(left) != 0 {
			t.Fatalf("%s: restored copies left: %v", name, left)
		}
		if got := r.live(t); !maps.Equal(got, before) {
			t.Fatalf("%s\n got %v\nwant %v", name, got, before)
		}
	}
}

func TestPanelRestoreWaitsForAnUpdate(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	update, err := os.OpenFile(filepath.Join(r.data, "updates", ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer update.Close()
	if err := syscall.Flock(int(update.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := PrepareSwap(t.Context(), r.data, r.journal); !errors.Is(err, ErrUpdateRunning) {
		t.Fatalf("prepared during an update: %v", err)
	}
	if err := syscall.Flock(int(update.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	r.prepare(t)
	if err := syscall.Flock(int(update.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{}
	if err := RunSwap(t.Context(), r.data, h, time.Second, io.Discard); err == nil || !strings.Contains(err.Error(), "update is running") {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(h.log(), "stop") || r.state(t).State != swapFailed {
		t.Fatalf("calls %s, journal %+v", h.log(), r.state(t))
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("\n got %v\nwant %v", got, before)
	}
}

func TestRunSwapHoldsTheUpdateLockUntilThePanelStarts(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	h := &fakeHost{}
	var duringStop, duringStart error
	probe := func() error {
		f, err := os.OpenFile(filepath.Join(r.data, "updates", ".lock"), os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	var journalDuringStop error
	h.onStop = func() {
		duringStop = probe()
		f, err := os.OpenFile(filepath.Join(r.data, "restore", ".lock"), os.O_RDWR, 0o600)
		if err != nil {
			journalDuringStop = err
			return
		}
		defer f.Close()
		journalDuringStop = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	h.onStart = func(int) {
		duringStart = probe()
		_, _ = newSwapper(r.data).confirm(context.Background())
	}
	if err := RunSwap(t.Context(), r.data, h, 5*time.Second, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(duringStop, syscall.EWOULDBLOCK) {
		t.Fatalf("an update could take the lock while the panel stopped: %v", duringStop)
	}
	if !errors.Is(journalDuringStop, syscall.EWOULDBLOCK) {
		t.Fatalf("a starting panel could read the journal while the helper stopped it: %v", journalDuringStop)
	}
	if duringStart != nil {
		t.Fatalf("the restored panel starts with the update lock held: %v", duringStart)
	}
}

func journalAt(t *testing.T, data, state string) {
	t.Helper()
	w := newSwapper(data)
	if err := os.MkdirAll(w.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.save(&SwapJournal{State: state, Database: filepath.Join(data, "ingrest.db")}); err != nil {
		t.Fatal(err)
	}
}

func journalState(t *testing.T, data string) string {
	t.Helper()
	j, err := newSwapper(data).load()
	if err != nil || j == nil {
		t.Fatalf("journal %v %v", j, err)
	}
	return j.State
}

func TestUndoAfterAnUpdateOfTheRestoredPanel(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	w := newSwapper(r.data)
	if err := w.swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.confirm(t.Context()); err != nil {
		t.Fatal(err)
	}
	writeTree(t, r.root, map[string]string{"data/updates/previous/release.json": `{"confirmed":true,"after":true}`})
	if _, err := UndoSwap(t.Context(), r.data, ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.data, "updates/previous/release.json")); string(b) != `{"confirmed":true}` {
		t.Fatalf("rollback point %s: not the one of the panel that is back", b)
	}
	if b, _ := os.ReadFile(filepath.Join(w.prevPost(), "release.json")); !strings.Contains(string(b), "after") {
		t.Fatalf("the rollback point of the restored panel is lost: %q", b)
	}
	writeTree(t, r.root, map[string]string{"etc.restore-new/a": "n", "edge/certs.restore-new/a": "n", "edge/acme.restore-new/a": "n", "data/ingrest.db.restore-new": "n"})
	r.prepare(t)
	if err := w.swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	if exists(w.prevPost()) {
		t.Fatal("kept past the next restore")
	}
}

func TestEndSwapPutsTheRollbackPointBack(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	w := newSwapper(r.data)
	if err := w.swap(r.state(t)); err != nil {
		t.Fatal(err)
	}
	unlock, err := newSwapper(r.data).updatesLock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSwap(t.Context(), r.data, ""); err != nil {
		t.Fatal(err)
	}
	if err := EndSwap(t.Context(), r.data); !errors.Is(err, ErrUpdateRunning) {
		t.Fatalf("ended while the rollback point is aside: %v", err)
	}
	unlock()
	if err := EndSwap(t.Context(), r.data); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.data, "updates/previous/release.json")); string(b) != `{"confirmed":true}` {
		t.Fatalf("rollback point %q", b)
	}
	if j := r.state(t); j.State != swapEnded || j.Previous {
		t.Fatalf("journal %+v", j)
	}
}

func TestCheckSwapEnd(t *testing.T) {
	for state, refused := range map[string]bool{swapSwapping: true, swapSwapped: true, swapUndoing: true, swapConfirmed: true, swapPrepared: true, swapUndone: false, swapFailed: false, swapEnded: false} {
		data := t.TempDir()
		journalAt(t, data, state)
		if err := checkSwapEnd(data, false); (err != nil) != refused {
			t.Fatalf("%s: %v", state, err)
		}
	}
	if err := checkSwapEnd(t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	for state, refused := range map[string]bool{swapSwapping: true, swapSwapped: true, swapUndoing: true, swapConfirmed: false, swapPrepared: false} {
		data := t.TempDir()
		journalAt(t, data, state)
		if err := checkSwapEnd(data, true); (err != nil) != refused {
			t.Fatalf("forget %s: %v", state, err)
		}
	}
	data := t.TempDir()
	journalAt(t, data, swapUndone)
	j, _ := newSwapper(data).load()
	j.Previous = true
	if err := newSwapper(data).save(j); err != nil {
		t.Fatal(err)
	}
	if err := checkSwapEnd(data, false); !errors.Is(err, errSwapPrevious) {
		t.Fatalf("undone with the rollback point aside: %v", err)
	}
	prepared := t.TempDir()
	journalAt(t, prepared, swapPrepared)
	if err := checkSwapEnd(prepared, false); !errors.Is(err, errSwapPrepared) {
		t.Fatalf("prepared: %v", err)
	}
}

func TestRecoverSwapWaitsForTheHelper(t *testing.T) {
	r := newSwapRig(t)
	r.prepare(t)
	unlock, err := newSwapper(r.data).lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan time.Time, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		w := newSwapper(r.data)
		j, _ := w.load()
		_ = w.swap(j)
		at := time.Now()
		unlock()
		released <- at
	}()
	if err := RecoverSwap(t.Context(), r.data); err != nil {
		t.Fatal(err)
	}
	done := time.Now()
	if at := <-released; done.Before(at) {
		t.Fatal("the panel started while the helper still held the journal")
	}
	if j := r.state(t); j.State != swapSwapped || r.live(t)["db"] != "new db" {
		t.Fatalf("journal %+v", j)
	}

	defer func(d time.Duration) { recoverWait = d }(recoverWait)
	recoverWait = 50 * time.Millisecond
	stuck := newSwapRig(t)
	stuck.prepare(t)
	hold, err := newSwapper(stuck.data).lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	if err := RecoverSwap(t.Context(), stuck.data); err == nil || !strings.Contains(err.Error(), "helper holds") {
		t.Fatalf("started beside a stuck helper: %v", err)
	}
}

func TestEndSwapReopens(t *testing.T) {
	data := t.TempDir()
	journalAt(t, data, swapConfirmed)
	reopen, err := endSwap(t.Context(), "/", data)
	if err != nil {
		t.Fatal(err)
	}
	if st := journalState(t, data); st != swapEnded {
		t.Fatalf("state %s", st)
	}
	reopen()
	if j, _ := newSwapper(data).load(); j.State != swapConfirmed || j.Reported {
		t.Fatalf("reopened %+v", j)
	}
}

func TestEndSwapUnderATargetLeavesTheHost(t *testing.T) {
	host := newSwapRig(t)
	host.prepare(t)
	target := t.TempDir()
	data := host.data
	if err := os.MkdirAll(filepath.Join(target, data, "restore"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(host.data + "/restore/" + swapFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, data, "restore", swapFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Join(target, host.root), map[string]string{"etc.restore-new/x": "target"})
	if _, err := endSwap(t.Context(), target, data); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(target, host.root, "etc.restore-new")) {
		t.Fatal("the target's staged copy is left")
	}
	if !exists(filepath.Join(host.root, "etc.restore-new/master.key")) || host.state(t).State != swapPrepared {
		t.Fatal("a restore into a target dropped this host's prepared restore")
	}
}

func TestUndoInterruptedSwapReportsAnUnconfirmedRestore(t *testing.T) {
	for state, failed := range map[string]bool{swapSwapped: true, swapConfirmed: false} {
		r := newSwapRig(t)
		r.prepare(t)
		w := newSwapper(r.data)
		if err := w.swap(r.state(t)); err != nil {
			t.Fatal(err)
		}
		if state == swapConfirmed {
			if _, err := w.confirm(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		j, err := UndoInterruptedSwap(t.Context(), r.data)
		if err != nil {
			t.Fatal(err)
		}
		if (j.Failure != "") != failed {
			t.Fatalf("%s: failure %q", state, j.Failure)
		}
	}
}

func TestRestoreFailedUnreadableStaysTheSame(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: restoreFailedSetting, Value: "{", UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	a := s.RestoreFailed(ctx)
	time.Sleep(10 * time.Millisecond)
	b := s.RestoreFailed(ctx)
	if a == nil || b == nil || a.Error != "unreadable" || !a.At.Equal(b.At) {
		t.Fatalf("unreadable failure %+v %+v", a, b)
	}
}

func TestDismissRestoreFailedKeepsItOnAReadError(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: restoreFailedSetting, Value: `{"error":"x"}`, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if f, err := s.DismissRestoreFailed(gone); err == nil || f != nil {
		t.Fatalf("dismiss on a read error: %+v %v", f, err)
	}
	if f := s.RestoreFailed(ctx); f == nil || f.Error != "x" {
		t.Fatalf("failure after a refused dismiss: %+v", f)
	}
}

func TestPanelSwapUndoKeepsADatabaseThatNeverMovedAside(t *testing.T) {
	r := newSwapRig(t)
	if err := os.Remove(filepath.Join(r.data, "ingrest.db-wal")); err != nil {
		t.Fatal(err)
	}
	before := r.live(t)
	r.prepare(t)
	w := newSwapper(r.data)
	j := r.state(t)
	j.State, j.DBPhase = swapSwapping, phaseIn
	if err := os.Remove(filepath.Join(r.data, "ingrest.db.pre-restore")); err != nil {
		t.Fatal(err)
	}
	if err := w.save(j); err != nil {
		t.Fatal(err)
	}
	if err := w.undo(j); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("after undo of a lost aside step\n got %v\nwant %v", got, before)
	}
}

func TestSwapHelperStartsThePanelWhenItEnds(t *testing.T) {
	args := swapHelperArgs("/opt/ingrest/bin/ingrest", "/opt/ingrest/etc/config.yaml", time.Minute)
	if !slices.Contains(args, "--property=ExecStopPost=/usr/bin/systemctl --no-block start ingrest.service") {
		t.Fatalf("helper args %q", args)
	}
	if i := slices.Index(args, "/opt/ingrest/bin/ingrest"); i < 0 || slices.Index(args, "--confirm-timeout") < i {
		t.Fatalf("helper args %q", args)
	}
}

func TestPanelSwapUndoReplacesALeftoverRestoreCopy(t *testing.T) {
	r := newSwapRig(t)
	before := r.live(t)
	r.prepare(t)
	w := newSwapper(r.data)
	j := r.state(t)
	if err := w.swap(j); err != nil {
		t.Fatal(err)
	}
	writeTree(t, r.data, map[string]string{"ingrest.db-wal": "restored wal", "ingrest.db.restore-new-wal": "stale wal"})
	if err := w.undo(j); err != nil {
		t.Fatal(err)
	}
	if got := r.live(t); !maps.Equal(got, before) {
		t.Fatalf("after undo\n got %v\nwant %v", got, before)
	}
	stale, _ := filepath.Glob(filepath.Join(r.data, "ingrest.db.restore-new-wal.stale-*"))
	if len(stale) != 1 {
		t.Fatalf("the copy in the way is not kept: %v", stale)
	}
	if got, err := os.ReadFile(stale[0]); err != nil || string(got) != "stale wal" {
		t.Fatalf("kept copy %q %v", got, err)
	}
}
