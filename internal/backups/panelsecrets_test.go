package backups

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type panelRig struct {
	*testing.T
	s     *Service
	root  string
	tls   string
	clock time.Time
	plain target
	safe  target
}

var liveFiles = []string{
	"etc/master.key",
	"etc/tls/key.pem",
	"data/ingrest.db",
	"data/ingrest.db-wal",
	"data/updates/previous/ingrest.db",
	"data/agent/key.pem",
	"data/controller/key.pem",
	"data/certs-export/site/privkey.pem",
	"data/backups/safety/pack",
	"edge/certs/a/privkey.pem",
	"edge/certs/a/fullchain.pem",
}

var plainFiles = []string{"etc/config.yaml", "etc/tls/cert.pem", "data/shield/bots.json", "edge/conf/site.conf"}

func newPanelRig(t *testing.T) *panelRig {
	t.Helper()
	s := newTestService(t)
	base := t.TempDir()
	r := &panelRig{T: t, s: s, root: filepath.Join(base, "ingrest"), tls: filepath.Join(base, "own", "panel.key"), clock: time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)}
	s.deps.Data = filepath.Join(r.root, "data")
	s.deps.MasterKey = filepath.Join(r.root, "etc", "master.key")
	s.deps.Secrets = []string{
		filepath.Join(r.root, "data", "agent"), filepath.Join(r.root, "data", "controller"), filepath.Join(r.root, "data", "certs-export"),
		filepath.Join(r.root, "edge", "certs"), filepath.Join(r.root, "etc", "tls", "key.pem"), r.tls, "", filepath.Join(r.root, "absent"),
	}
	st, err := s.CreateStorage(t.Context(), BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AK"), SecretKey: ptr("SK")})
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.open(mustStorageRow(t, s, st.ID))
	if err != nil {
		t.Fatal(err)
	}
	obj := localStore{root: t.TempDir()}
	r.plain = target{view: view, obj: obj, set: "set"}
	r.safe = target{view: storageView{name: "disk", kind: KindLocal}, obj: obj, set: "set"}
	r.write("old")
	return r
}

func (r *panelRig) write(gen string) {
	r.Helper()
	files := map[string]string{}
	for _, n := range append(slices.Clone(liveFiles), plainFiles...) {
		files[n] = gen + " " + n
	}
	put(r.T, r.root, files)
	put(r.T, filepath.Dir(r.tls), map[string]string{"panel.key": gen + " own"})
}

func (r *panelRig) archive(to target, src ...string) (string, BackupItem, targetOutcome) {
	r.Helper()
	ctx := r.Context()
	spec := BackupSetSpec{Format: FormatArchive, Keep: BackupKeep{Daily: 9}}
	for _, p := range src {
		spec.Sources = append(spec.Sources, BackupSource{Kind: SourcePath, Path: p})
	}
	row := db.BackupSet{ID: "set", Name: "set"}
	staged, err := r.s.stage(ctx, &testLog{t: r.T}, row, spec)
	if err != nil {
		r.Fatal(err)
	}
	if err := os.RemoveAll(r.s.backupsDir("stage")); err != nil {
		r.Fatal(err)
	}
	r.clock = r.clock.Add(time.Hour)
	out, err := r.s.archiveTo(ctx, &testLog{t: r.T}, row, spec, staged, to, r.clock)
	if err != nil {
		r.Fatal(err)
	}
	m, err := readArchiveManifest(ctx, to.obj, "set", out.sum.SnapshotID, newManifestKey(r.s.deps.Box))
	if err != nil {
		r.Fatal(err)
	}
	return out.sum.SnapshotID, m.Items[0], out
}

func (r *panelRig) stored(snap string, it BackupItem) map[string]string {
	r.Helper()
	dir := r.TempDir()
	if err := r.s.extractItem(r.Context(), &testLog{t: r.T}, r.plain, "set", snap, it, dir, nil); err != nil {
		r.Fatal(err)
	}
	out := map[string]string{}
	for n, body := range tree(r.T, dir) {
		out[strings.TrimPrefix(strings.TrimPrefix(n, stripRoot(it.Paths[0])), "/")] = body
	}
	return out
}

func (r *panelRig) restore(from target, snap string, it BackupItem, subs ...string) error {
	r.Helper()
	return r.s.restoreSpots(r.Context(), &testLog{t: r.T}, from, snap, it, itemSpots(it, it.Paths[0], subs))
}

