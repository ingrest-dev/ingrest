package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/stacks"
)

func TestChangesKeepTheUserStackFiles(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	const id = "stack-my-notes"
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	app := list[0].ID
	override := stacks.StackFile{Path: "override.yml", Kind: stacks.KindCompose, Content: "services: {}\n"}
	setFiles := func(fs ...stacks.StackFile) { e.st.bundles[id] = stacks.StackBundle{Files: fs} }
	file := func(path string) string {
		for _, f := range e.st.bundles[id].Files {
			if f.Path == path {
				return f.Content
			}
		}
		return "<missing>"
	}
	change := func(mode string) error {
		t.Helper()
		_, jp, err := e.svc.PrepareChange(ctx, app, mode, nil, true)
		if err != nil {
			return err
		}
		return e.svc.RunChange(ctx, log, "admin", jp)
	}
	check := func(step, version string) {
		t.Helper()
		cur, err := e.svc.Installed(ctx, app)
		if err != nil || cur.Status != StatusInstalled || cur.Version != version {
			t.Fatalf("%s: %+v %v", step, cur, err)
		}
		if !strings.Contains(file("compose.yml"), "nginx:"+version) {
			t.Fatalf("%s: compose.yml is not at %s:\n%s", step, version, file("compose.yml"))
		}
	}
	check("installed", "1.0")

	b := e.st.bundles[id]
	setFiles(override, b.Files[0], b.Files[1])
	e.bk.onRun = func() { e.st.bundles[id].Files[0].Content = "services: {web: {}}\n" }
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	if err := change("upgrade"); err != nil {
		t.Fatal(err)
	}
	check("override first, edited during the backup", "1.1")
	if file("override.yml") != "services: {web: {}}\n" {
		t.Fatalf("the override edit made during the backup is lost: %q", file("override.yml"))
	}
	e.bk.onRun = nil

	e.st.applyErr = errors.New("boom")
	e.st.onApply = func(stacks.Files) {
		e.st.bundles[id].Files[0].Content = "services: {edited: {}}\n"
		e.st.onApply = nil
	}
	if err := change("rollback"); err == nil || !errors.Is(err, stacks.ErrConflict) {
		t.Fatalf("a revert over an edit made during the apply: %v", err)
	}
	e.st.applyErr = nil
	if cur, err := e.svc.Installed(ctx, app); err != nil || cur.Status != StatusInstalled || cur.Error == "" {
		t.Fatalf("revert refused over a newer edit: %+v %v", cur, err)
	}
	if file("override.yml") != "services: {edited: {}}\n" {
		t.Fatalf("the revert overwrote an edit: %q", file("override.yml"))
	}

	b = e.st.bundles[id]
	setFiles(b.Files[0], b.Files[2])
	backedUp := false
	e.bk.onRun = func() { backedUp = true }
	if err := change("rollback"); !errors.Is(err, stacks.ErrInvalid) {
		t.Fatalf("a stack without compose.yml: %v", err)
	}
	e.bk.onRun = nil
	if backedUp {
		t.Fatal("a change the stack files refuse ran the backup first")
	}
	if _, err := e.svc.Change(ctx, app, "rollback", nil); !errors.Is(err, stacks.ErrInvalid) {
		t.Fatalf("preview of a stack without compose.yml: %v", err)
	}
	cur, err := e.svc.Installed(ctx, app)
	if err != nil || cur.Status != StatusInstalled || cur.Version != "1.1" {
		t.Fatalf("after a refused change: %+v %v", cur, err)
	}
}

