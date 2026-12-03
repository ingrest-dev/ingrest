package backups

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
)

type failAfter struct {
	r io.Reader
	n int
}

func (f *failAfter) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, errors.New("source broke")
	}
	n, err := f.r.Read(p[:min(len(p), f.n)])
	f.n -= n
	return n, err
}

func testRcloneStore(t *testing.T, encrypt bool) (*rcloneStore, string) {
	t.Helper()
	bin := os.Getenv("INGREST_TEST_RCLONE")
	if bin == "" {
		t.Skip("set INGREST_TEST_RCLONE")
	}
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote")
	tmp := filepath.Join(dir, "tmp")
	_ = os.MkdirAll(tmp, 0o700)
	_ = os.MkdirAll(remote, 0o700)
	base := rclone.Remote{Name: "igtest", Type: "local"}
	st := &rcloneStore{
		bin:  bin,
		tmp:  tmp,
		env:  append(append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + tmp}, rclone.BaseEnv(filepath.Join(dir, "cache"), "")...), base.Env()...),
		root: base.Name + ":" + remote + "/",
	}
	if encrypt {
		v := storageView{id: "test", cfg: storageConfig{Path: remote}, secret: storageSecret{CryptPass: "p1", CryptSalt: "p2"}}
		crypt := v.cryptRemote()
		crypt.Options["remote"] = base.Name + ":" + remote
		st.env = append(st.env, crypt.Env()...)
		st.root = crypt.Name + ":"
	}
	return st, remote
}

func TestRcloneStore(t *testing.T) {
	for _, tc := range []struct {
		name            string
		encrypt, stream bool
	}{{"stream", false, true}, {"spool", false, false}, {"crypt", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			st, remote := testRcloneStore(t, tc.encrypt)
			ctx := t.Context()
			if !tc.stream {
				st.probed = true
			}
			if got := st.streams(ctx); got != tc.stream {
				t.Fatalf("streams %v", got)
			}
			list := func() []string {
				t.Helper()
				objs, err := st.List(ctx, "set/")
				if err != nil {
					t.Fatal(err)
				}
				var names []string
				for _, o := range objs {
					names = append(names, o.Name)
				}
				slices.Sort(names)
				return names
			}
			if got := list(); len(got) != 0 {
				t.Fatalf("empty store lists %v", got)
			}
			about, err := st.run(ctx, nil, "about", "--json", st.root)
			if err != nil {
				t.Fatal(err)
			}
			if q, err := parseAbout(about, time.Now()); err != nil || q == nil || q.Free == nil || *q.Free <= 0 || q.Total == nil || *q.Total < *q.Free {
				t.Fatalf("about %s: %+v %v", about, q, err)
			}
			if q, err := parseAbout([]byte("{}"), time.Now()); q != nil || err != nil {
				t.Fatalf("empty about: %+v %v", q, err)
			}
			if _, err := st.Open(ctx, "set/s1/manifest.json"); !errors.Is(err, errObjNotFound) {
				t.Fatalf("missing object: %v", err)
			}
			big := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
			if err := st.Put(ctx, "set/s1/data.tar.zst", bytes.NewReader(big)); err != nil {
				t.Fatal(err)
			}
			if err := st.Put(ctx, "set/s1/manifest.json", strings.NewReader(`{"items":[]}`)); err != nil {
				t.Fatal(err)
			}
			if err := st.Put(ctx, "set/s2/data.tar.zst", &failAfter{r: bytes.NewReader(big), n: 300 << 10}); err == nil || !strings.Contains(err.Error(), "source broke") {
				t.Fatalf("broken source: %v", err)
			}
			if got := list(); !slices.Equal(got, []string{"set/s1/data.tar.zst", "set/s1/manifest.json"}) {
				var on []string
				_ = filepath.WalkDir(remote, func(p string, d os.DirEntry, err error) error { on = append(on, p); return nil })
				t.Fatalf("after a broken upload: %v\non disk %v", got, on)
			}
			rc, err := st.Open(ctx, "set/s1/data.tar.zst")
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil || !bytes.Equal(got, big) {
				t.Fatalf("read back %d bytes, %v", len(got), err)
			}
			rc, err = st.Open(ctx, "set/s1/data.tar.zst")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rc.Read(make([]byte, 10)); err != nil {
				t.Fatal(err)
			}
			_ = rc.Close()
			raw, _ := os.ReadFile(filepath.Join(remote, "set", "s1", "manifest.json"+map[bool]string{true: ".bin"}[tc.encrypt]))
			if tc.encrypt == bytes.Contains(raw, []byte("items")) {
				t.Fatalf("remote bytes %q", raw)
			}
			if _, err := st.Open(ctx, "../x"); err == nil {
				t.Fatal("escaping name accepted")
			}
			if err := st.Remove(ctx, []string{"set/s1/data.tar.zst", "set/s1/manifest.json", "set/s9/gone"}); err != nil {
				t.Fatal(err)
			}
			if got := list(); len(got) != 0 {
				t.Fatalf("after remove: %v", got)
			}
			if _, err := os.Stat(filepath.Join(remote, "set", "s1")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("empty snapshot dir left: %v", err)
			}
		})
	}
}

