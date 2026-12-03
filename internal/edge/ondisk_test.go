package edge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/drift"
)

func TestDiskEditsAreReportedAndReplaced(t *testing.T) {
	r := newApplyRig(t)
	board := drift.New()
	r.m.SetDrift(board)
	ctx := t.Context()
	dir := filepath.Join(r.m.paths.Conf, currentLink)
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() []string {
		t.Helper()
		r.m.checkFiles(ctx)
		got := board.List()
		if len(got) == 0 {
			return nil
		}
		if len(got) != 1 || got[0].Code != "edge_files" {
			t.Fatalf("%+v", got)
		}
		return strings.Split(got[0].Args[0], ", ")
	}

	for _, name := range []string{ConfFile, "http.d/a.conf"} {
		if !strings.HasPrefix(read(name), DiskHeader) {
			t.Fatalf("%s has no header:\n%s", name, read(name))
		}
	}
	if strings.Contains(read(ConfFile), versionToken) {
		t.Fatal("token left on disk")
	}
	if got := files(); got != nil {
		t.Fatalf("fresh version drifts: %v", got)
	}

	write("http.d/a.conf", read("http.d/a.conf")+"# hand\n")
	write("http.d/z.conf", "server {\n}\n")
	if got := files(); strings.Join(got, " ") != "http.d/a.conf http.d/z.conf" {
		t.Fatalf("changed files: %v", got)
	}

	before := r.m.CurrentVersion()
	res, err := r.m.Apply(ctx, bundleOf("server {\n}\n"), Meta{Actor: "test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.ID == before || !res.Changed {
		t.Fatalf("same bundle kept the edited version: %+v", res)
	}
	if strings.Contains(read("http.d/a.conf"), "# hand") {
		t.Fatal("hand edit survived the apply")
	}
	if _, err := os.Stat(filepath.Join(dir, "http.d/z.conf")); !os.IsNotExist(err) {
		t.Fatalf("extra file survived: %v", err)
	}
	if got := files(); got != nil {
		t.Fatalf("drift after apply: %v", got)
	}

	write("http.d/a.conf", strings.TrimPrefix(read("http.d/a.conf"), DiskHeader))
	if got := files(); got != nil {
		t.Fatalf("a version written before the header drifts: %v", got)
	}
	res, err = r.m.Apply(ctx, bundleOf("server {\n}\n"), Meta{Actor: "test"}, nil)
	if err != nil || res.Changed {
		t.Fatalf("an intact version was rebuilt: %v %+v", err, res)
	}
}
