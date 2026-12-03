package backups

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestS3VirtualHostEdits(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	key, secret := "AKIATEST", "secret-test"
	on, off := true, false
	in := func(vhost *bool, endpoint string) BackupStorageInput {
		return BackupStorageInput{Name: "oss", Kind: KindS3, Provider: "s3", Endpoint: endpoint, Bucket: "ingrest/backups", Region: "eu-central-1", AccessKey: &key, SecretKey: &secret, VirtualHost: vhost}
	}
	const oss = "https://s3.eu-central-1.example.com"
	check := func(step, id string, want bool) {
		t.Helper()
		r, err := s.storageRow(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.open(r)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.storageView(r, nil, nil).VirtualHost; got != want {
			t.Fatalf("%s: view virtual_host %v", step, got)
		}
		repo, err := s.repoAt(v, "set", "pw")
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(repo.args, "s3.bucket-lookup=dns"); got != want {
			t.Fatalf("%s: restic args %v", step, repo.args)
		}
		st, err := newS3Store(v.cfg, v.secret)
		if err != nil {
			t.Fatal(err)
		}
		if st.client.Options().UsePathStyle == want {
			t.Fatalf("%s: archive client path style %v", step, st.client.Options().UsePathStyle)
		}
		w, err := s.WalgStorage(ctx, id, "pitr/x")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(w.Env, "AWS_S3_FORCE_PATH_STYLE="+map[bool]string{true: "false", false: "true"}[want]) {
			t.Fatalf("%s: WAL-G env %v", step, w.Env)
		}
		access, _, err := s.StorageAccessFile(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(access), "force_path_style = false"); got != want {
			t.Fatalf("%s: storage access export:\n%s", step, access)
		}
	}
	st, err := s.CreateStorage(ctx, in(&on, oss))
	if err != nil {
		t.Fatal(err)
	}
	check("create on", st.ID, true)
	if _, err := s.UpdateStorage(ctx, st.ID, in(nil, oss)); err != nil {
		t.Fatal(err)
	}
	check("update without the field keeps it", st.ID, true)
	if _, err := s.UpdateStorage(ctx, st.ID, in(nil, "https://s3.eu-west-1.example.com")); err != nil {
		t.Fatal(err)
	}
	check("endpoint change keeps it", st.ID, true)
	if _, err := s.UpdateStorage(ctx, st.ID, in(&off, "https://s3.eu-west-1.example.com")); err != nil {
		t.Fatal(err)
	}
	check("turned off", st.ID, false)
	if _, err := s.UpdateStorage(ctx, st.ID, in(&on, "https://s3.eu-west-1.example.com")); err != nil {
		t.Fatal(err)
	}
	check("turned on again", st.ID, true)
	plain, err := s.CreateStorage(ctx, BackupStorageInput{Name: "minio", Kind: KindS3, Provider: "s3", Endpoint: "https://minio.example.com", Bucket: "plain-bucket", AccessKey: &key, SecretKey: &secret})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.storageRow(ctx, plain.ID)
	if s.storageView(r, nil, nil).VirtualHost {
		t.Fatal("a new storage defaults to path style")
	}
}

func TestS3VirtualHostFlow(t *testing.T) {
	rcloneBin, resticBin, walgBin, domain := os.Getenv("INGREST_TEST_RCLONE"), os.Getenv("INGREST_TEST_RESTIC"), os.Getenv("INGREST_TEST_WALG"), os.Getenv("INGREST_TEST_VHOST_DOMAIN")
	if rcloneBin == "" || resticBin == "" || walgBin == "" || domain == "" {
		t.Skip("set INGREST_TEST_RCLONE, INGREST_TEST_RESTIC, INGREST_TEST_WALG and INGREST_TEST_VHOST_DOMAIN (a wildcard name for 127.0.0.1, e.g. 127.0.0.1.nip.io)")
	}
	s := newTestService(t)
	ctx := t.Context()
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.Symlink(resticBin, s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	_, port, _ := net.SplitHostPort(addr)
	served := t.TempDir()
	_ = os.Mkdir(filepath.Join(served, "ingrest"), 0o700)
	srv := exec.CommandContext(ctx, rcloneBin, "serve", "s3", served, "--addr", addr, "--force-path-style=false")
	srv.Env = []string{"RCLONE_CONFIG=/dev/null"}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	waitListen(t, addr)
	key, secret := "ak", "sk"
	on, off := true, false
	in := BackupStorageInput{Name: "vh", Kind: KindS3, Provider: "s3", Endpoint: "http://" + domain + ":" + port, Bucket: "ingrest/repos", Region: "us-east-1", AccessKey: &key, SecretKey: &secret, VirtualHost: &off}
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	repoOf := func() (storageView, *repo) {
		t.Helper()
		r, _ := s.storageRow(ctx, st.ID)
		v, _ := s.open(r)
		rp, err := s.repoAt(v, "set1", "pw")
		if err != nil {
			t.Fatal(err)
		}
		return v, rp
	}
	_, rp := repoOf()
	if _, err := s.ensureRepo(ctx, rp, &testLog{t: t}, false); err == nil {
		t.Fatal("path style created a repository on a virtual-host-only server")
	}
	in.VirtualHost = &on
	if _, err := s.UpdateStorage(ctx, st.ID, in); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TestStorage(ctx, in); err != nil {
		t.Fatal(err)
	}
	v, rp := repoOf()
	if _, err := s.ensureRepo(ctx, rp, &testLog{t: t}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(served, "ingrest", "repos", "set1", "config")); err != nil {
		t.Fatalf("restic repository not in the bucket: %v", err)
	}
	obj, err := s.objStoreFor(ctx, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := obj.Put(ctx, "arch/x.txt", strings.NewReader("archive over vhost")); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(served, "ingrest", "repos", "arch", "x.txt")); err != nil || string(raw) != "archive over vhost" {
		t.Fatalf("archive object %q %v", raw, err)
	}
	w, err := s.WalgStorage(ctx, st.ID, "pitr/pg1")
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "seg")
	_ = os.WriteFile(src, []byte("wal bytes"), 0o600)
	cmd := exec.CommandContext(ctx, walgBin, "st", "put", "--no-compress", src, "walg-check/seg")
	cmd.Env = append([]string{w.Prefix, "PATH=" + os.Getenv("PATH")}, w.Env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wal-g st put: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(served, "ingrest", "repos", "pitr", "pg1", "walg-check", "seg")); err != nil {
		t.Fatalf("WAL-G object not in the bucket: %v", err)
	}
}
