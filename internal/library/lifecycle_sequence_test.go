package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/stacks"
)

type lifeSnap struct {
	Step    string   `json:"step"`
	Err     string   `json:"err,omitempty"`
	Rows    []string `json:"rows"`
	Stacks  []string `json:"stacks"`
	Deletes []string `json:"deletes"`
	DBs     []string `json:"dbs"`
	Roles   []string `json:"roles"`
	Sets    []string `json:"sets"`
	Sites   []string `json:"sites"`
	Unheld  []string `json:"unheld,omitempty"`
}

type lifeStep struct {
	name  string
	setup func(e *env)
	run   func(e *env) error
}

func TestLibraryLifecycleSequence(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	install := func(name string) func(e *env) error {
		return func(e *env) error {
			_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: name, Domain: name + ".example.com", Postgres: "pg1", Storage: "st1"})
			if err != nil {
				return err
			}
			return e.svc.RunInstall(ctx, &testLog{}, "admin", jp)
		}
	}
	uninstall := func(name string, in LibraryUninstall) func(e *env) error {
		return func(e *env) error {
			id := e.rowID(t, name)
			if id == "" {
				return fmt.Errorf("no install %s", name)
			}
			_, jp, err := e.svc.PrepareUninstall(ctx, id, in)
			if err != nil {
				return err
			}
			return e.svc.RunUninstall(ctx, &testLog{}, "admin", jp)
		}
	}
	configure := func(name, domain string) func(e *env) error {
		return func(e *env) error {
			_, jp, err := e.svc.PrepareChange(ctx, e.rowID(t, name), "configure", &LibraryConfigure{Domain: &domain}, false)
			if err != nil {
				return err
			}
			return e.svc.RunChange(ctx, &testLog{}, "admin", jp)
		}
	}
	all := LibraryUninstall{Volumes: true, Database: true, Backups: true}
	reset := func(e *env) {
		e.st.applyErr, e.st.deleteErr, e.pg.dropErr, e.pg.roleErr, e.bk.deleteErr, e.bk.createErr = nil, nil, nil, nil, nil, nil
		e.deleteSiteErr, e.shieldErr = nil, nil
		delete(e.sites, "hand-made")
	}
	steps := []lifeStep{
		{name: "install a", run: install("a")},
		{name: "install b, compose up fails", setup: func(e *env) { e.st.applyErr = errors.New("pull failed") }, run: install("b")},
		{name: "install c, compose up and the stack removal fail", setup: func(e *env) {
			e.st.applyErr, e.st.deleteErr = errors.New("pull failed"), errors.New("docker down")
		}, run: install("c")},
		{name: "uninstall a, keep volumes, database and backups", run: uninstall("a", LibraryUninstall{})},
		{name: "install a again over its kept directory", setup: func(e *env) {
			if err := os.MkdirAll(filepath.Join(e.st.root, "a", "data"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, run: install("a")},
		{name: "uninstall c", run: uninstall("c", LibraryUninstall{Volumes: true, Database: true})},
		{name: "uninstall b", run: uninstall("b", LibraryUninstall{})},
		{name: "install d", run: install("d")},
		{name: "uninstall d, the database drop fails", setup: func(e *env) { e.pg.dropErr = errors.New("instance stopped") }, run: uninstall("d", all)},
		{name: "uninstall d again", run: uninstall("d", all)},
		{name: "install e", run: install("e")},
		{name: "uninstall e, the role drop fails", setup: func(e *env) { e.pg.roleErr = errors.New("instance stopped") }, run: uninstall("e", all)},
		{name: "uninstall e again", run: uninstall("e", all)},
		{name: "install f", run: install("f")},
		{name: "uninstall f, site and backup set removal fail", setup: func(e *env) {
			e.deleteSiteErr, e.bk.deleteErr = errors.New("edge down"), errors.New("backup running")
		}, run: uninstall("f", all)},
		{name: "uninstall f again", run: uninstall("f", all)},
		{name: "install h", run: install("h")},
		{name: "uninstall h after its role was dropped by hand", setup: func(e *env) { delete(e.pg.roles, "h") }, run: uninstall("h", all)},
		{name: "panel restarts during the install of i, after its stack", run: func(e *env) error {
			_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "i", Postgres: "pg1"})
			if err != nil {
				return err
			}
			e.st.bundles["stack-i"] = stacks.StackBundle{}
			if err := e.svc.saveResources(ctx, jp.ID, resources{stack: "stack-i"}); err != nil {
				return err
			}
			return e.svc.FailStale(ctx)
		}},
		{name: "uninstall i", run: uninstall("i", all)},
		{name: "install j", run: install("j")},
		{name: "panel restarts during the uninstall of j", run: func(e *env) error {
			if _, _, err := e.svc.PrepareUninstall(ctx, e.rowID(t, "j"), all); err != nil {
				return err
			}
			return e.svc.FailStale(ctx)
		}},
		{name: "uninstall j again", run: uninstall("j", all)},
		{name: "install k, Shield and the backup set fail", setup: func(e *env) {
			e.shieldErr, e.bk.createErr = errors.New("shield off"), errors.New("storage gone")
		}, run: func(e *env) error {
			_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "k", Domain: "k.example.com", Postgres: "pg1", Storage: "st1", Shield: true})
			if err != nil {
				return err
			}
			return e.svc.RunInstall(ctx, &testLog{}, "admin", jp)
		}},
		{name: "uninstall k", run: uninstall("k", all)},
		{name: "install l over a site named l", setup: func(e *env) { e.sites["hand-made"] = SiteRef{Name: "l"} }, run: install("l")},
		{name: "install n", run: install("n")},
		{name: "uninstall n without volumes, the database drop fails", setup: func(e *env) { e.pg.dropErr = errors.New("instance stopped") }, run: uninstall("n", LibraryUninstall{Database: true})},
		{name: "uninstall n again, now with volumes", run: uninstall("n", all)},
		{name: "install g", run: install("g")},
		{name: "uninstall g, the stack removal fails", setup: func(e *env) { e.st.deleteErr = errors.New("docker down") }, run: uninstall("g", all)},
		{name: "uninstall g again", run: uninstall("g", all)},
		{name: "install m without a domain", run: func(e *env) error {
			_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "m", Postgres: "pg1"})
			if err != nil {
				return err
			}
			return e.svc.RunInstall(ctx, &testLog{}, "admin", jp)
		}},
		{name: "configure m with a domain over a site named m", setup: func(e *env) { e.sites["hand-made"] = SiteRef{Name: "m"} }, run: configure("m", "m.example.com")},
		{name: "configure m with a domain", run: configure("m", "m.example.com")},
		{name: "uninstall m", run: uninstall("m", all)},
	}
	var got []lifeSnap
	for _, st := range steps {
		if st.setup != nil {
			st.setup(e)
		}
		err := st.run(e)
		reset(e)
		s := e.snapLife(t, st.name, err)
		if len(e.st.held) != 0 {
			t.Fatalf("%s: stack held after the job: %v", st.name, e.st.held)
		}
		got = append(got, s)
	}
	goldenLife(t, "lifecycle_sequence.json", got)
}

