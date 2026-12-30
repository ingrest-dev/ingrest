package postgres

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/mount"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func storedBackup(t *testing.T) (dir, name string) {
	t.Helper()
	dir, name = t.TempDir(), "base_1"
	parts := filepath.Join(dir, baseFolder, name, "tar_partitions")
	if err := os.MkdirAll(parts, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(parts, "part_1.tar.zst"), filepath.Join(dir, baseFolder, name+baseSentinel), filepath.Join(dir, baseFolder, "base_2"+baseSentinel)} {
		if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, name
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestFetchContainerIsConfined(t *testing.T) {
	s := newPitrService(t, t.TempDir())
	dir, name := storedBackup(t)
	key := filepath.Join(t.TempDir(), "id")
	if err := os.WriteFile(key, []byte("ssh key"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := walgEnv("/tmp/x", "PREFIX", "k", "admin-password", db.PgInstance{Host: "h", Username: "admin"}, db.PgPitr{})
	cases := map[string]struct {
		prefix  string
		env     []string
		network string
		want    []string
		binds   int
	}{
		"local": {"WALG_FILE_PREFIX=" + dir, nil, "none", []string{"WALG_FILE_PREFIX=/backup"}, 2},
		"s3":    {"WALG_S3_PREFIX=s3://b/p", []string{"AWS_ACCESS_KEY_ID=a", "AWS_SECRET_ACCESS_KEY=s"}, "host", []string{"WALG_S3_PREFIX=s3://b/p", "AWS_ACCESS_KEY_ID=a", "AWS_SECRET_ACCESS_KEY=s"}, 0},
		"sftp":  {"WALG_SSH_PREFIX=ssh://h/p", []string{"SSH_PORT=22", "SSH_PRIVATE_KEY_PATH=" + key}, "host", []string{"WALG_SSH_PREFIX=ssh://h/p", "SSH_PORT=22", "SSH_PRIVATE_KEY_PATH=/run/walg-key"}, 1},
	}
	for label, c := range cases {
		tmp := t.TempDir()
		env := slices.Clone(base)
		env[slices.Index(env, "PREFIX")] = c.prefix
		f := baseFetch{target: db.PgInstance{ID: "i", Name: "main", Major: 18, Image: "postgres:18"}, w: &walg{bin: "/tools/wal-g", env: append(env, c.env...)}, backup: name}
		cfg, hc, err := s.fetchSpec(f, tmp)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if cfg.User != "70:70" || !slices.Equal(hc.CapDrop, []string{"ALL"}) || !slices.Equal(hc.SecurityOpt, []string{"no-new-privileges"}) || !hc.ReadonlyRootfs || string(hc.NetworkMode) != c.network {
			t.Errorf("%s: %+v %+v", label, cfg, hc)
		}
		for _, e := range append(c.want, "WALG_LIBSODIUM_KEY=k") {
			if !slices.Contains(cfg.Env, e) {
				t.Errorf("%s: no %s in %v", label, e, cfg.Env)
			}
		}
		if strings.Contains(strings.Join(cfg.Env, " "), "admin") || !slices.Equal(cfg.Cmd, []string{"backup-fetch", "/var/lib/postgresql/18/docker", name}) {
			t.Errorf("%s: env %v cmd %v", label, cfg.Env, cfg.Cmd)
		}
		binds := 0
		for _, m := range hc.Mounts {
			switch {
			case !m.ReadOnly && (m.Type != mount.TypeVolume || m.Source != ContainerName("main")):
				t.Errorf("%s: writable %+v", label, m)
			case strings.HasPrefix(m.Target, fetchStore+"/"), m.Target == fetchKey:
				binds++
			}
		}
		if binds != c.binds {
			t.Errorf("%s: %d storage mounts in %+v", label, binds, hc.Mounts)
		}
	}
}

func TestShareBackupOpensOnlyThisBackup(t *testing.T) {
	dir, name := storedBackup(t)
	mounts, err := shareBackup(dir, name, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != 2 || mounts[0].Source != filepath.Join(dir, baseFolder, name) {
		t.Fatalf("%+v", mounts)
	}
	for path, want := range map[string]os.FileMode{
		name: 0o705, name + "/tar_partitions": 0o705, name + "/tar_partitions/part_1.tar.zst": 0o604, name + baseSentinel: 0o604,
		"base_2" + baseSentinel: 0o600, "": 0o700,
	} {
		if got := mode(t, filepath.Join(dir, baseFolder, path)); got != want {
			t.Errorf("%s: %o, want %o", path, got, want)
		}
	}
	if _, err := shareBackup(dir, "missing", t.TempDir()); err == nil {
		t.Error("a missing backup was shared")
	}
}

func TestShareBackupCopiesFromOpenFolders(t *testing.T) {
	dir, name := storedBackup(t)
	above := filepath.Dir(dir)
	for _, d := range []string{above, dir, filepath.Join(dir, baseFolder)} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := &walg{env: []string{filePrefix + dir}}
	if size, err := copySize(w, name); err != nil || size < 8 {
		t.Fatalf("size of the copy %d: %v", size, err)
	}
	tmp := t.TempDir()
	mounts, err := shareBackup(dir, name, tmp)
	if err != nil || len(mounts) != 2 || mounts[0].Source != filepath.Join(tmp, baseFolder, name) {
		t.Fatalf("%+v %v", mounts, err)
	}
	for path, want := range map[string]os.FileMode{name: 0o700, name + "/tar_partitions/part_1.tar.zst": 0o600, name + baseSentinel: 0o600} {
		if got := mode(t, filepath.Join(dir, baseFolder, path)); got != want {
			t.Errorf("%s: %o, want %o", path, got, want)
		}
	}
	if err := os.Chmod(above, 0o700); err != nil {
		t.Fatal(err)
	}
	if size, err := copySize(w, name); err != nil || size != 0 {
		t.Fatalf("a backup below a closed folder needs no copy: %d %v", size, err)
	}
}

func TestCopyBackupIsReadable(t *testing.T) {
	dir, name := storedBackup(t)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	entries := backupEntries(name)
	if size, err := backupSize(root, entries); err != nil || size < 8 {
		t.Fatalf("size %d %v", size, err)
	}
	tmp := t.TempDir()
	if err := copyBackup(root, entries, tmp); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(tmp, baseFolder, name, "tar_partitions", "part_1.tar.zst")
	if body, err := os.ReadFile(part); err != nil || string(body) != "data" || mode(t, part) != 0o644 || mode(t, filepath.Dir(part)) != 0o755 {
		t.Fatalf("%q %v", body, err)
	}
	if got := mode(t, filepath.Join(dir, baseFolder, name)); got != 0o700 {
		t.Fatalf("the storage changed: %o", got)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, baseFolder, name, "link")); err != nil {
		t.Fatal(err)
	}
	if err := copyBackup(root, entries, t.TempDir()); err == nil {
		t.Fatal("a link was copied")
	}
}