func TestRotatePgDuringAChange(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	app := list[0].ID
	password := func() string {
		t.Helper()
		r, err := e.svc.row(ctx, app)
		if err != nil {
			t.Fatal(err)
		}
		st, err := e.svc.open(r)
		if err != nil {
			t.Fatal(err)
		}
		return st.PGPassword
	}
	if password() == "" {
		t.Fatal("no password after install")
	}
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	_, jp, err = e.svc.PrepareChange(ctx, app, "upgrade", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var rotateErr error
	e.bk.onRun = func() { _, rotateErr = e.svc.RotatePg(ctx, nil, app, "rotated", "admin") }
	if err := e.svc.RunChange(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	e.bk.onRun = nil
	if !errors.Is(rotateErr, errPasswordPending) {
		t.Fatalf("rotate during a change: %v", rotateErr)
	}
	env := ""
	for _, f := range e.st.bundles["stack-my-notes"].Files {
		if f.Path == ".env" {
			env = f.Content
		}
	}
	if !strings.Contains(env, "rotated") {
		t.Fatalf("the change left the stack on the old password:\n%s", env)
	}
	if !slices.ContainsFunc(log.lines, func(l string) bool { return strings.Contains(l, "password changed during the change") }) {
		t.Fatalf("log: %v", log.lines)
	}
	if got := password(); got != "rotated" {
		t.Fatalf("the change sealed the old password over the new one: %q", got)
	}
	cur, err := e.svc.Installed(ctx, app)
	if err != nil || cur.Status != StatusInstalled || cur.Version != "1.1" {
		t.Fatalf("after the change: %+v %v", cur, err)
	}
}

func TestRotatePgDuringAFailedChange(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	app := list[0].ID
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	_, jp, err = e.svc.PrepareChange(ctx, app, "upgrade", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var rotateErr error
	e.bk.onRun = func() { _, rotateErr = e.svc.RotatePg(ctx, nil, app, "rotated", "admin") }
	e.st.applyErr = errors.New("boom")
	if err := e.svc.RunChange(ctx, log, "admin", jp); err == nil {
		t.Fatal("a failed apply passed")
	}
	e.bk.onRun, e.st.applyErr = nil, nil
	if !errors.Is(rotateErr, errPasswordPending) {
		t.Fatalf("rotate during a change: %v", rotateErr)
	}
	cur, err := e.svc.Installed(ctx, app)
	if err != nil || cur.Status != StatusInstalled || !strings.Contains(cur.Error, "new database password is stored") {
		t.Fatalf("a failed change hid the stored password: %+v %v", cur, err)
	}
	_, jp, err = e.svc.PrepareChange(ctx, app, "configure", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunChange(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	env := ""
	for _, f := range e.st.bundles["stack-my-notes"].Files {
		if f.Path == ".env" {
			env = f.Content
		}
	}
	if !strings.Contains(env, "rotated") {
		t.Fatalf("configure left the stack on the old password:\n%s", env)
	}
}

func TestRotatePgThriceDuringAChange(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	app := list[0].ID
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	_, jp, err = e.svc.PrepareChange(ctx, app, "upgrade", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	applies := 0
	e.st.onApply = func(stacks.Files) {
		applies++
		if applies <= 3 {
			_, _ = e.svc.RotatePg(ctx, nil, app, fmt.Sprintf("rotated%d", applies), "admin")
		}
	}
	if err := e.svc.RunChange(ctx, log, "admin", jp); err != nil {
		t.Fatalf("the last rotation was applied but the change failed: %v", err)
	}
	e.st.onApply = nil
	env := ""
	for _, f := range e.st.bundles["stack-my-notes"].Files {
		if f.Path == ".env" {
			env = f.Content
		}
	}
	if !strings.Contains(env, "rotated3") {
		t.Fatalf("the stack is not on the last password:\n%s", env)
	}
	cur, err := e.svc.Installed(ctx, app)
	if err != nil || cur.Status != StatusInstalled || cur.Error != "" {
		t.Fatalf("after the change: %+v %v", cur, err)
	}
}

func TestChangeChainKeepsReleaseInStepWithFiles(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	const stack = "stack-my-notes"
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	app := list[0].ID
	file := func(path string) string {
		for _, f := range e.st.bundles[stack].Files {
			if f.Path == path {
				return f.Content
			}
		}
		return ""
	}
	change := func(mode string, cfg *LibraryConfigure) error {
		t.Helper()
		_, jp, err := e.svc.PrepareChange(ctx, app, mode, cfg, false)
		if err != nil {
			return err
		}
		return e.svc.RunChange(ctx, log, "admin", jp)
	}
	check := func(step, domain string, failed bool) {
		t.Helper()
		cur, err := e.svc.Installed(ctx, app)
		if err != nil || cur.Status != StatusInstalled || (cur.Error != "") != failed || cur.Domain != domain {
			t.Fatalf("%s: %+v %v", step, cur, err)
		}
		if !strings.Contains(file("compose.yml"), "nginx:"+cur.Version) {
			t.Fatalf("%s: DB at %s, compose.yml:\n%s", step, cur.Version, file("compose.yml"))
		}
		if !strings.Contains(file(".env"), "TITLE='"+cur.Params["TITLE"]+"'") {
			t.Fatalf("%s: DB title %q, .env:\n%s", step, cur.Params["TITLE"], file(".env"))
		}
		if _, ok := e.sites["site-my-notes"]; ok != (domain != "") {
			t.Fatalf("%s: site %v for domain %q", step, ok, domain)
		}
	}
	check("installed", "", false)

	ensure := e.svc.deps.EnsureSite
	e.svc.deps.EnsureSite = func(context.Context, SiteRef) (string, error) { return "", errors.New("site down") }
	domain := "notes.example.com"
	if err := change("configure", &LibraryConfigure{Domain: &domain, Params: map[string]any{"TITLE": "Mine"}}); err == nil {
		t.Fatal("site step failure not reported")
	}
	check("site step failed", "", true)
	e.svc.deps.EnsureSite = ensure

	if err := change("configure", &LibraryConfigure{Domain: &domain}); err != nil {
		t.Fatal(err)
	}
	check("configure retried", domain, false)

	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	if err := change("upgrade", nil); err != nil {
		t.Fatal(err)
	}
	check("upgraded", domain, false)
	if err := change("rollback", nil); err != nil {
		t.Fatal(err)
	}
	check("rolled back", domain, false)
	if cur, _ := e.svc.Installed(ctx, app); cur.Version != "1.0" || cur.Params["TITLE"] != "Mine" {
		t.Fatalf("rollback: %+v", cur)
	}
}

func TestRotatePgDuringAQueuedChangeThatIsCanceled(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: "my-notes", Postgres: "pg1", Storage: "st1"})
	if err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(err)
	}
	app := list[0].ID
	env := func() string {
		for _, f := range e.st.bundles["stack-my-notes"].Files {
			if f.Path == ".env" {
				return f.Content
			}
		}
		return ""
	}
	_, queued, err := e.svc.PrepareChange(ctx, app, "configure", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RotatePg(ctx, nil, app, "rotated", "admin"); !errors.Is(err, errPasswordPending) {
		t.Fatalf("rotate during a queued change: %v", err)
	}
	raw, err := json.Marshal(queued)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.canceled(ctx, &jobs.Job{Kind: JobUpgrade, Params: raw})
	cur, err := e.svc.Installed(ctx, app)
	if err != nil || cur.Status != StatusInstalled || !strings.Contains(cur.Error, errPasswordPending.Error()) || strings.Contains(env(), "rotated") {
		t.Fatalf("canceled with a pending password: %+v %v", cur, err)
	}
	_, p, err := e.svc.PrepareChange(ctx, app, "configure", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunChange(ctx, log, "admin", p); err != nil {
		t.Fatal(err)
	}
	cur, err = e.svc.Installed(ctx, app)
	if err != nil || cur.Error != "" || !strings.Contains(env(), "rotated") {
		t.Fatalf("configure after the cancel: %+v %v", cur, err)
	}
}