func (e *env) rowID(t *testing.T, name string) string {
	t.Helper()
	list, err := e.svc.Installs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if r.Name == name {
			return r.ID
		}
	}
	return ""
}

func (e *env) snapLife(t *testing.T, step string, err error) lifeSnap {
	t.Helper()
	s := lifeSnap{Step: step, Unheld: slices.Clone(e.st.unheld)}
	if err != nil {
		s.Err = strings.ReplaceAll(err.Error(), e.st.root, "<stacks>")
	}
	list, lerr := e.svc.Installs(t.Context())
	if lerr != nil {
		t.Fatal(lerr)
	}
	for _, r := range list {
		s.Rows = append(s.Rows, strings.Join([]string{r.Name, r.Status, "stack=" + r.StackID, "site=" + r.SiteID, "db=" + r.PgDatabase, "backup=" + r.BackupSet, "error=" + r.Error}, " "))
	}
	slices.Sort(s.Rows)
	s.Stacks = slices.Sorted(maps.Keys(e.st.bundles))
	for _, d := range e.st.deletes {
		s.Deletes = append(s.Deletes, fmt.Sprintf("%s volumes=%t purge=%t", d.StackID, d.Volumes, d.Purge))
	}
	s.DBs = slices.Sorted(maps.Keys(e.pg.dbs))
	s.Roles = slices.Sorted(maps.Keys(e.pg.roles))
	s.Sets = slices.Sorted(maps.Keys(e.bk.live))
	s.Sites = slices.Sorted(maps.Keys(e.sites))
	return s
}

func goldenLife(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(want)) != string(got) {
		t.Fatalf("%s changed (UPDATE_GOLDEN=1 rewrites it):\n%s", name, got)
	}
}
