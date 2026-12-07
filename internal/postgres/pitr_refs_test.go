package postgres

import (
	"context"
	"testing"
)

func TestSetPitrHoldsStorageRefsUntilSaved(t *testing.T) {
	r := newSwapRig(t, 17)
	ctx := t.Context()
	held, holds := false, 0
	checked := map[bool]int{}
	r.svc.deps.HoldRefs = func() func() {
		held = true
		holds++
		return func() {
			if _, err := r.svc.pitrRow(ctx, "pg1"); err != nil {
				t.Errorf("storage refs released before the settings were saved: %v", err)
			}
			held = false
		}
	}
	r.svc.deps.Storage = func(context.Context, string, string) (*WalgStorage, error) {
		if len(checked) == 0 {
			checked[held]++
		}
		return &WalgStorage{Name: "s"}, nil
	}
	if _, err := r.svc.SetPitr(ctx, "pg1", PgPitrInput{Enabled: true, Storage: "st", Schedule: "@daily", KeepFull: 1}); err != nil {
		t.Fatal(err)
	}
	if holds != 1 || held || checked[true] != 1 {
		t.Fatalf("holds %d, still held %v, storage check under the hold %v", holds, held, checked)
	}
}