func TestRcloneStreamsRetriesAfterFailure(t *testing.T) {
	st, _ := testRcloneStore(t, false)
	bin := st.bin
	st.bin = filepath.Join(t.TempDir(), "missing")
	if st.streams(t.Context()) {
		t.Fatal("a failed probe reports streaming")
	}
	st.bin = bin
	if !st.streams(t.Context()) {
		t.Fatal("a failed probe stuck for the life of the store")
	}
}

const fakeSpoolRclone = `#!/bin/sh
ctl=__CTL__
echo "$*" >> "$ctl/calls"
case "$1" in
copyto)
	dst="${3#igtest:}"
	mkdir -p "$(dirname "$dst")"
	if [ -f "$ctl/fail" ]; then
		head -c 3 "$2" > "$dst"
		echo "ERROR : upload failed" >&2
		exit 1
	fi
	cp "$2" "$dst"
	;;
deletefile)
	rm -f "${2#igtest:}"
	;;
*)
	exit 1
	;;
esac
`

func TestRcloneSpoolPutDropsFailedUpload(t *testing.T) {
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote")
	tmp := filepath.Join(dir, "tmp")
	ctl := filepath.Join(dir, "ctl")
	for _, d := range []string{remote, tmp, ctl} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "rclone")
	if err := os.WriteFile(bin, []byte(strings.ReplaceAll(fakeSpoolRclone, "__CTL__", ctl)), 0o700); err != nil {
		t.Fatal(err)
	}
	st := &rcloneStore{bin: bin, tmp: tmp, env: []string{"PATH=" + os.Getenv("PATH")}, root: "igtest:" + remote + "/", probed: true}
	ctx := t.Context()
	want := map[string]string{}
	invariants := func(step string) {
		t.Helper()
		got := map[string]string{}
		_ = filepath.WalkDir(remote, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				raw, _ := os.ReadFile(p)
				rel, _ := filepath.Rel(remote, p)
				got[filepath.ToSlash(rel)] = string(raw)
			}
			return nil
		})
		if !maps.Equal(got, want) {
			t.Fatalf("%s: remote %v, want %v", step, got, want)
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Fatalf("%s: spool files left %v", step, left)
		}
	}
	fail := filepath.Join(ctl, "fail")

	if err := st.Put(ctx, "set/s1/data.tar.zst", strings.NewReader("first upload")); err != nil {
		t.Fatal(err)
	}
	want["set/s1/data.tar.zst"] = "first upload"
	invariants("upload")

	if err := os.WriteFile(fail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(ctx, "set/s2/data.tar.zst", strings.NewReader("second upload")); err == nil || !strings.Contains(err.Error(), "upload failed") {
		t.Fatalf("failed upload: %v", err)
	}
	invariants("failed upload")
	calls, _ := os.ReadFile(filepath.Join(ctl, "calls"))
	if !strings.Contains(string(calls), "deletefile igtest:"+remote+"/set/s2/data.tar.zst") {
		t.Fatalf("a failed upload was not dropped:\n%s", calls)
	}

	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(ctx, "set/s2/data.tar.zst", strings.NewReader("second upload")); err != nil {
		t.Fatal(err)
	}
	want["set/s2/data.tar.zst"] = "second upload"
	invariants("retry")
}
