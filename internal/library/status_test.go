package library

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/jobs"
)

func TestJobsThatNeverRunRestoreTheStatus(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.0"), false); err != nil {
		t.Fatal(err)
	}
	log := &testLog{}
	status := func(step, id, want string) {
		t.Helper()
		cur, err := e.svc.Installed(ctx, id)
		if err != nil || cur.Status != want {
			t.Fatalf("%s: status %q, want %q (%v)", step, cur.Status, want, err)
		}
	}
	cancelKind := func(kind string, p jobParams) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		e.svc.canceled(ctx, &jobs.Job{Kind: kind, Params: raw, Error: "canceled before start"})
	}
	cancel := func(p jobParams) { t.Helper(); cancelKind("", p) }
	install := func(name string) (string, jobParams) {
		t.Helper()
		_, jp, err := e.svc.Install(ctx, LibraryInstallInput{Catalog: CatalogLocal, Slug: "notes", Name: name, Postgres: "pg1"})
		if err != nil {
			t.Fatal(err)
		}
		return jp.ID, jp
	}

	broken, jp := install("broken")
	status("queued install", broken, StatusInstalling)
	cancel(jp)
	status("canceled install", broken, StatusFailed)
	if cur, _ := e.svc.Installed(ctx, broken); cur.Error == "" {
		t.Fatal("a canceled install has no reason")
	}

	legacy, ljp := install("legacy")
	ljp.Prev = ""
	cancelKind(JobInstall, ljp)
	status("canceled install queued before prev existed", legacy, StatusFailed)

	sealed, sjp := install("sealed")
	if _, err := e.svc.deps.Store.DB.ExecContext(ctx, "UPDATE library_installs SET params = 'x' WHERE id = ?", sealed); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunInstall(ctx, log, "admin", sjp); err == nil {
		t.Fatal("unreadable params installed")
	}
	status("install with unreadable params", sealed, StatusFailed)

	_, jp, err := e.svc.PrepareUninstall(ctx, broken, LibraryUninstall{})
	if err != nil {
		t.Fatal(err)
	}
	status("uninstall queued", broken, StatusRemoving)
	e.svc.restore(ctx, jp, "queue full")
	status("uninstall of a failed app not submitted", broken, StatusFailed)
	_, jp, _ = e.svc.PrepareUninstall(ctx, broken, LibraryUninstall{})
	cancel(jp)
	status("uninstall of a failed app canceled", broken, StatusFailed)
	_, jp, _ = e.svc.PrepareUninstall(ctx, broken, LibraryUninstall{})
	jp.Prev = ""
	cancelKind(JobUninstall, jp)
	status("uninstall of a failed app queued before prev existed", broken, StatusFailed)

	good, jp := install("good")
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	status("installed", good, StatusInstalled)
	if _, err := e.svc.SaveLocalApp(ctx, strings.ReplaceAll(localApp, "%s", "1.1"), true); err != nil {
		t.Fatal(err)
	}
	_, jp, err = e.svc.PrepareChange(ctx, good, "upgrade", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	status("upgrade queued", good, StatusUpgrading)
	cancel(jp)
	status("upgrade canceled", good, StatusInstalled)
	if cur, err := e.svc.Installed(ctx, good); err != nil || cur.Error != "" {
		t.Fatalf("a canceled upgrade leaves a warning on an installed app: %q %v", cur.Error, err)
	}
	if _, _, err := e.svc.PrepareChange(ctx, good, "upgrade", nil, false); errors.Is(err, ErrBusy) {
		t.Fatal("a canceled upgrade keeps the app busy")
	}
	if _, _, err := e.svc.PrepareUninstall(ctx, good, LibraryUninstall{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("uninstall while upgrading: %v", err)
	}
	cancelKind(JobUpgrade, jobParams{ID: good})
	status("upgrade queued before prev existed", good, StatusInstalled)
}
