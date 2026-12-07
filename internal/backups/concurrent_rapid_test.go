package backups

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/racetest"
)

func (m *bkMachine) resync(t *rapid.T) {
	t.Helper()
	ctx := m.t.Context()
	storages, err := m.s.Storages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.storages = map[string]string{}
	for _, st := range storages {
		m.storages[st.ID] = st.Name
	}
	sets, err := m.s.Sets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.sets = map[string]bkSet{}
	for _, set := range sets {
		for _, id := range set.Spec.Storages {
			if _, ok := m.storages[id]; !ok {
				t.Fatalf("set %q uses storage %s that no longer exists", set.Name, id)
			}
		}
		m.sets[set.ID] = bkSet{name: set.Name, enabled: set.Enabled, spec: set.Spec}
	}
	rows, err := m.s.deps.Store.Q.ListBackupRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.repos = map[[2]string]bool{}
	for _, r := range rows {
		m.repos[[2]string{r.SetID, r.StorageID}] = true
	}
}

func refusal(err error) bool {
	var fe *fielderr.Error
	return errors.As(err, &fe) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrInUse) || errors.Is(err, ErrStorageBusy)
}

func expect(err error, bad bool) error {
	switch {
	case err == nil && bad:
		return errors.New("invalid input accepted")
	case err == nil || refusal(err):
		return nil
	}
	return err
}

func (m *bkMachine) drawConcurrent(t *rapid.T, n *int) (string, func() error) {
	ctx := m.t.Context()
	ops := []string{"createStorage"}
	ids := slices.Sorted(maps.Keys(m.sets))
	if len(m.sets) < 5 {
		ops = append(ops, "createSet")
	}
	if len(ids) > 0 {
		ops = append(ops, "updateSet", "toggle", "deleteSet")
	}
	if len(m.storages) > 0 {
		ops = append(ops, "deleteStorage")
	}
	op := rapid.SampledFrom(ops).Draw(t, "op")
	switch op {
	case "createSet":
		format := rapid.SampledFrom([]string{"", FormatRestic, FormatArchive}).Draw(t, "format")
		in, ok := m.drawInput(t, format)
		ok = ok || m.nameTaken(in.Name, "")
		return op, func() error {
			_, err := m.s.CreateSet(ctx, cloneInput(in))
			return expect(err, !ok)
		}
	case "updateSet":
		id := rapid.SampledFrom(ids).Draw(t, "set")
		others := m.sets
		m.sets = maps.Clone(m.sets)
		delete(m.sets, id)
		in, ok := m.drawInput(t, others[id].spec.Format)
		m.sets = others
		ok = ok || m.nameTaken(in.Name, id)
		return op, func() error {
			_, err := m.s.UpdateSet(ctx, id, cloneInput(in))
			return expect(err, !ok)
		}
	case "toggle":
		id, on := rapid.SampledFrom(ids).Draw(t, "set"), rapid.Bool().Draw(t, "on")
		return op, func() error {
			_, err := m.s.SetEnabled(ctx, id, on)
			return expect(err, false)
		}
	case "deleteSet":
		id := rapid.SampledFrom(ids).Draw(t, "set")
		return op, func() error {
			_, err := m.s.DeleteSet(ctx, id)
			return expect(err, false)
		}
	case "deleteStorage":
		id := rapid.SampledFrom(slices.Sorted(maps.Keys(m.storages))).Draw(t, "storage")
		return op, func() error {
			_, err := m.s.DeleteStorage(ctx, id)
			return expect(err, false)
		}
	default:
		*n++
		name := fmt.Sprintf("store-%d", *n)
		in := rapid.SampledFrom([]BackupStorageInput{
			{Name: name, Kind: KindLocal, Path: filepath.Join(filepath.Dir(m.local), name)},
			{Name: name, Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: name, AccessKey: ptr("AKIAEXAMPLE"), SecretKey: ptr("secret")},
			{Name: name, Kind: KindREST, Endpoint: "https://rest.example.com/" + name},
		}).Draw(t, "storage kind")
		return op, func() error {
			_, err := m.s.CreateStorage(ctx, in)
			return expect(err, false)
		}
	}
}

func TestBackupSetConcurrentEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newBkMachine(t)
		created := 0
		for step := range rapid.IntRange(2, 6).Draw(rt, "batches") {
			m.resync(rt)
			k := rapid.IntRange(2, 4).Draw(rt, fmt.Sprintf("batch %d", step))
			names := make([]string, k)
			fns := make([]func(), k)
			errs := make([]error, k)
			for i := range k {
				var op func() error
				names[i], op = m.drawConcurrent(rt, &created)
				fns[i] = func() { errs[i] = op() }
			}
			racetest.Together(fns...)
			for i, err := range errs {
				if err != nil {
					rt.Fatalf("%s in batch %v: %v", names[i], names, err)
				}
			}
			m.resync(rt)
			m.check(rt)
		}
	})
}

func (m *bkMachine) nameTaken(name, self string) bool {
	for id, s := range m.sets {
		if id != self && s.name == strings.TrimSpace(name) {
			return true
		}
	}
	return false
}
