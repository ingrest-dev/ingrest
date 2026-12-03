package app

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestLibraryPooledLink(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := t.Context()
	const pg = "01900000-0000-7000-8000-0000000000aa"
	const id = "01900000-0000-7000-8000-0000000000ab"
	now := store.Now()
	if err := a.Store.Q.InsertLibraryInstall(ctx, db.InsertLibraryInstallParams{
		ID: id, NodeID: store.LocalNode, Name: "wiki", CatalogID: "builtin", Slug: "wikijs", Version: "1", Manifest: "x",
		Params: []byte("x"), Port: 30000, Runtime: "docker", PgInstance: pg, PgPooled: 1, Status: "installing", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	pooled := func(instance string) []string {
		t.Helper()
		links, err := a.PG.Links(ctx, instance)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range links {
			if l.Pooled {
				out = append(out, l.Name)
			}
		}
		return out
	}
	if got := pooled(pg); len(got) != 0 {
		t.Fatalf("before the database exists: %v", got)
	}
	set := func(database string, pooled int64) {
		t.Helper()
		if err := a.Store.Q.SetLibraryInstallResources(ctx, db.SetLibraryInstallResourcesParams{PgDatabase: database, UpdatedAt: store.Now(), ID: id}); err != nil {
			t.Fatal(err)
		}
		if err := a.Store.Q.SetLibraryInstallPooled(ctx, db.SetLibraryInstallPooledParams{PgPooled: pooled, UpdatedAt: store.Now(), ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	set("wiki", 1)
	if got := pooled(pg); len(got) != 1 || got[0] != "wiki" {
		t.Fatalf("pooled library app: %v", got)
	}
	set("wiki", 0)
	if got := pooled(pg); len(got) != 0 {
		t.Fatalf("direct library app: %v", got)
	}
	set("wiki", 1)
	if got := pooled("01900000-0000-7000-8000-0000000000ac"); len(got) != 0 {
		t.Fatalf("other instance: %v", got)
	}
}
