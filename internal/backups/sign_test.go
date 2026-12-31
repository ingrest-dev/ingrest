package backups

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/secrets"
)

func (r *archiveRig) editManifest(snap string, edit func(m map[string]any)) {
	r.Helper()
	path := filepath.Join(r.repo, snap, archiveManifest)
	raw, err := os.ReadFile(path)
	if err != nil {
		r.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		r.Fatal(err)
	}
	edit(m)
	if raw, err = json.Marshal(m); err != nil {
		r.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		r.Fatal(err)
	}
}

func (r *archiveRig) tryRestore(in BackupRestoreInput) *BackupRun {
	r.Helper()
	in.Storage = r.st
	if err := r.s.PrepareRestore(r.Context(), r.set, &in); err != nil {
		r.Fatal(err)
	}
	run, _ := r.run("restore", &in)
	return run
}

func TestArchiveManifestIsSigned(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a": "1"})
	snap := r.backup("backup")
	key := "path:" + r.src
	in := BackupRestoreInput{Snapshot: snap, Items: []string{key}, Mode: "original"}

	items, unsigned, err := r.s.Contents(t.Context(), r.set, r.st, snap, time.Time{})
	if err != nil || unsigned || slices.ContainsFunc(items, func(it BackupItem) bool { return it.Outside }) {
		t.Fatalf("own snapshot: %+v unsigned %v, %v", items, unsigned, err)
	}
	r.restore("signed", in)

	r.editManifest(snap, func(m map[string]any) { m["set"] = "other" })
	if _, _, err := r.s.Contents(t.Context(), r.set, r.st, snap, time.Time{}); !errors.Is(err, ErrDamaged) {
		t.Fatalf("changed manifest: %v", err)
	}
	put(t, r.src, map[string]string{"a": "live"})
	in.AcceptUnsigned = true
	if run := r.tryRestore(in); run.Status != "failed" || tree(t, r.src)["a"] != "live" {
		t.Fatalf("restored a changed manifest: %+v", run)
	}

	r.editManifest(snap, func(m map[string]any) { delete(m, "signature"); m["set"] = "archive" })
	in.AcceptUnsigned = false
	run := r.tryRestore(in)
	if run.Status != "failed" || !strings.Contains(run.Error, "accept_unsigned") || tree(t, r.src)["a"] != "live" {
		t.Fatalf("restored an unsigned manifest without a confirmation: %+v", run)
	}
	in.Storage = r.st
	plan, err := r.s.PlanRestore(t.Context(), r.set, in)
	if err != nil || !plan.Unsigned || len(plan.Blockers) != 1 {
		t.Fatalf("plan of an unsigned manifest: %+v %v", plan, err)
	}
	in.AcceptUnsigned = true
	r.restore("accepted", in)
	if got := tree(t, r.src)["a"]; got != "1" {
		t.Fatalf("accepted restore wrote %q", got)
	}
}

func TestArchiveItemsAreNamedByTheirKeys(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a": "1"})
	snap := r.backup("backup")
	r.editManifest(snap, func(m map[string]any) {
		delete(m, "signature")
		for _, v := range m["items"].([]any) {
			v.(map[string]any)["label"] = "shop"
		}
		m["items"] = append(m["items"].([]any), map[string]any{"key": "path:/srv/other", "kind": "path", "label": r.src, "paths": []string{"/srv/other"}, "file": "paths/srv_other.tar.zst"})
	})
	items, unsigned, err := r.s.Contents(t.Context(), r.set, r.st, snap, time.Time{})
	if err != nil || !unsigned {
		t.Fatalf("contents: unsigned %v, %v", unsigned, err)
	}
	for _, it := range items {
		if it.Label == "shop" || it.Kind == SourcePath && it.Label != it.Paths[0] {
			t.Fatalf("item %s is shown as %q", it.Key, it.Label)
		}
		if it.Outside != (it.Key == "path:/srv/other") {
			t.Fatalf("item %s: outside %v", it.Key, it.Outside)
		}
	}
	plan, err := r.s.PlanRestore(t.Context(), r.set, BackupRestoreInput{Storage: r.st, Snapshot: snap, Items: []string{"path:/srv/other"}, Mode: "original", AcceptUnsigned: true})
	if err != nil || len(plan.Items) != 1 || !slices.ContainsFunc(plan.Items[0].Notes, func(n string) bool { return strings.Contains(n, "not a source") }) {
		t.Fatalf("plan: %+v %v", plan, err)
	}
}

