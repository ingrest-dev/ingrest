package app

import (
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestAlertNodesKeepsUncheckedNodesUnknown(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := t.Context()
	if err := a.Store.Q.InsertNode(ctx, db.InsertNodeParams{ID: "01a16e00-0000-7000-8000-0000000000e1", Name: "edge", Address: "192.0.2.10", Fingerprint: strings.Repeat("cd", 32), CreatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := a.Controller.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := a.alertNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "edge" || got[0].Online || !got[0].Unknown {
		t.Fatalf("targets %+v: the local node is no target and a never checked node is unknown", got)
	}
}
