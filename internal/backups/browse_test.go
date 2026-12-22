package backups

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/containers"
)

func browseNames(l *BackupFileList) []string {
	out := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		n := e.Name
		if e.Type == "dir" {
			n += "/"
		}
		out = append(out, n)
	}
	return out
}

func checkBrowse(t *testing.T, s *Service, set, st, snap, pathKey, volKey string) {
	t.Helper()
	ls := func(key, sub string) (*BackupFileList, error) {
		return s.Files(t.Context(), set, st, snap, key, sub, time.Time{})
	}
	for _, c := range []struct {
		key, sub string
		want     []string
	}{
		{pathKey, "", []string{"sub/", "a.txt", "link"}},
		{pathKey, "sub", []string{"deep/", "b.txt"}},
		{pathKey, "sub/deep", []string{"c.txt"}},
		{volKey, "", []string{"db/", "top"}},
		{volKey, "db", []string{"file"}},
	} {
		l, err := ls(c.key, c.sub)
		if err != nil || !slices.Equal(browseNames(l), c.want) || l.Truncated || l.Skipped != 0 {
			t.Fatalf("%s %q: %v %v, want %v", c.key, c.sub, l, err, c.want)
		}
	}
	l, _ := ls(pathKey, "")
	for _, e := range l.Entries {
		want := map[string]string{"sub": "dir", "a.txt": "file", "link": "symlink"}[e.Name]
		if e.Type != want || e.Name == "a.txt" && e.Size != 3 || e.Mtime.IsZero() && e.Type != "dir" {
			t.Fatalf("entry %+v", e)
		}
	}
	for _, c := range []struct {
		key, sub, want string
	}{
		{pathKey, "a.txt", "not a folder"},
		{pathKey, "missing", "not in the snapshot"},
		{pathKey, "../etc", "relative path"},
		{pathKey, "/etc", "relative path"},
		{pathKey, "sub/", "relative path"},
		{pathKey, "sub/./deep", "relative path"},
		{"pg:i1/app", "", "only folders and volumes"},
		{"path:/nope", "", "no such item"},
	} {
		if _, err := ls(c.key, c.sub); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s %q: %v, want %q", c.key, c.sub, err, c.want)
		}
	}
}

func TestBrowseArchiveFiles(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a.txt": "one", "sub/b.txt": "two", "sub/deep/c.txt": "three"})
	if err := os.Symlink("a.txt", r.src+"/link"); err != nil {
		t.Fatal(err)
	}
	put(t, r.vol, map[string]string{"db/file": "v1", "top": "t"})
	snap := r.backup("backup")
	checkBrowse(t, r.s, r.set, r.st, snap, "path:"+r.src, "volume:docker/data")
}

func TestBrowseResticFiles(t *testing.T) {
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		t.Skip("set INGREST_TEST_RESTIC to a restic 0.19 binary")
	}
	src, vol := t.TempDir(), t.TempDir()
	put(t, src, map[string]string{"a.txt": "one", "sub/b.txt": "two", "sub/deep/c.txt": "three"})
	if err := os.Symlink("a.txt", src+"/link"); err != nil {
		t.Fatal(err)
	}
	put(t, vol, map[string]string{"db/file": "v1", "top": "t"})
	r := newResticRig(t, []BackupSource{{Kind: SourcePath, Path: src}, {Kind: SourceVolume, Runtime: "docker", Volume: "data"}, {Kind: SourcePG, Instance: "i1", Database: "app"}}, BackupKeep{Daily: 1})
	if err := os.Remove(r.s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, r.s.deps.Tools.Path(Restic)); err != nil {
		t.Fatal(err)
	}
	r.s.deps.Containers = &fakeVolumes{root: t.TempDir(), vols: []containers.VolumeItem{{Name: "data", Runtime: "docker", Mountpoint: vol}}}
	r.s.deps.PG = &fakePG{}
	run, err := r.run("backup", nil)
	if err != nil || run.Status != "succeeded" {
		t.Fatalf("backup %+v %v", run, err)
	}
	checkBrowse(t, r.s, r.set, r.st, run.Snapshot, "path:"+src, "volume:docker/data")
}

func TestListTarLimits(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	write := func(name string, typ byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: typ, Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
	}
	write("srv/a/", tar.TypeDir)
	write("srv/a/implied/deep/x", tar.TypeReg)
	write("srv/a/b\xffad", tar.TypeReg)
	write("srv/ab/other", tar.TypeReg)
	for i := range browseLimit + 5 {
		write(fmt.Sprintf("srv/a/f%05d", i), tar.TypeReg)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := listTar(bytes.NewReader(buf.Bytes()), "srv/a")
	if err != nil {
		t.Fatal(err)
	}
	if !l.Truncated || len(l.Entries) != browseLimit || l.Skipped != 1 || l.Entries[0].Name != "implied" || l.Entries[0].Type != "dir" {
		t.Fatalf("truncated %v, %d entries, skipped %d, first %+v", l.Truncated, len(l.Entries), l.Skipped, l.Entries[0])
	}
	if slices.ContainsFunc(l.Entries, func(e BackupFileEntry) bool { return e.Name == "other" || e.Name == "ab" }) {
		t.Fatal("a sibling with the same prefix was listed")
	}
}