func (r *panelRig) check(step string, want map[string]string) {
	r.Helper()
	got := tree(r.T, r.root)
	if !same(got, want) {
		for _, n := range slices.Sorted(maps.Keys(got)) {
			if want[n] != got[n] {
				r.Errorf("%s: %s = %q, want %q", step, n, got[n], want[n])
			}
		}
		for _, n := range slices.Sorted(maps.Keys(want)) {
			if _, ok := got[n]; !ok {
				r.Errorf("%s: %s is gone", step, n)
			}
		}
		r.FailNow()
	}
}

func generation(live, plain string) map[string]string {
	out := map[string]string{}
	for _, n := range liveFiles {
		out[n] = live + " " + n
	}
	for _, n := range plainFiles {
		out[n] = plain + " " + n
	}
	return out
}

func TestPlainArchiveLeavesOutLiveSecrets(t *testing.T) {
	r := newPanelRig(t)
	snap, it, out := r.archive(r.plain, r.root)
	got := r.stored(snap, it)
	for _, n := range liveFiles {
		if _, ok := got[n]; ok {
			t.Errorf("the archive holds %s", n)
		}
	}
	for _, n := range plainFiles {
		if got[n] != "old "+n {
			t.Errorf("%s = %q", n, got[n])
		}
	}
	if len(out.incomplete) != 0 || len(out.warnings) != 1 {
		t.Fatalf("incomplete %v, warnings %v", out.incomplete, out.warnings)
	}
	for _, want := range []string{"master key", "panel database", "data/ingrest.db", "data/agent", "data/controller", "data/certs-export", "data/updates", "edge/certs", "etc/tls/key.pem"} {
		if !strings.Contains(out.warnings[0], want) {
			t.Errorf("the warning does not name %s: %s", want, out.warnings[0])
		}
	}

	snap, it, out = r.archive(r.safe, r.root)
	if got := r.stored(snap, it); !same(got, generation("old", "old")) || len(out.warnings) != 0 {
		t.Fatalf("a local storage lost files: %v, warnings %v", got, out.warnings)
	}
}

func TestPlainArchiveOfASecretItself(t *testing.T) {
	r := newPanelRig(t)
	link := filepath.Join(t.TempDir(), "edge")
	if err := os.Symlink(filepath.Join(r.root, "edge"), link); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		r.tls,
		filepath.Join(r.root, "data", "ingrest.db"),
		filepath.Join(r.root, "edge", "certs"),
		filepath.Join(r.root, "edge", "certs", "a"),
		filepath.Join(r.root, "edge", "certs", "a", "privkey.pem"),
		filepath.Join(link, "certs", "a"),
		filepath.Join(r.root, "data", "certs-export", "site"),
	} {
		snap, it, out := r.archive(r.plain, src)
		if got := r.stored(snap, it); len(got) != 0 {
			t.Errorf("%s: stored %v", src, got)
		}
		if len(out.incomplete) != 0 || !strings.Contains(out.retention, "nothing of "+src) || len(out.warnings) != 1 || !strings.Contains(out.warnings[0], src) || strings.Contains(out.warnings[0], "master key") {
			t.Errorf("%s: incomplete %v, warnings %v", src, out.incomplete, out.warnings)
		}
	}
	for src, file := range map[string]string{filepath.Dir(r.tls): "panel.key", filepath.Join(link, "conf"): ""} {
		put(t, src, map[string]string{"note": "n"})
		snap, it, out := r.archive(r.plain, src)
		got := r.stored(snap, it)
		if _, ok := got[file]; ok || got["note"] != "n" || len(out.incomplete) != 0 || (len(out.warnings) == 1) != (file != "") {
			t.Errorf("%s: stored %v, incomplete %v, warnings %v", src, got, out.incomplete, out.warnings)
		}
	}
}

func TestPlainArchiveSkipsSecretsMadeDuringTheRun(t *testing.T) {
	r := newPanelRig(t)
	wal := filepath.Join(r.root, "data", "ingrest.db-wal")
	if err := os.Remove(wal); err != nil {
		t.Fatal(err)
	}
	hide, err := r.s.keyCopies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	put(t, r.root, map[string]string{"data/ingrest.db-wal": "new", "edge/certs/b/privkey.pem": "new", "data/controller/new.pem": "new"})
	for _, n := range tarNames(t, hide, r.root) {
		if strings.Contains(n, "-wal") || strings.Contains(n, "certs/") || strings.Contains(n, "controller") {
			t.Errorf("stored %s", n)
		}
	}
}