func TestSignedArchiveRefusesOtherContent(t *testing.T) {
	r := newArchiveRig(t, BackupKeep{Daily: 5})
	put(t, r.src, map[string]string{"a": "old"})
	first := r.backup("first")
	r.clock = r.clock.Add(24 * time.Hour)
	put(t, r.src, map[string]string{"a": "new"})
	second := r.backup("second")
	key := "path:" + r.src
	var file string
	items, _, err := r.s.Contents(t.Context(), r.set, r.st, second, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Key == key {
			file = it.File
		}
	}
	good, err := os.ReadFile(filepath.Join(r.repo, second, file))
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join(r.repo, first, file))
	if err != nil {
		t.Fatal(err)
	}
	put(t, r.src, map[string]string{"a": "live"})
	in := BackupRestoreInput{Snapshot: second, Items: []string{key}, Mode: "original", AcceptUnsigned: true}
	for name, body := range map[string][]byte{"another file": old, "shorter": good[:len(good)-1]} {
		if err := os.WriteFile(filepath.Join(r.repo, second, file), body, 0o600); err != nil {
			t.Fatal(err)
		}
		if run := r.tryRestore(in); run.Status != "failed" || tree(t, r.src)["a"] != "live" {
			t.Fatalf("%s: %+v, live %v", name, run, tree(t, r.src))
		}
	}
	if err := os.WriteFile(filepath.Join(r.repo, second, file), good, 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err := os.ReadFile(filepath.Join(r.repo, first, archiveManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.repo, second, archiveManifest), moved, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.s.Contents(t.Context(), r.set, r.st, second, time.Time{}); !errors.Is(err, ErrDamaged) {
		t.Fatalf("the manifest of another snapshot: %v", err)
	}
}

func TestDigestReaderAcrossChunks(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), (digestChunk+digestChunk/2)/16)
	var sums chunkSums
	for part := range slices.Chunk(data, 100_003) {
		if _, err := sums.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	it := BackupItem{Key: "path:/a", Kind: SourcePath, Label: "/a", Paths: []string{"/a"}, File: "paths/a.tar.zst", Size: int64(len(data))}
	box, err := secrets.New(bytes.Repeat([]byte{7}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	other, err := secrets.New(bytes.Repeat([]byte{8}, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := newManifestKey(box).seal(manifest{Set: "a & <b>", Items: []BackupItem{it}, Digests: &manifestDigests{Chunk: digestChunk, Files: map[string]string{it.File: sums.encoded()}}})
	if err != nil {
		t.Fatal(err)
	}
	if m, err := parseManifest(raw, newManifestKey(other)); err != nil || !m.unsigned || m.Items[0].sums != nil {
		t.Fatalf("a manifest of another server: %+v %v", m, err)
	}
	m, err := parseManifest(raw, newManifestKey(box))
	if err != nil || m.unsigned || len(m.Items[0].sums) != 64 {
		t.Fatalf("own manifest: %+v %v", m, err)
	}
	st := localStore{root: t.TempDir()}
	for _, c := range []struct {
		name string
		edit func([]byte) []byte
		ok   bool
	}{
		{"same", func(b []byte) []byte { return b }, true},
		{"last chunk changed", func(b []byte) []byte { b[len(b)-1]++; return b }, false},
		{"last chunk gone", func(b []byte) []byte { return b[:digestChunk] }, false},
	} {
		if err := st.Put(t.Context(), "s/x/"+it.File, bytes.NewReader(c.edit(slices.Clone(data)))); err != nil {
			t.Fatal(err)
		}
		rc, err := openObject(t.Context(), st, "s", "x", m.Items[0])
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		_, err = got.ReadFrom(rc)
		_ = rc.Close()
		if (err == nil) != c.ok || !bytes.HasPrefix(data, got.Bytes()) || c.ok && got.Len() != len(data) {
			t.Fatalf("%s: read %d bytes, %v", c.name, got.Len(), err)
		}
	}
}
