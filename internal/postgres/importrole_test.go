package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCreateNowForgetsAFailedInstance(t *testing.T) {
	r := newSwapRig(t, 18)
	ctx := t.Context()
	count := func() int {
		t.Helper()
		rows, err := r.st.Q.ListPgInstances(ctx, "local")
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	before := count()
	held := ""
	hold := func(_ context.Context, key string) (func(), error) {
		held = key
		return func() { held = "" }, nil
	}
	busy := func(context.Context, string) (func(), error) { return nil, errors.New("held by another job") }
	if inst, err := r.svc.CreateNow(ctx, nopLog{}, PgCreateInput{Name: "moved", Major: 18}, busy); err == nil || inst != nil || count() != before {
		t.Fatalf("hold refused: %+v %v, rows %d", inst, err, count())
	}
	r.docker.inject("container_create")
	if inst, err := r.svc.CreateNow(ctx, nopLog{}, PgCreateInput{Name: "moved", Major: 18}, hold); err == nil || inst != nil || count() != before || held != "" {
		t.Fatalf("create failed: %+v %v, rows %d, held %q", inst, err, count(), held)
	}
	r.docker.inject()
	r.docker.mu.Lock()
	vols := len(r.docker.volumes)
	r.docker.mu.Unlock()
	if vols != 1 {
		t.Fatalf("volumes left after the failed create: %d", vols)
	}
	keys := []string{}
	inst, err := r.svc.CreateNow(ctx, nopLog{}, PgCreateInput{Name: "moved", Major: 18}, func(ctx context.Context, key string) (func(), error) {
		keys = append(keys, key)
		return hold(ctx, key)
	})
	if inst != nil || err == nil || strings.Contains(err.Error(), "already exists") {
		t.Fatalf("a retry after the failed create: %+v %v", inst, err)
	}
	r.docker.mu.Lock()
	vols = len(r.docker.volumes)
	r.docker.mu.Unlock()
	if count() != before || vols != 1 || held != "" || len(keys) != 1 || !strings.HasPrefix(keys[0], "pg:") {
		t.Fatalf("after the retry: rows %d, volumes %d, held %q, keys %v", count(), vols, held, keys)
	}
}