func TestPlainArchiveRestoreKeepsLiveSecrets(t *testing.T) {
	r := newPanelRig(t)
	snap, it, _ := r.archive(r.plain, r.root)

	r.write("live")
	put(t, r.root, map[string]string{"stray": "x", "data/stray": "x", "edge/certs/b/privkey.pem": "issued later"})
	want := generation("live", "old")
	want["edge/certs/b/privkey.pem"] = "issued later"
	if err := r.restore(r.plain, snap, it); err != nil {
		t.Fatal(err)
	}
	r.check("whole folder", want)

	put(t, r.root, map[string]string{"data/shield/bots.json": "edited", "data/stray": "x", "etc/config.yaml": "edited"})
	if err := r.restore(r.plain, snap, it, "data"); err != nil {
		t.Fatal(err)
	}
	want["etc/config.yaml"] = "edited"
	r.check("one subfolder", want)

	put(t, r.root, map[string]string{"data/ingrest.db": "live 2", "edge/conf/site.conf": "edited", "edge/stray": "x"})
	want["data/ingrest.db"] = "live 2"
	if err := r.restore(r.plain, snap, it, "data", "edge", "etc"); err != nil {
		t.Fatal(err)
	}
	want["etc/config.yaml"] = "old etc/config.yaml"
	r.check("several subfolders", want)

	for _, subs := range [][]string{{"edge/certs"}, {"data/ingrest.db"}, {"edge/certs", "etc/tls/key.pem"}} {
		if err := r.restore(r.plain, snap, it, subs...); !errors.Is(err, errUnchanged) {
			t.Fatalf("%v: %v", subs, err)
		}
		r.check("what the archive lacks: "+strings.Join(subs, ", "), want)
	}
}

func TestEarlierPlainArchiveRestore(t *testing.T) {
	r := newPanelRig(t)
	snap, it, _ := r.archive(r.safe, r.root)

	r.write("live")
	want := generation("live", "old")
	if err := r.restore(r.plain, snap, it); err != nil {
		t.Fatal(err)
	}
	r.check("whole folder", want)

	if err := r.restore(r.plain, snap, it, "edge/certs/a"); err != nil {
		t.Fatal(err)
	}
	want["edge/certs/a/privkey.pem"], want["edge/certs/a/fullchain.pem"] = "old edge/certs/a/privkey.pem", "old edge/certs/a/fullchain.pem"
	r.check("a certificate chosen by itself", want)

	r.write("live")
	if err := r.restore(r.plain, snap, it, "edge/certs", "etc/tls/key.pem"); err != nil {
		t.Fatal(err)
	}
	want = generation("live", "live")
	for _, n := range []string{"edge/certs/a/privkey.pem", "edge/certs/a/fullchain.pem", "etc/tls/key.pem"} {
		want[n] = "old " + n
	}
	r.check("secrets chosen among several", want)

	if err := r.restore(r.safe, snap, it); err != nil {
		t.Fatal(err)
	}
	want = generation("old", "old")
	want["etc/master.key"] = "live etc/master.key"
	want["data/backups/safety/pack"] = "live data/backups/safety/pack"
	r.check("a local storage puts everything back", want)
}

func TestRetentionBesideASecretSource(t *testing.T) {
	r := newPanelRig(t)
	keepOne := func(src ...string) int {
		before := 0
		for i := range 3 {
			snap, _, out := r.archive(r.plain, src...)
			if !strings.Contains(out.retention, "nothing of ") || len(out.incomplete) != 0 {
				t.Fatalf("%v: %q %v", src, out.retention, out.incomplete)
			}
			snaps, err := listArchive(t.Context(), r.plain.obj, "set")
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				before = len(snaps)
			}
			if !slices.ContainsFunc(snaps, func(s archiveSnap) bool { return s.ID == snap }) {
				t.Fatalf("the new snapshot is gone")
			}
			if i == 2 {
				return len(snaps) - before
			}
		}
		return 0
	}
	certs := filepath.Join(r.root, "edge", "certs")
	if got := keepOne(certs); got != 2 {
		t.Fatalf("empty snapshots pushed out %d older ones", 2-got)
	}
	site := t.TempDir()
	put(t, site, map[string]string{"index.html": "x"})
	if got := keepOne(certs, site); got == 2 {
		t.Fatal("retention does not run for the rest of the set")
	}
}
