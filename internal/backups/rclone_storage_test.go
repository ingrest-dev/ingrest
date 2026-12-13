package backups

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/postgres"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestProvidersCatalog(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range providers {
		if seen[p.id] {
			t.Fatalf("duplicate provider %s", p.id)
		}
		seen[p.id] = true
		if p.kind != KindRclone {
			if p.backend != "" || len(p.fields) > 0 {
				t.Fatalf("%s: native provider with rclone fields", p.id)
			}
			continue
		}
		if p.pathHint == "" {
			t.Fatalf("%s: no path hint", p.id)
		}
		for _, f := range p.fields {
			if strings.HasSuffix(f.name, "_command") || strings.HasSuffix(f.name, "_file") || f.name == "ssh" || !optionNameRe.MatchString(f.name) {
				t.Fatalf("%s: forbidden option %s", p.id, f.name)
			}
			if _, ok := p.option(f); !ok {
				t.Fatalf("%s: option %s is not in the rclone catalog", p.id, f.name)
			}
		}
		for k := range p.fixed {
			if _, ok := p.option(field{name: k}); !ok {
				t.Fatalf("%s: fixed option %s is not in the rclone catalog", p.id, k)
			}
		}
		if slices.Contains([]string{"local", "alias", "union", "combine", "memory"}, p.backend) {
			t.Fatalf("%s: backend %s is not allowed", p.id, p.backend)
		}
		v := p.view()
		if !v.Features.Archive || v.Features.Pitr == p.noPitr || !v.Features.Restic {
			t.Fatalf("%s: features %+v", p.id, v.Features)
		}
		if p.serial && !p.noPitr {
			t.Fatalf("%s: a serial storage cannot keep the 5-minute WAL push", p.id)
		}
		hasApp := slices.ContainsFunc(p.fields, func(f field) bool { return f.name == "client_id" && f.required && f.location }) &&
			slices.ContainsFunc(p.fields, func(f field) bool { return f.name == "client_secret" && f.required && f.secret })
		switch p.connect {
		case ConnectOAuth:
			if p.redirect == "" || hasApp == (p.redirect == redirectRclone) {
				t.Fatalf("%s: an OAuth provider needs the owner's app and its redirect URI, or rclone's public client", p.id)
			}
		case ConnectLogin:
			if p.redirect != "" || hasApp {
				t.Fatalf("%s: a login provider with an OAuth app", p.id)
			}
		case "":
			if p.serial || p.redirect != "" {
				t.Fatalf("%s: serial or redirect without a connection", p.id)
			}
		default:
			t.Fatalf("%s: connect %q", p.id, p.connect)
		}
	}
	for _, kind := range []string{KindLocal, KindS3, KindSFTP, KindREST} {
		if p, ok := providerByID(defaultProvider(kind)); !ok || p.kind != kind {
			t.Fatalf("default provider for %s", kind)
		}
	}
	next, _ := providerByID("nextcloud")
	v := next.view()
	pass := v.Fields[slices.IndexFunc(v.Fields, func(f BackupStorageField) bool { return f.Name == "pass" })]
	if !pass.Secret || !pass.Required || pass.Help == "" {
		t.Fatalf("nextcloud pass %+v", pass)
	}
}

