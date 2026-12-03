package backups

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func storeConformance(t *testing.T, st objStore, big int) {
	t.Helper()
	ctx := t.Context()
	base := "conf-" + uuid.Must(uuid.NewV7()).String() + "/"
	blob := make([]byte, big)
	_, _ = rand.Read(blob)
	want := map[string][]byte{
		base + "s1/manifest.json":          []byte(`{"a":1}`),
		base + "s1/volumes/data.tar.zst":   blob,
		base + "s2/postgres/m/app.sql.zst": {},
	}
	check := func(step string, names ...string) {
		t.Helper()
		objs, err := st.List(ctx, base)
		if err != nil {
			t.Fatalf("%s: list: %v", step, err)
		}
		var got []string
		for _, o := range objs {
			got = append(got, o.Name)
			if int64(len(want[o.Name])) != o.Size {
				t.Fatalf("%s: %s has %d bytes, want %d", step, o.Name, o.Size, len(want[o.Name]))
			}
		}
		slices.Sort(got)
		slices.Sort(names)
		if !slices.Equal(got, names) {
			t.Fatalf("%s: listed %v, want %v", step, got, names)
		}
	}
	check("empty")
	for name, body := range want {
		if err := st.Put(ctx, name, bytes.NewReader(body)); err != nil {
			t.Fatalf("put %s: %v", name, err)
		}
	}
	all := []string{base + "s1/manifest.json", base + "s1/volumes/data.tar.zst", base + "s2/postgres/m/app.sql.zst"}
	check("written", all...)
	if objs, _ := st.List(ctx, base+"s1/"); len(objs) != 2 {
		t.Fatalf("prefix list %v", objs)
	}
	rc, err := st.Open(ctx, base+"s1/volumes/data.tar.zst")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, blob) {
		t.Fatalf("read back %d bytes, %v", len(got), err)
	}
	if err := st.Put(ctx, base+"s1/manifest.json", strings.NewReader("{}")); err != nil {
		t.Fatal(err)
	}
	want[base+"s1/manifest.json"] = []byte("{}")
	check("overwritten", all...)
	if _, err := st.Open(ctx, base+"nope"); !errors.Is(err, errObjNotFound) {
		t.Fatalf("missing object: %v", err)
	}
	for _, bad := range []string{"../x", "/abs", base + "a/../../b", ""} {
		if err := st.Put(ctx, bad, strings.NewReader("x")); err == nil {
			t.Fatalf("name %q accepted", bad)
		}
	}
	if err := st.Remove(ctx, all[:2]); err != nil {
		t.Fatal(err)
	}
	check("removed s1", all[2])
	if err := st.Remove(ctx, all[2:]); err != nil {
		t.Fatal(err)
	}
	check("removed all")
}

func TestLocalStore(t *testing.T) {
	storeConformance(t, localStore{root: t.TempDir()}, 1<<20)
}

func TestS3Store(t *testing.T) {
	raw := os.Getenv("INGREST_TEST_S3")
	if raw == "" {
		t.Skip("INGREST_TEST_S3=http://key:secret@host:port/bucket[/prefix] not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	st, err := newS3Store(storageConfig{Endpoint: u.Scheme + "://" + u.Host, Bucket: strings.Trim(u.Path, "/")}, storageSecret{AccessKey: u.User.Username(), SecretKey: pw})
	if err != nil {
		t.Fatal(err)
	}
	storeConformance(t, st, 40<<20)
}

func TestSFTPStore(t *testing.T) {
	raw, keyFile := os.Getenv("INGREST_TEST_SFTP"), os.Getenv("INGREST_TEST_SFTP_KEY")
	if raw == "" || keyFile == "" {
		t.Skip("INGREST_TEST_SFTP=sftp://user@host:port/path and INGREST_TEST_SFTP_KEY not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	known := t.TempDir() + "/known_hosts"
	cfg := storageConfig{Host: u.Hostname(), Port: port, User: u.User.Username(), Path: u.Path}
	st, err := newSFTPStore(t.Context(), cfg, storageSecret{PrivateKey: string(key)}, known)
	if err != nil {
		t.Fatal(err)
	}
	storeConformance(t, st, 8<<20)
	_ = st.Close()
	slash := cfg
	slash.Path = strings.TrimSuffix(cfg.Path, "/") + "/"
	st, err = newSFTPStore(t.Context(), slash, storageSecret{PrivateKey: string(key)}, known)
	if err != nil {
		t.Fatal(err)
	}
	storeConformance(t, st, 1<<10)
	_ = st.Close()
	pinned, err := os.ReadFile(known)
	if err != nil || len(pinned) == 0 {
		t.Fatalf("host key not pinned: %v", err)
	}
	if err := os.WriteFile(known, []byte(u.Hostname()+" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if port != 22 {
		_ = os.WriteFile(known, []byte("["+u.Hostname()+"]:"+u.Port()+" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"), 0o600)
	}
	if _, err := newSFTPStore(t.Context(), cfg, storageSecret{PrivateKey: string(key)}, known); err == nil {
		t.Fatal("a changed host key was accepted")
	}
}

func TestArchiveStoreOpenFailure(t *testing.T) {
	svc := &Service{}
	for _, v := range []storageView{
		{kind: KindSFTP, cfg: storageConfig{Host: "192.0.2.1", User: "u", Path: "/b"}, secret: storageSecret{PrivateKey: "not a key"}},
		{kind: KindS3, cfg: storageConfig{Endpoint: "http://[::1", Bucket: "b"}},
	} {
		st, err := svc.objStoreFor(t.Context(), v)
		if err == nil {
			t.Fatalf("%s: no error", v.kind)
		}
		if st != nil {
			t.Fatalf("%s: a failed store is a non-nil %T", v.kind, st)
		}
		target{view: v, obj: st, err: err}.close()
		closeTargets([]target{{view: v, obj: st, err: err}})
	}
}

type failingStore struct{ localStore }

func (failingStore) Put(_ context.Context, _ string, r io.Reader) error {
	_, _ = io.ReadFull(r, make([]byte, 16))
	return errors.New("connection reset")
}

func TestPutStreamWaitsForProducer(t *testing.T) {
	var finished atomic.Bool
	_, _, err := putStream(t.Context(), failingStore{}, "s/x.tar.zst", func(w io.Writer) error {
		defer finished.Store(true)
		buf := make([]byte, 64<<10)
		for range 256 {
			_, _ = rand.Read(buf)
			if _, err := w.Write(buf); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		t.Fatal("a failed upload returned no error")
	}
	if !finished.Load() {
		t.Fatal("putStream returned while the producer was still writing")
	}
}

func TestLocalRemoveDropsOnlyEmptiedDirs(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	st := localStore{root: root}
	for _, n := range []string{"set/s1/a/data", "set/s1/b", "set/s2/keep"} {
		if err := st.Put(ctx, n, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Remove(ctx, []string{"set/s1/a/data", "set/s1/b", "set/s9/gone"}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"set/s1": false, "set/s2/keep": true, "set": true, "": true} {
		if _, err := os.Stat(filepath.Join(root, p)); (err == nil) != want {
			t.Errorf("%q exists %v, want %v", p, err == nil, want)
		}
	}
	if err := st.Remove(ctx, []string{"../outside"}); err == nil {
		t.Fatal("a name outside the root was accepted")
	}
}
