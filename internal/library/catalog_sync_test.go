package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestParallelCatalogSyncsLeaveNoClones(t *testing.T) {
	e := newEnv(t)
	src := t.TempDir()
	repo, err := git.PlainInit(src, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "README"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if _, err := wt.Add("README"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("init", &git.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.invalid", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := e.svc.deps.Store.Q.InsertLibraryCatalog(ctx, db.InsertLibraryCatalogParams{ID: "c1", NodeID: store.LocalNode, Name: "c", Url: src, PublicKey: pub.String(), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if c, err := e.svc.SyncCatalog(ctx, "c1"); err != nil || c.Error == "" {
				t.Errorf("sync of a catalog without index.json: %+v %v", c, err)
			}
		})
	}
	wg.Wait()
	entries, _ := os.ReadDir(e.svc.deps.Data)
	for _, d := range entries {
		if strings.HasPrefix(d.Name(), "catalog-") {
			t.Fatalf("clone left behind: %s", d.Name())
		}
	}
}

func TestCatalogEditsDuringASyncWin(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.svc.CreateCatalog(ctx, LibraryCatalogInput{Name: "c", URL: "https://git.example.com/a.git", PublicKey: pub.String()})
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(strings.ReplaceAll(localApp, "%s", "1.0"))
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	var during func()
	var fetchErr error
	e.svc.fetch = func(context.Context, db.LibraryCatalog) (string, []fetched, error) {
		if during != nil {
			during()
			during = nil
		}
		if fetchErr != nil {
			return "", nil, fetchErr
		}
		return "abc", []fetched{{m: m, raw: raw}}, nil
	}
	state := func(step string, apps int, synced bool, syncErr string) {
		t.Helper()
		rows, err := e.svc.deps.Store.Q.ListLibraryApps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != apps {
			t.Fatalf("%s: %d apps, want %d", step, len(rows), apps)
		}
		r, err := e.svc.deps.Store.Q.GetLibraryCatalog(ctx, c.ID)
		if apps == 0 && !synced && errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err != nil || r.SyncedAt.Valid != synced || r.Error != syncErr {
			t.Fatalf("%s: catalog %+v %v", step, r, err)
		}
	}
	moved := LibraryCatalogInput{Name: "c", URL: "https://git.example.com/b.git", PublicKey: pub.String()}

	if _, err := e.svc.SyncCatalog(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	state("synced", 1, true, "")

	during = func() {
		if _, err := e.svc.UpdateCatalog(ctx, c.ID, moved); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.svc.SyncCatalog(ctx, c.ID); !errors.Is(err, ErrChanged) {
		t.Fatalf("moved during a sync: %v", err)
	}
	state("moved during a sync", 0, false, "")

	fetchErr = errors.New("unreachable")
	during = func() {
		moved.URL = "https://git.example.com/c.git"
		if _, err := e.svc.UpdateCatalog(ctx, c.ID, moved); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.svc.SyncCatalog(ctx, c.ID); !errors.Is(err, ErrChanged) {
		t.Fatalf("moved during a failed sync: %v", err)
	}
	state("moved during a failed sync", 0, false, "")
	fetchErr = nil

	if _, err := e.svc.SyncCatalog(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	state("synced the new source", 1, true, "")

	during = func() {
		if _, err := e.svc.DeleteCatalog(ctx, c.ID); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.svc.SyncCatalog(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sync of a catalog deleted meanwhile: %v", err)
	}
	state("deleted during a sync", 0, false, "")
}

func TestCatalogEditSequenceKeepsAppsOnlyForTheSameSource(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	in := LibraryCatalogInput{Name: "c", URL: "https://git.example.com/a.git", PublicKey: pub.String()}
	c, err := e.svc.CreateCatalog(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(strings.ReplaceAll(localApp, "%s", "1.0"))
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.fetch = func(context.Context, db.LibraryCatalog) (string, []fetched, error) {
		return "abc", []fetched{{m: m, raw: raw}}, nil
	}
	steps := []struct {
		name string
		edit func(*LibraryCatalogInput)
		sync bool
		apps int
	}{
		{"synced", nil, true, 1},
		{"renamed", func(i *LibraryCatalogInput) { i.Name = "renamed" }, false, 1},
		{"same source again", func(*LibraryCatalogInput) {}, false, 1},
		{"branch changed", func(i *LibraryCatalogInput) { i.Branch = "next" }, false, 0},
		{"synced again", nil, true, 1},
		{"key changed", func(i *LibraryCatalogInput) { i.PublicKey = other.String() }, false, 0},
		{"synced with the new key", nil, true, 1},
		{"url changed", func(i *LibraryCatalogInput) { i.URL = "https://git.example.com/b.git" }, false, 0},
	}
	for _, st := range steps {
		if st.edit != nil {
			st.edit(&in)
			if _, err := e.svc.UpdateCatalog(ctx, c.ID, in); err != nil {
				t.Fatalf("%s: %v", st.name, err)
			}
		}
		if st.sync {
			if _, err := e.svc.SyncCatalog(ctx, c.ID); err != nil {
				t.Fatalf("%s: %v", st.name, err)
			}
		}
		rows, err := e.svc.deps.Store.Q.ListLibraryApps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.svc.deps.Store.Q.GetLibraryCatalog(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != st.apps || r.SyncedAt.Valid != (st.apps > 0) || r.Name != in.Name || r.Url != in.URL || r.Branch != in.Branch {
			t.Fatalf("%s: %d apps, catalog %+v", st.name, len(rows), r)
		}
	}
}

func TestCatalogURLTakenOnUpdate(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	pub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateCatalog(ctx, LibraryCatalogInput{Name: "a", URL: "https://git.example.com/a.git", PublicKey: pub.String()}); err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.CreateCatalog(ctx, LibraryCatalogInput{Name: "b", URL: "https://git.example.com/b.git", PublicKey: pub.String()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.UpdateCatalog(ctx, b.ID, LibraryCatalogInput{Name: "b", URL: "https://git.example.com/a.git", PublicKey: pub.String()})
	var fe *fielderr.Error
	if !errors.As(err, &fe) || fe.Field != "url" {
		t.Fatalf("a URL another catalog uses: %v", err)
	}
}