func TestRcloneStorageEdits(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	const pass, pass2 = "app-pass-one", "app-pass-two"
	var id string
	stored := func() storageView {
		t.Helper()
		r, err := s.storageRow(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.open(r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	noLeak := func(step string, st *BackupStorage) {
		t.Helper()
		raw, _ := json.Marshal(st)
		for _, secret := range []string{pass, pass2, "bearer-xyz"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s: secret in the view: %s", step, raw)
			}
		}
	}
	base := func() BackupStorageInput {
		return BackupStorageInput{
			Name: "cloud", Kind: KindRclone, Provider: "nextcloud", Path: "/backups/",
			Options: map[string]string{"url": "https://cloud.example.com/remote.php/dav/files/me/", "user": "me"},
		}
	}
	refuse := func(step, field string, in BackupStorageInput) {
		t.Helper()
		var before storageView
		if id != "" {
			before = stored()
		}
		var err error
		if id == "" {
			_, err = s.CreateStorage(ctx, in)
		} else {
			_, err = s.UpdateStorage(ctx, id, in)
		}
		if got := fieldOf(err); got != field {
			t.Fatalf("%s: field %q (%v), want %q", step, got, err, field)
		}
		if id != "" {
			after := stored()
			if !sameLocation(before.cfg, after.cfg) || !maps.Equal(before.cfg.Options, after.cfg.Options) || !slices.Equal(slices.Sorted(mapsKeys(before.secret.Options)), slices.Sorted(mapsKeys(after.secret.Options))) || before.secret.Options["pass"] != after.secret.Options["pass"] {
				t.Fatalf("%s: a refused edit changed the storage", step)
			}
		}
	}

	refuse("create without the password", "secret_options.pass", base())
	in := base()
	in.SecretOptions = map[string]string{"pass": pass}
	in.Options["vendor"] = "owncloud"
	refuse("fixed vendor cannot be set", "options.vendor", in)
	delete(in.Options, "vendor")
	in.Options["bearer_token_command"] = "id"
	refuse("commands are not options", "options.bearer_token_command", in)
	delete(in.Options, "bearer_token_command")
	in.Options["pass"] = pass
	refuse("secret sent as a plain option", "options.pass", in)
	delete(in.Options, "pass")
	in.Path = "a/../b"
	refuse("dot-dot path", "path", in)
	in.Path = "/backups/"
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id = st.ID
	noLeak("created", st)
	if st.Provider != "nextcloud" || st.Backend != "webdav" || !st.Encrypt || st.Path != "backups" || !slices.Equal(st.SecretOptions, []string{"pass"}) || st.Options["vendor"] != "" || st.URL != "cloud.example.com/remote.php/dav/files/me · backups" {
		t.Fatalf("created %+v", st)
	}
	if v := stored(); v.cfg.Options["vendor"] != "nextcloud" || v.secret.Options["pass"] != pass || v.secret.CryptPass == "" || v.secret.CryptSalt == "" {
		t.Fatalf("stored %+v", v)
	}
	crypt := stored().secret.CryptPass

	rename := base()
	rename.Name = "cloud2"
	st, err = s.UpdateStorage(ctx, id, rename)
	if err != nil {
		t.Fatal(err)
	}
	noLeak("renamed", st)
	if v := stored(); v.secret.Options["pass"] != pass || v.secret.CryptPass != crypt {
		t.Fatalf("rename lost secrets: %+v", v.secret)
	}

	moved := base()
	moved.Name = "cloud2"
	moved.Options["url"] = "https://evil.example.com/dav/"
	refuse("new url without the password", "secret_options.pass", moved)
	moved.SecretOptions = map[string]string{"pass": pass2}
	if st, err = s.UpdateStorage(ctx, id, moved); err != nil {
		t.Fatal(err)
	}
	noLeak("moved", st)
	if v := stored(); v.secret.Options["pass"] != pass2 || v.cfg.Options["url"] != "https://evil.example.com/dav/" || v.secret.CryptPass != crypt {
		t.Fatalf("moved %+v", v)
	}

	plain := moved
	plain.SecretOptions = nil
	plain.Encrypt = ptr(false)
	refuse("encryption is fixed", "encrypt", plain)
	other := moved
	other.SecretOptions = nil
	other.Provider = "owncloud"
	refuse("provider is fixed", "provider", other)
	kind := moved
	kind.Kind, kind.Provider, kind.Path, kind.Options, kind.SecretOptions = KindLocal, "", "/srv/x", nil, nil
	refuse("kind is fixed", "kind", kind)

	dav, err := s.CreateStorage(ctx, BackupStorageInput{
		Name: "dav", Kind: KindRclone, Provider: "webdav", Path: "repos", Encrypt: ptr(false),
		Options: map[string]string{"url": "https://dav.example.com"}, SecretOptions: map[string]string{"bearer_token": "bearer-xyz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	noLeak("webdav", dav)
	id = dav.ID
	if v := stored(); v.cfg.Encrypt || v.secret.CryptPass != "" || v.secret.Options["bearer_token"] != "bearer-xyz" {
		t.Fatalf("webdav stored %+v", v)
	}
	cleared, err := s.UpdateStorage(ctx, id, BackupStorageInput{
		Name: "dav", Kind: KindRclone, Provider: "webdav", Path: "repos",
		Options: map[string]string{"url": "https://dav.example.com"}, SecretOptions: map[string]string{"bearer_token": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared.SecretOptions) != 0 || stored().secret.Options != nil || cleared.HasSecret {
		t.Fatalf("cleared %+v", cleared)
	}
	if _, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3x", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bkt", AccessKey: ptr("a"), SecretKey: ptr("b"), Options: map[string]string{"url": "x"}}); fieldOf(err) != "options" {
		t.Fatalf("options on a native kind: %v", err)
	}
	r2, err := s.CreateStorage(ctx, BackupStorageInput{Name: "r2", Kind: KindS3, Provider: "s3-r2", Endpoint: "https://acc.r2.cloudflarestorage.com", Bucket: "bkt", AccessKey: ptr("a"), SecretKey: ptr("b")})
	if err != nil || r2.Provider != "s3-r2" {
		t.Fatalf("r2 %+v %v", r2, err)
	}
	if r2, err = s.UpdateStorage(ctx, r2.ID, BackupStorageInput{Name: "r2b", Kind: KindS3, Endpoint: "https://acc.r2.cloudflarestorage.com", Bucket: "bkt"}); err != nil || r2.Provider != "s3-r2" {
		t.Fatalf("update without provider keeps it: %+v %v", r2, err)
	}
	if _, err := s.CreateStorage(ctx, BackupStorageInput{Name: "wrong", Kind: KindS3, Provider: "nextcloud", Endpoint: "https://x.example.com", Bucket: "bkt", AccessKey: ptr("a"), SecretKey: ptr("b")}); fieldOf(err) != "provider" {
		t.Fatalf("rclone provider on s3: %v", err)
	}
}

func mapsKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func TestRcloneRepoEnv(t *testing.T) {
	s := newTestService(t)
	st, err := s.CreateStorage(t.Context(), BackupStorageInput{
		Name: "mega", Kind: KindRclone, Provider: "mega", Path: "ingrest",
		Options: map[string]string{"user": "me@example.com"}, SecretOptions: map[string]string{"pass": "hunter2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.storageRow(t.Context(), st.ID)
	v, _ := s.open(r)
	rp, err := s.repoAt(v, "set1", "repo-pass")
	if err != nil {
		t.Fatal(err)
	}
	name := "IG" + strings.ToUpper(strings.ReplaceAll(st.ID, "-", ""))
	if rp.url != "rclone:"+strings.ToLower(name)+":ingrest/set1" || !rp.rclone || len(rp.args) != 0 {
		t.Fatalf("repo %+v", rp)
	}
	env := strings.Join(rp.env, "\n")
	for _, want := range []string{"RCLONE_CONFIG=/dev/null", "RCLONE_CONFIG_" + name + "_TYPE=mega", "RCLONE_CONFIG_" + name + "_USER=me@example.com", "RCLONE_CONFIG_" + name + "_PASS="} {
		if !strings.Contains(env, want) {
			t.Fatalf("env misses %s:\n%s", want, env)
		}
	}
	if strings.Contains(env, "hunter2") {
		t.Fatal("password not obscured")
	}
}

func TestRcloneResticFlow(t *testing.T) {
	rcloneBin, resticBin := os.Getenv("INGREST_TEST_RCLONE"), os.Getenv("INGREST_TEST_RESTIC")
	if rcloneBin == "" || resticBin == "" {
		t.Skip("set INGREST_TEST_RCLONE and INGREST_TEST_RESTIC")
	}
	s := newTestService(t)
	ctx := t.Context()
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.Symlink(resticBin, s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rcloneBin, s.deps.Tools.Path(Rclone)); err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	served := t.TempDir()
	srv := exec.CommandContext(ctx, rcloneBin, "serve", "webdav", served, "--addr", addr, "--user", "u", "--pass", "dav-secret")
	srv.Env = []string{"RCLONE_CONFIG=/dev/null"}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	waitListen(t, addr)
	in := BackupStorageInput{
		Name: "dav", Kind: KindRclone, Provider: "webdav", Path: "repos",
		Options: map[string]string{"url": "http://" + addr, "vendor": "other", "user": "u"}, SecretOptions: map[string]string{"pass": "wrong"},
	}
	if _, err := s.TestStorage(ctx, in); err == nil {
		t.Fatal("wrong password accepted")
	}
	in.SecretOptions["pass"] = "dav-secret"
	if _, err := s.TestStorage(ctx, in); err != nil {
		t.Fatal(err)
	}
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("over webdav"), 0o600)
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePath, Path: src}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	runSet := func(setID, kind string, restore *BackupRestoreInput) *BackupRun {
		t.Helper()
		id := uuid.Must(uuid.NewV7()).String()
		if err := s.deps.Store.Q.InsertBackupRun(ctx, db.InsertBackupRunParams{ID: id, SetID: setID, Kind: kind, Trigger: "manual", Status: "running", StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		l := &testLog{t: t}
		if err := s.Handle(ctx, l, RunParams{Run: id, Set: setID, Restore: restore}); err != nil {
			t.Fatalf("%s: %v\n%s", kind, err, strings.Join(l.lines, "\n"))
		}
		r, _ := s.deps.Store.Q.GetBackupRun(ctx, id)
		return runView(r)
	}
	run := func(kind string, restore *BackupRestoreInput) *BackupRun { return runSet(set.ID, kind, restore) }
	if b := run("backup", nil); b.Status != "succeeded" || b.Snapshot == "" {
		t.Fatalf("backup %+v", b)
	}
	if _, err := os.Stat(filepath.Join(served, "repos", set.ID, "config")); err != nil {
		t.Fatalf("repository not on the webdav server: %v", err)
	}
	snaps, err := s.Snapshots(ctx, set.ID, st.ID, time.Time{})
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots %+v %v", snaps, err)
	}
	target := filepath.Join(t.TempDir(), "out")
	rin := &BackupRestoreInput{Storage: st.ID, Snapshot: snaps[0].ShortID, Items: []string{"path:" + src}, Mode: "directory", Target: target}
	if err := s.PrepareRestore(ctx, set.ID, rin); err != nil {
		t.Fatal(err)
	}
	run("restore", rin)
	if b, err := os.ReadFile(filepath.Join(target, src, "a.txt")); err != nil || string(b) != "over webdav" {
		t.Fatalf("restored %q %v", b, err)
	}
	if got, err := s.CheckStorage(ctx, st.ID); err != nil || got.CheckError != "" || got.Quota != nil {
		t.Fatalf("check %+v %v", got, err)
	}

	encIn := in
	encIn.Name, encIn.Path, encIn.Encrypt = "dav-enc", "enc", new(true)
	enc, err := s.CreateStorage(ctx, encIn)
	if err != nil {
		t.Fatal(err)
	}
	if !enc.Encrypt || !enc.Features.Archive {
		t.Fatalf("encrypted storage %+v", enc)
	}
	plain, err := s.CreateSet(ctx, BackupSetInput{Name: "plain", Spec: BackupSetSpec{Format: FormatArchive, Sources: []BackupSource{{Kind: SourcePath, Path: src}}, Storages: []string{st.ID, enc.ID}, Keep: BackupKeep{Daily: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if b := runSet(plain.ID, "backup", nil); b.Status != "succeeded" || b.Snapshot == "" {
		t.Fatalf("archive backup %+v", b)
	}
	files := func(dir string) []string {
		var out []string
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				out = append(out, p)
			}
			return nil
		})
		return out
	}
	clear, sealed := files(filepath.Join(served, "repos", plain.ID)), files(filepath.Join(served, "enc", plain.ID))
	if len(clear) < 2 || len(sealed) != len(clear) {
		t.Fatalf("objects: clear %v sealed %v", clear, sealed)
	}
	for _, f := range sealed {
		if !strings.HasSuffix(f, ".bin") {
			t.Fatalf("crypt object %s", f)
		}
		raw, _ := os.ReadFile(f)
		if !bytes.HasPrefix(raw, []byte("RCLONE\x00\x00")) {
			t.Fatalf("%s is not rclone crypt: %q", f, raw[:min(len(raw), 16)])
		}
		if strings.HasSuffix(f, "manifest.json.bin") && bytes.Contains(raw, []byte(src)) {
			t.Fatal("manifest readable on the remote")
		}
	}
	for _, storage := range []string{st.ID, enc.ID} {
		snaps, err := s.Snapshots(ctx, plain.ID, storage, time.Time{})
		if err != nil || len(snaps) != 1 {
			t.Fatalf("archive snapshots on %s: %+v %v", storage, snaps, err)
		}
		target := filepath.Join(t.TempDir(), "out")
		rin := &BackupRestoreInput{Storage: storage, Snapshot: snaps[0].ShortID, Items: []string{"path:" + src}, Mode: "directory", Target: target}
		if err := s.PrepareRestore(ctx, plain.ID, rin); err != nil {
			t.Fatal(err)
		}
		runSet(plain.ID, "restore", rin)
		if b, err := os.ReadFile(filepath.Join(target, src, "a.txt")); err != nil || string(b) != "over webdav" {
			t.Fatalf("archive restore from %s: %q %v", storage, b, err)
		}
	}
	keys, _, err := s.KeysFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(keys, []byte("# type = crypt")) || !bytes.Contains(keys, []byte("# remote = "+rclone.RemoteName(enc.ID)+":enc")) {
		t.Fatalf("keys file lacks the crypt block:\n%s", keys)
	}
	if bytes.Contains(keys, []byte(rclone.RemoteName(st.ID)+"c]")) {
		t.Fatal("crypt block for an unencrypted storage")
	}

	access, _, err := s.StorageAccessFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(access, []byte("dav-secret")) {
		t.Fatal("plain password in the access file")
	}
	conf := filepath.Join(t.TempDir(), "access.conf")
	if err := os.WriteFile(conf, access, 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := func(name string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = []string{"RCLONE_CONFIG=" + conf, "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "RESTIC_PASSWORD=" + resticPassword(t, keys, set.ID)}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", filepath.Base(name), args, err, out)
		}
		return out
	}
	if out := fresh(resticBin, "-r", "rclone:"+rclone.RemoteName(st.ID)+":repos/"+set.ID, "-o", "rclone.program="+rcloneBin, "snapshots", "--json"); !bytes.Contains(out, []byte(src)) {
		t.Fatalf("restic over the exported remote: %s", out)
	}
	snaps, _ = s.Snapshots(ctx, plain.ID, enc.ID, time.Time{})
	got := t.TempDir()
	fresh(rcloneBin, "copy", rclone.RemoteName(enc.ID)+"c:"+plain.ID+"/"+snaps[0].ShortID, got)
	raw, err := os.ReadFile(filepath.Join(got, archiveManifest))
	if err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil || len(m.Items) == 0 {
		t.Fatalf("decrypted manifest %s: %v", raw, err)
	}
	for _, it := range m.Items {
		data, err := os.ReadFile(filepath.Join(got, it.File))
		if sum := sha256.Sum256(data); err != nil || hex.EncodeToString(sum[:]) != it.SHA256 {
			t.Fatalf("decrypted %s does not match the manifest: %v", it.File, err)
		}
	}
}

func TestRcloneWalStageFlow(t *testing.T) {
	rcloneBin := os.Getenv("INGREST_TEST_RCLONE")
	if rcloneBin == "" {
		t.Skip("set INGREST_TEST_RCLONE")
	}
	s := newTestService(t)
	ctx := t.Context()
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.Symlink(rcloneBin, s.deps.Tools.Path(Rclone)); err != nil {
		t.Fatal(err)
	}
	addr := freeAddr(t)
	served := t.TempDir()
	srv := exec.CommandContext(ctx, rcloneBin, "serve", "webdav", served, "--addr", addr)
	srv.Env = []string{"RCLONE_CONFIG=/dev/null"}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	waitListen(t, addr)
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "drive", Kind: KindRclone, Provider: "webdav", Path: "pg", Encrypt: new(true), Options: map[string]string{"url": "http://" + addr, "vendor": "other"}})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Features.Pitr {
		t.Fatalf("features %+v", st.Features)
	}
	wg, err := s.WalgStorage(ctx, st.ID, "pitr/inst1")
	if err != nil || wg.Stage == nil || wg.Stage.Bound || wg.Prefix != "WALG_FILE_PREFIX="+wg.Stage.Dir {
		t.Fatalf("walg storage %+v %v", wg, err)
	}
	log := &testLog{t: t}
	if err := wg.Stage.Pull(ctx, log); err != nil {
		t.Fatal(err)
	}
	putFile(t, wg.Stage.Dir, "wal_005/000000010000000000000001.lz4", "segment")
	putFile(t, wg.Stage.Dir, "basebackups_005/base_1"+walSentinel, "{}")
	s.now = func() time.Time { return time.Now().Add(2 * walSettle) }
	if err := s.PushWalStages(ctx, false); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(served, "pg", "pitr", "inst1")
	if got := treeOf(t, remote); got["wal_005/000000010000000000000001.lz4"] != "segment" || got[walMarker] == "" {
		t.Fatalf("remote after push: %v", slices.Sorted(maps.Keys(got)))
	}
	if _, err := os.Stat(wg.Stage.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging of an instance without PITR kept: %v", err)
	}
	again, err := s.WalgStorage(ctx, st.ID, "pitr/inst1")
	if err != nil || again.Stage.Bound {
		t.Fatalf("after cleanup %+v %v", again.Stage, err)
	}
	if err := again.Stage.Pull(ctx, log); err != nil {
		t.Fatal(err)
	}
	local := treeOf(t, again.Stage.Dir)
	if !maps.Equal(local, treeOf(t, remote)) {
		t.Fatalf("pulled %v", slices.Sorted(maps.Keys(local)))
	}
	if bytes.Contains([]byte(local["wal_005/000000010000000000000001.lz4"]), []byte("RCLONE")) {
		t.Fatal("WAL-G files went through rclone crypt")
	}
}

func resticPassword(t *testing.T, keys []byte, setID string) string {
	t.Helper()
	lines := strings.Split(string(keys), "\n")
	for i, l := range lines {
		if strings.Contains(l, setID) && strings.HasPrefix(l, "RESTIC_REPOSITORY=") && i+1 < len(lines) {
			return strings.Trim(strings.TrimPrefix(lines[i+1], "RESTIC_PASSWORD="), "'")
		}
	}
	t.Fatalf("no password for %s in the keys file", setID)
	return ""
}

func TestRcloneReasonInErrors(t *testing.T) {
	stderr := "rclone: 2026/11/13 20:45:51 CRITICAL: Failed to create file system for \"x:repos\": dial tcp 127.0.0.1:18099: connect: connection refused\nFatal: unable to open repository at rclone:x:repos: error talking HTTP to rclone: exit status 1\n"
	if got := (&ResticError{Code: 1, Stderr: stderr}).Error(); got != `rclone: Failed to create file system for "x:repos": dial tcp 127.0.0.1:18099: connect: connection refused` {
		t.Fatalf("error %q", got)
	}
	plain := "Fatal: wrong password or no key found\n"
	if got := (&ResticError{Code: 12, Stderr: plain}).Error(); got != "wrong password or no key found" {
		t.Fatalf("plain error %q", got)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func waitListen(t *testing.T, addr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		if err == nil {
			_ = c.Close()
			return
		}
		if ctx.Err() != nil {
			t.Fatal(fmt.Errorf("%s never listened: %w", addr, err))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestStorageAccessFile(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	if st := s.StorageAccessState(ctx); st.Needed || st.Stale {
		t.Fatalf("empty panel: %+v", st)
	}
	if _, err := s.CreateStorage(ctx, BackupStorageInput{Name: "here", Kind: KindLocal, Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if st := s.StorageAccessState(ctx); st.Needed || st.Stale {
		t.Fatalf("local storages need no export: %+v", st)
	}
	s3, err := s.CreateStorage(ctx, BackupStorageInput{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bkt/pfx", Region: "eu", AccessKey: new("AK"), SecretKey: new("s3-secret")})
	if err != nil {
		t.Fatal(err)
	}
	sftp, err := s.CreateStorage(ctx, BackupStorageInput{Name: "box", Kind: KindSFTP, Host: "box.example.com", Port: 23, User: "u1", Path: "bk"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStorage(ctx, BackupStorageInput{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com", Path: "r", User: "ru", Password: new("rest-secret")}); err != nil {
		t.Fatal(err)
	}
	dav, err := s.CreateStorage(ctx, BackupStorageInput{Name: "dav", Kind: KindRclone, Provider: "nextcloud", Path: "b", Options: map[string]string{"url": "https://c.example.com/dav", "user": "nu"}, SecretOptions: map[string]string{"pass": "dav-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	if st := s.StorageAccessState(ctx); !st.Needed || !st.Stale || st.ExportedAt != nil {
		t.Fatalf("before export: %+v", st)
	}
	data, complete, err := s.StorageAccessFile(ctx)
	if err != nil || !complete {
		t.Fatal(complete, err)
	}
	if err := s.MarkStorageAccessExported(ctx); err != nil {
		t.Fatal(err)
	}
	if st := s.StorageAccessState(ctx); st.Stale || st.ExportedAt == nil {
		t.Fatalf("after export: %+v", st)
	}
	for _, want := range []string{"[" + rclone.RemoteName(s3.ID) + "]", "secret_access_key = s3-secret", "[" + rclone.RemoteName(sftp.ID) + "]", "key_pem = -----BEGIN", "RESTIC_REST_PASSWORD='rest-secret'", "[" + rclone.RemoteName(dav.ID) + "c]", "vendor = nextcloud"} {
		if !bytes.Contains(data, []byte(want)) {
			t.Fatalf("access file lacks %q:\n%s", want, data)
		}
	}
	if bytes.Contains(data, []byte("dav-secret")) {
		t.Fatal("rclone password not obscured")
	}
	time.Sleep(1100 * time.Millisecond)
	name := "s3b"
	if _, err := s.UpdateStorage(ctx, s3.ID, BackupStorageInput{Name: name, Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bkt/pfx", Region: "eu"}); err != nil {
		t.Fatal(err)
	}
	if st := s.StorageAccessState(ctx); !st.Stale {
		t.Fatalf("edit after export: %+v", st)
	}

	bin := os.Getenv("INGREST_TEST_RCLONE")
	if bin == "" {
		return
	}
	conf := filepath.Join(t.TempDir(), "access.conf")
	_ = os.WriteFile(conf, data, 0o600)
	dump := exec.CommandContext(ctx, bin, "config", "dump")
	dump.Env = []string{"RCLONE_CONFIG=" + conf, "HOME=" + t.TempDir()}
	out, err := dump.Output()
	if err != nil {
		t.Fatal(err)
	}
	var remotes map[string]map[string]string
	if err := json.Unmarshal(out, &remotes); err != nil {
		t.Fatal(err)
	}
	if r := remotes[rclone.RemoteName(sftp.ID)]; r["type"] != "sftp" || r["port"] != "23" || !strings.HasPrefix(r["key_pem"], "-----BEGIN") {
		t.Fatalf("sftp remote %v", r)
	}
	lsd := exec.CommandContext(ctx, bin, "lsd", rclone.RemoteName(sftp.ID)+":", "--contimeout", "1s", "--retries", "1", "--low-level-retries", "1")
	lsd.Env = dump.Env
	if out, _ := lsd.CombinedOutput(); bytes.Contains(out, []byte("private key")) || !bytes.Contains(out, []byte("couldn't connect SSH")) {
		t.Fatalf("sftp key from the access file: %s", out)
	}
	if r := remotes[rclone.RemoteName(dav.ID)+"c"]; r["type"] != "crypt" || r["remote"] != rclone.RemoteName(dav.ID)+":b" {
		t.Fatalf("crypt remote %v", r)
	}
	reveal := exec.CommandContext(ctx, bin, "reveal", "--", remotes[rclone.RemoteName(dav.ID)]["pass"])
	reveal.Env = dump.Env
	if got, err := reveal.Output(); err != nil || strings.TrimSpace(string(got)) != "dav-secret" {
		t.Fatalf("revealed %q %v", got, err)
	}
}

func TestQuotaDroppedOnMove(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	in := BackupStorageInput{Name: "dav", Kind: KindRclone, Provider: "webdav", Path: "a", Options: map[string]string{"url": "https://dav.example.com"}}
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	free := int64(5 << 30)
	if err := s.updateStatus(ctx, st.ID, func(x *storageStatus) { x.Quota = &BackupStorageQuota{Free: &free, CheckedAt: time.Now()} }); err != nil {
		t.Fatal(err)
	}
	quota := func() *BackupStorageQuota {
		t.Helper()
		got, err := s.Storage(ctx, st.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Quota
	}
	if q := quota(); q == nil || *q.Free != free {
		t.Fatalf("stored quota %+v", q)
	}
	in.Name, in.Path = "dav2", "b"
	if _, err := s.UpdateStorage(ctx, st.ID, in); err != nil {
		t.Fatal(err)
	}
	if q := quota(); q == nil {
		t.Fatal("a path change dropped the quota of the same account")
	}
	in.Options = map[string]string{"url": "https://other.example.com"}
	if _, err := s.UpdateStorage(ctx, st.ID, in); err != nil {
		t.Fatal(err)
	}
	if q := quota(); q != nil {
		t.Fatalf("quota of the old server kept: %+v", q)
	}
}

func TestRcloneReasonDirect(t *testing.T) {
	stderr := "2026/11/13 20:45:51 NOTICE: x: retrying\n2026/11/13 20:45:52 CRITICAL: Failed to cat: directory not found\n"
	if got := rcloneReason(stderr); got != "Failed to cat: directory not found" {
		t.Fatalf("reason %q", got)
	}
	err := (&rcloneStore{}).fail(errors.New("exit status 3"), &tailBuffer{buf: *bytes.NewBufferString(stderr)})
	if err.Error() != "Failed to cat: directory not found" {
		t.Fatalf("error %q", err)
	}
}

func TestSameLocationOnlyLocationOptions(t *testing.T) {
	a := storageConfig{Provider: "gcs", Backend: "google cloud storage", Path: "b/p", Options: map[string]string{"location": "eu", "bucket_policy_only": "true"}}
	b := a
	b.Options = map[string]string{"location": "eu", "bucket_policy_only": "true", "storage_class": "NEARLINE"}
	if !sameLocation(a, b) {
		t.Fatal("a storage class change counted as a move")
	}
	b.Options = map[string]string{"location": "us", "bucket_policy_only": "true"}
	if sameLocation(a, b) {
		t.Fatal("a location change did not count as a move")
	}
	b = a
	b.Path = "b/other"
	if sameLocation(a, b) {
		t.Fatal("a path change did not count as a move")
	}
	b = a
	b.Provider = "other"
	if sameLocation(a, b) {
		t.Fatal("a provider change did not count as a move")
	}
}

func TestStorageStatusUpdatesKeepEachOther(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "drive", Kind: KindRclone, Provider: "webdav", Path: "pg", Options: map[string]string{"url": "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	status := func() storageStatus {
		t.Helper()
		r, err := s.storageRow(ctx, st.ID)
		if err != nil {
			t.Fatal(err)
		}
		return parseStatus(r)
	}
	free := int64(1 << 30)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			_ = s.updateStatus(ctx, st.ID, func(x *storageStatus) { x.Quota = &BackupStorageQuota{Free: &free, CheckedAt: time.Now()} })
		}
	}()
	for range 50 {
		s.saveStageStates(ctx, st.ID, map[string]WalStageState{"pitr/a": {Pending: 1}})
	}
	<-done
	got := status()
	if got.Quota == nil || got.Stages["pitr/a"].Pending != 1 {
		t.Fatalf("status %+v", got)
	}
	s.saveStageStates(ctx, st.ID, nil)
	if got := status(); got.Quota == nil || got.Stages != nil {
		t.Fatalf("after stages cleared %+v", got)
	}
}

type keysPG struct {
	*fakePG
	keys []postgres.PitrKey
	err  error
}

func (k *keysPG) PitrKeys(context.Context) ([]postgres.PitrKey, error) { return k.keys, k.err }

func TestPushKeepsStagesWhileKeysUnknown(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.WriteFile(s.deps.Tools.Path(Rclone), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "drive", Kind: KindRclone, Provider: "webdav", Path: "pg", Options: map[string]string{"url": "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	dir := s.walStageDir(st.ID, "pitr/inst")
	pg := &keysPG{fakePG: &fakePG{}, err: errors.New("sealed key unreadable")}
	s.deps.PG = pg
	for _, step := range []struct {
		name string
		keys []postgres.PitrKey
		err  error
		kept bool
	}{
		{"keys fail", nil, pg.err, true},
		{"instance live", []postgres.PitrKey{{StorageID: st.ID, Sub: "pitr/inst"}}, nil, true},
		{"requested elsewhere", []postgres.PitrKey{{StorageID: "other", Requested: st.ID, Sub: "pitr/inst"}}, nil, true},
		{"keys fail again", nil, pg.err, true},
		{"instance gone", nil, nil, false},
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		pg.keys, pg.err = step.keys, step.err
		err := s.PushWalStages(ctx, false)
		if (step.err != nil) != (err != nil) {
			t.Fatalf("%s: push error %v", step.name, err)
		}
		_, serr := os.Stat(dir)
		if kept := serr == nil; kept != step.kept {
			t.Fatalf("%s: staging kept %v, want %v", step.name, kept, step.kept)
		}
		r, err := s.storageRow(ctx, st.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, pushed := parseStatus(r).Stages["pitr/inst"]; pushed != step.kept {
			t.Fatalf("%s: stage state saved %v, want %v", step.name, pushed, step.kept)
		}
	}
}

func TestPushStateWhenStoreFails(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	_ = os.MkdirAll(s.deps.Tools.Dir, 0o700)
	if err := os.WriteFile(s.deps.Tools.Path(Rclone), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "drive", Kind: KindRclone, Provider: "webdav", Path: "pg", Options: map[string]string{"url": "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.PG = &keysPG{fakePG: &fakePG{}, keys: []postgres.PitrKey{{StorageID: st.ID, Sub: "pitr/inst"}}}
	ws := s.walStageAt(storageView{id: st.ID}, "pitr/inst")
	putFile(t, ws.dir, "wal_005/a.lz4", "pushed")
	putFile(t, ws.dir, "wal_005/b.lz4", "new")
	if err := ws.saveLedger(map[string]int64{"wal_005/a.lz4": 6}); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if err := s.updateStatus(ctx, st.ID, func(x *storageStatus) {
		x.Stages = map[string]WalStageState{"pitr/inst": {PushedAt: &before}}
	}); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(s.backupsDir("tmp"))
	if err := os.WriteFile(s.backupsDir("tmp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PushWalStages(ctx, false); err == nil || !strings.Contains(err.Error(), "drive pitr/inst") {
		t.Fatalf("push error %v", err)
	}
	r, err := s.storageRow(ctx, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := parseStatus(r).Stages["pitr/inst"]
	if got.Error == "" || got.Pending != 1 || got.Size != int64(len("pushednew")) || got.PushedAt == nil || !got.PushedAt.Equal(before) {
		t.Fatalf("stage state %+v", got)
	}
	if _, err := os.Stat(ws.dir); err != nil {
		t.Fatalf("staging removed while the store failed: %v", err)
	}
}

var rcloneBackendsOut = map[string]string{
	"s3":                  "native S3 kind",
	"sftp":                "native SFTP kind",
	"b2":                  "the S3 preset covers B2",
	"local":               "native local kind",
	"crypt":               "used internally for archive encryption",
	"alias":               "wrapper of another remote",
	"archive":             "wrapper of another remote",
	"cache":               "wrapper of another remote",
	"chunker":             "wrapper of another remote",
	"combine":             "wrapper of another remote",
	"compress":            "wrapper of another remote",
	"hasher":              "wrapper of another remote",
	"union":               "wrapper of another remote",
	"memory":              "in-memory test backend",
	"tardigrade":          "old name of storj",
	"iclouddrive":         "needs a new 2FA sign-in every 30 days and does not work with Advanced Data Protection",
	"sharefile":           "redirect through rclone's own page, endpoint only from the callback, enterprise only",
	"sugarsync":           "legacy service that needs developer keys",
	"oracleobjectstorage": "needs OCI config and key files; its S3 compatibility API works through S3-compatible",
	"fichier":             "file host",
	"gofile":              "file host",
	"pixeldrain":          "file host",
	"ulozto":              "file host",
	"linkbox":             "file host",
	"dosya":               "file host",
	"filelu":              "file host",
	"premiumizeme":        "download service",
	"putio":               "download service",
	"cloudinary":          "media platform",
	"imagekit":            "media platform",
	"shade":               "media asset platform",
	"internetarchive":     "public archive",
	"doi":                 "read only",
	"http":                "read only",
	"google photos":       "photos only",
	"drime":               "not evaluated",
}

func TestRcloneBackendDecisions(t *testing.T) {
	raw, err := os.ReadFile("rclone/backends.txt")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, p := range providers {
		if p.backend != "" {
			used[p.backend] = true
		}
	}
	for name := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		reason, out := rcloneBackendsOut[name]
		switch {
		case used[name] && out:
			t.Errorf("%s is in the catalog and also listed as out", name)
		case !used[name] && !out:
			t.Errorf("rclone backend %s has no decision: add a provider or a reason", name)
		case out && reason == "":
			t.Errorf("%s: empty reason", name)
		}
		if used[name] {
			if _, ok := rclone.BackendOf(name); !ok {
				t.Errorf("%s is used but missing from providers.json", name)
			}
		}
	}
}
