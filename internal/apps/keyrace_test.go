package apps

import (
	"fmt"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/racetest"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func TestDeployKeyNeverSharedUnderRace(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	other, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	base, err := svc.Create(ctx, AppInput{Name: "base", Spec: validSpec(), KeyID: other})
	if err != nil {
		t.Fatal(err)
	}
	for round := range 30 {
		keyID, _, err := svc.CreateKey(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cur, err := svc.Get(ctx, base.ID)
		if err != nil {
			t.Fatal(err)
		}
		create := func(name string) func() {
			return func() { _, _ = svc.Create(ctx, AppInput{Name: name, Spec: validSpec(), KeyID: keyID}) }
		}
		racetest.Together(
			create(fmt.Sprintf("a%d", round)),
			create(fmt.Sprintf("b%d", round)),
			func() { _, _ = svc.Update(ctx, base.ID, AppInput{Spec: cur.Spec, KeyID: keyID}) },
		)
		rows, err := svc.deps.Store.Q.ListApps(ctx, store.LocalNode)
		if err != nil {
			t.Fatal(err)
		}
		owners := map[string][]string{}
		for _, r := range rows {
			if r.KeyID.Valid {
				owners[r.KeyID.String] = append(owners[r.KeyID.String], r.Name)
			}
		}
		for k, names := range owners {
			if len(names) > 1 {
				t.Fatalf("round %d: deploy key %s is shared by %v", round, k, names)
			}
		}
	}
}
