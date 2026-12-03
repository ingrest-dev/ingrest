package backups

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type bkSet struct {
	name    string
	enabled bool
	spec    BackupSetSpec
}

type bkMachine struct {
	t        *testing.T
	s        *Service
	local    string
	storages map[string]string
	sets     map[string]bkSet
	repos    map[[2]string]bool
}

func newBkMachine(t *testing.T) *bkMachine {
	s := newTestService(t)
	m := &bkMachine{t: t, s: s, storages: map[string]string{}, sets: map[string]bkSet{}, repos: map[[2]string]bool{}}
	m.local = filepath.Join(t.TempDir(), "repo")
	for _, in := range []BackupStorageInput{
		{Name: "local", Kind: KindLocal, Path: m.local},
		{Name: "s3", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket", AccessKey: ptr("AKIAEXAMPLE"), SecretKey: ptr("secret")},
		{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com"},
	} {
		st, err := s.CreateStorage(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		m.storages[st.ID] = in.Name
	}
	return m
}

func (m *bkMachine) storageID(name string) string {
	for id, n := range m.storages {
		if n == name {
			return id
		}
	}
	return "01a16e00-0000-7000-8000-00000000dead"
}

func (m *bkMachine) drawInput(t *rapid.T, format string) (BackupSetInput, bool) {
	used := map[string]bool{}
	for _, s := range m.sets {
		used[s.name] = true
	}
	var free []string
	for _, n := range []string{"panel", "Сайты", " daily db ", "x/y (2)", strings.Repeat("ш", 64)} {
		if !used[strings.TrimSpace(n)] {
			free = append(free, n)
		}
	}
	if len(free) == 0 {
		t.Skip("every name is taken")
	}
	in := BackupSetInput{Name: rapid.SampledFrom(free).Draw(t, "name")}
	if rapid.IntRange(0, 3).Draw(t, "explicit enabled") == 0 {
		in.Enabled = ptr(rapid.Bool().Draw(t, "enabled"))
	}
	in.Spec.Format = format
	for _, src := range []BackupSource{{Kind: SourcePanel}, {Kind: SourcePath, Path: "/srv/data", Optional: true}, {Kind: SourceVolume, Runtime: "docker", Volume: "app_data", Pause: true}} {
		if rapid.Bool().Draw(t, "source "+src.Kind) {
			in.Spec.Sources = append(in.Spec.Sources, src)
		}
	}
	if len(in.Spec.Sources) == 0 {
		in.Spec.Sources = []BackupSource{{Kind: SourcePanel}}
	}
	var usable []string
	for _, id := range slices.Sorted(maps.Keys(m.storages)) {
		if m.storages[id] != "rest" || format != FormatArchive {
			usable = append(usable, id)
		}
	}
	for _, id := range usable {
		if rapid.Bool().Draw(t, "storage "+m.storages[id]) {
			in.Spec.Storages = append(in.Spec.Storages, id)
		}
	}
	if len(in.Spec.Storages) == 0 && len(usable) > 0 {
		in.Spec.Storages = []string{rapid.SampledFrom(usable).Draw(t, "one storage")}
	}
	if len(in.Spec.Storages) > 0 && rapid.IntRange(0, 4).Draw(t, "duplicate storage") == 0 {
		in.Spec.Storages = append(in.Spec.Storages, in.Spec.Storages[0])
	}
	in.Spec.Schedule = rapid.SampledFrom([]string{"", "@hourly", "0 3 * * *", "  0  3 *  * * "}).Draw(t, "schedule")
	in.Spec.Keep = BackupKeep{Daily: rapid.SampledFrom([]int{0, 7}).Draw(t, "daily"), Weekly: 4}
	in.Spec.Excludes = rapid.SampledFrom([][]string{nil, {" *.log ", ""}, {"cache/"}}).Draw(t, "excludes")
	in.Spec.PreCommand = rapid.SampledFrom([]string{"", "  pg_dump x  "}).Draw(t, "pre")
	in.Spec.Check, in.Spec.TestRestore, in.Spec.Notify = rapid.Bool().Draw(t, "check"), rapid.Bool().Draw(t, "test restore"), rapid.Bool().Draw(t, "notify")
	ok := len(in.Spec.Storages) > 0
	if format == FormatArchive && slices.ContainsFunc(in.Spec.Sources, func(src BackupSource) bool { return src.Kind == SourcePanel }) &&
		slices.ContainsFunc(in.Spec.Storages, func(id string) bool { return m.storages[id] == "s3" }) {
		ok = false
	}
	switch rapid.IntRange(0, 24).Draw(t, "breakage") {
	case 0:
		in.Name = "-bad"
	case 1:
		in.Name = strings.Repeat("ш", 65)
	case 2:
		if len(used) == 0 {
			return in, ok
		}
		in.Name = slices.Sorted(maps.Keys(used))[0]
	case 3:
		in.Spec.Sources = append(in.Spec.Sources, rapid.SampledFrom([]BackupSource{
			{Kind: SourcePath, Path: "/"},
			{Kind: SourcePath, Path: "srv/data"},
			{Kind: SourceVolume, Runtime: "docker", Volume: "-x"},
			{Kind: SourcePG, Instance: "01a16e00-0000-7000-8000-0000000000aa", Database: "app"},
			in.Spec.Sources[0],
		}).Draw(t, "bad source"))
	case 4:
		in.Spec.Sources = append(in.Spec.Sources, BackupSource{Kind: SourcePath, Path: filepath.Join(m.local, "x")})
		if !slices.Contains(in.Spec.Storages, m.storageID("local")) {
			return in, ok
		}
	case 5:
		in.Spec.Storages = nil
	case 6:
		in.Spec.Storages = append(in.Spec.Storages, "01a16e00-0000-7000-8000-00000000dead")
	case 7:
		if format != FormatArchive || m.storageID("rest") == "01a16e00-0000-7000-8000-00000000dead" {
			return in, ok
		}
		in.Spec.Storages = append(in.Spec.Storages, m.storageID("rest"))
	case 8:
		in.Spec.Schedule = "61 * * * *"
	case 9:
		in.Spec.Keep = BackupKeep{}
	case 10:
		in.Spec.Excludes = []string{"a\nb"}
	default:
		return in, ok
	}
	return in, false
}

func cloneInput(in BackupSetInput) BackupSetInput {
	raw, _ := json.Marshal(in)
	var c BackupSetInput
	_ = json.Unmarshal(raw, &c)
	return c
}

func normalized(in BackupSetInput) BackupSetSpec {
	c := cloneInput(in)
	if err := normalizeSet(&c); err != nil {
		panic(err)
	}
	return c.Spec
}

func (m *bkMachine) setID(t *rapid.T) string {
	if len(m.sets) == 0 {
		t.Skip("no sets")
	}
	return rapid.SampledFrom(slices.Sorted(maps.Keys(m.sets))).Draw(t, "set")
}

func (m *bkMachine) refused(t *rapid.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s accepted", what)
	}
}

func (m *bkMachine) actions() map[string]func(*rapid.T) {
	ctx := m.t.Context()
	return map[string]func(*rapid.T){
		"createSet": func(t *rapid.T) {
			format := rapid.SampledFrom([]string{"", FormatRestic, FormatArchive}).Draw(t, "format")
			in, ok := m.drawInput(t, format)
			set, err := m.s.CreateSet(ctx, cloneInput(in))
			if !ok {
				m.refused(t, "create set", err)
				return
			}
			if err != nil {
				t.Fatalf("create set %+v: %v", in, err)
			}
			m.sets[set.ID] = bkSet{name: strings.TrimSpace(in.Name), enabled: in.Enabled == nil || *in.Enabled, spec: normalized(in)}
		},
		"updateSet": func(t *rapid.T) {
			id := m.setID(t)
			cur := m.sets[id]
			format := cur.spec.Format
			changeFormat := rapid.IntRange(0, 6).Draw(t, "change format") == 0
			if changeFormat {
				format = map[string]string{"": FormatArchive, FormatArchive: FormatRestic}[format]
			}
			others := m.sets
			m.sets = maps.Clone(m.sets)
			delete(m.sets, id)
			in, ok := m.drawInput(t, format)
			m.sets = others
			_, err := m.s.UpdateSet(ctx, id, cloneInput(in))
			if !ok || changeFormat {
				m.refused(t, "update set", err)
				return
			}
			if err != nil {
				t.Fatalf("update set %+v: %v", in, err)
			}
			enabled := cur.enabled
			if in.Enabled != nil {
				enabled = *in.Enabled
			}
			spec := normalized(in)
			for key := range m.repos {
				if key[0] == id && !slices.Contains(spec.Storages, key[1]) {
					delete(m.repos, key)
				}
			}
			m.sets[id] = bkSet{name: strings.TrimSpace(in.Name), enabled: enabled, spec: spec}
		},
		"resave": func(t *rapid.T) {
			id := m.setID(t)
			cur, err := m.s.Set(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.s.UpdateSet(ctx, id, BackupSetInput{Name: cur.Name, Spec: cur.Spec}); err != nil {
				t.Fatalf("a saved set is refused on the next save: %v\n%+v", err, cur.Spec)
			}
		},
		"toggle": func(t *rapid.T) {
			id := m.setID(t)
			on := rapid.Bool().Draw(t, "on")
			if _, err := m.s.SetEnabled(ctx, id, on); err != nil {
				t.Fatal(err)
			}
			s := m.sets[id]
			s.enabled = on
			m.sets[id] = s
		},
		"ran": func(t *rapid.T) {
			id := m.setID(t)
			storage := rapid.SampledFrom(m.sets[id].spec.Storages).Draw(t, "repo storage")
			if err := m.s.deps.Store.Q.InsertBackupRepo(ctx, db.InsertBackupRepoParams{SetID: id, StorageID: storage, InitializedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			m.repos[[2]string{id, storage}] = true
		},
		"deleteSet": func(t *rapid.T) {
			id := m.setID(t)
			if _, err := m.s.DeleteSet(ctx, id); err != nil {
				t.Fatal(err)
			}
			delete(m.sets, id)
			for key := range m.repos {
				if key[0] == id {
					delete(m.repos, key)
				}
			}
		},
		"deleteStorage": func(t *rapid.T) {
			if len(m.storages) == 0 {
				t.Skip("no storages")
			}
			id := rapid.SampledFrom(slices.Sorted(maps.Keys(m.storages))).Draw(t, "storage")
			used := false
			for _, s := range m.sets {
				used = used || slices.Contains(s.spec.Storages, id)
			}
			_, err := m.s.DeleteStorage(ctx, id)
			if used {
				if !errors.Is(err, ErrInUse) {
					t.Fatalf("delete of a used storage: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			delete(m.storages, id)
		},
		"": func(t *rapid.T) { m.check(t) },
	}
}

func (m *bkMachine) check(t *rapid.T) {
	t.Helper()
	ctx := m.t.Context()
	list, err := m.s.Sets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != len(m.sets) {
		t.Fatalf("%d sets, want %d", len(list), len(m.sets))
	}
	for _, set := range list {
		want, ok := m.sets[set.ID]
		if !ok {
			t.Fatalf("unknown set %s", set.ID)
		}
		got := set.Spec
		if got.Excludes == nil {
			got.Excludes = []string{}
		}
		wspec := want.spec
		if wspec.Excludes == nil {
			wspec.Excludes = []string{}
		}
		if set.Name != want.name || set.Enabled != want.enabled || !reflect.DeepEqual(got, wspec) {
			t.Fatalf("set %s %q enabled %v\n%+v\nwant %q enabled %v\n%+v", set.ID, set.Name, set.Enabled, got, want.name, want.enabled, wspec)
		}
		again := BackupSetInput{Name: set.Name, Spec: set.Spec}
		raw, _ := json.Marshal(again)
		var clone BackupSetInput
		_ = json.Unmarshal(raw, &clone)
		if err := normalizeSet(&clone); err != nil || !reflect.DeepEqual(clone.Spec, set.Spec) && (len(clone.Spec.Excludes) > 0 || len(set.Spec.Excludes) > 0) {
			t.Fatalf("stored spec does not normalize to itself: %v\n%+v\n%+v", err, set.Spec, clone.Spec)
		}
		sp := set.Spec
		if !slices.IsSorted(sp.Storages) || len(slices.Compact(slices.Clone(sp.Storages))) != len(sp.Storages) || len(sp.Storages) == 0 {
			t.Fatalf("storages %v are not sorted and unique", sp.Storages)
		}
		keys := map[string]bool{}
		for _, src := range sp.Sources {
			if keys[sourceKey(src)] {
				t.Fatalf("duplicate source %+v", src)
			}
			keys[sourceKey(src)] = true
		}
		if sp.Schedule != strings.Join(strings.Fields(sp.Schedule), " ") {
			t.Fatalf("schedule %q", sp.Schedule)
		}
		for _, e := range sp.Excludes {
			if e == "" || e != strings.TrimSpace(e) {
				t.Fatalf("exclude %q", e)
			}
		}
		if sp.PreCommand != strings.TrimSpace(sp.PreCommand) {
			t.Fatalf("pre command %q", sp.PreCommand)
		}
		if (set.NextRun != nil) != (set.Enabled && set.Spec.Schedule != "") {
			t.Fatalf("set %s enabled %v schedule %q next run %v", set.Name, set.Enabled, set.Spec.Schedule, set.NextRun)
		}
		if set.NextRun != nil && !set.NextRun.After(set.CreatedAt) {
			t.Fatalf("next run %v before creation %v", set.NextRun, set.CreatedAt)
		}
		var repoIDs []string
		for _, r := range set.Repos {
			repoIDs = append(repoIDs, r.StorageID)
			if r.StorageName != m.storages[r.StorageID] {
				t.Fatalf("repo storage name %q, want %q", r.StorageName, m.storages[r.StorageID])
			}
		}
		if !slices.Equal(repoIDs, set.Spec.Storages) {
			t.Fatalf("repos %v, storages %v", repoIDs, set.Spec.Storages)
		}
	}
	rows, err := m.s.deps.Store.Q.ListBackupRepos(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[[2]string]bool{}
	for _, r := range rows {
		got[[2]string{r.SetID, r.StorageID}] = true
	}
	if !maps.Equal(got, m.repos) {
		t.Fatalf("repo rows %v, want %v", got, m.repos)
	}
	storages, err := m.s.Storages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(storages) != len(m.storages) {
		t.Fatalf("%d storages, want %d", len(storages), len(m.storages))
	}
}

func TestBackupSetRandomEdits(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := newBkMachine(t)
		rt.Repeat(m.actions())
	})
}
