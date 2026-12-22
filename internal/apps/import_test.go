package apps

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store"
)

func TestImportApp(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	keys := func() int {
		t.Helper()
		var n int
		if err := svc.deps.Store.DB.QueryRowContext(ctx, "SELECT count(*) FROM app_keys").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	spec := validSpec()
	spec.Preview = &AppPreview{Enabled: true, Domain: "pr.example.com", Password: true}
	in := ImportApp{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "shop", Spec: spec, HostKey: "github.com ssh-ed25519 AAAA",
		Env:   []EnvVar{{Key: "DATABASE_URL", Value: "postgres://shop:pw@ingrest-pg-main/shop", Scope: "runtime", Secret: true}, {Key: "MODE", Value: "prod", Scope: "both"}},
		Key:   &ImportKey{ID: uuid.Must(uuid.NewV7()).String(), Public: "ssh-ed25519 AAAA moved\n", Private: []byte("private-key")},
		Token: "tok", WebhookSecret: "whsec_moved", PreviewPassword: "preview-pw", Paused: true,
	}
	check := func(step string, imp *ImportedApp, want ImportApp) {
		t.Helper()
		a := imp.App
		if a.Name != want.Name || a.Paused != want.Paused || a.SiteID != "" || a.HostKey != want.HostKey || a.WebhookURL != WebhookPath+a.ID {
			t.Fatalf("%s: app %+v", step, a)
		}
		row, err := svc.row(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		env, err := svc.env(row)
		if err != nil || len(env) != 2 || env[0] != want.Env[0] || env[1] != want.Env[1] {
			t.Fatalf("%s: env %+v %v", step, env, err)
		}
		if pub, priv, err := svc.KeyPair(ctx, row.KeyID.String); err != nil || string(priv) != "private-key" || pub != "ssh-ed25519 AAAA moved" {
			t.Fatalf("%s: key %q %q %v", step, pub, priv, err)
		}
		if secret, err := svc.WebhookSecret(ctx, a.ID); err != nil || secret != want.WebhookSecret {
			t.Fatalf("%s: webhook secret %q %v", step, secret, err)
		}
		if tok, err := svc.deps.Box.Open(row.Token, "app-token:"+a.ID); err != nil || string(tok) != want.Token {
			t.Fatalf("%s: token %q %v", step, tok, err)
		}
		if pw, err := svc.deps.Box.Open(row.PreviewPassword, previewPasswordCtx(a.ID)); err != nil || string(pw) != want.PreviewPassword {
			t.Fatalf("%s: preview password %q %v", step, pw, err)
		}
	}

	imp, err := svc.Import(ctx, in)
	if err != nil || imp.App.ID != in.ID || len(imp.Notes) != 0 {
		t.Fatalf("import %+v %v", imp, err)
	}
	check("import", imp, in)
	if row, _ := svc.row(ctx, in.ID); row.KeyID.String != in.Key.ID {
		t.Fatalf("key id %s, want %s", row.KeyID.String, in.Key.ID)
	}
	if _, err := svc.Import(ctx, in); !errors.Is(err, ErrExists) || keys() != 1 {
		t.Fatalf("same name again: %v, keys %d", err, keys())
	}

	again := in
	again.Name = "shop2"
	imp, err = svc.Import(ctx, again)
	if err != nil || imp.App.ID == in.ID || len(imp.Notes) != 1 || keys() != 2 {
		t.Fatalf("taken ids: %+v %v, keys %d", imp, err, keys())
	}
	check("taken ids", imp, again)

	for name, mut := range map[string]func(*ImportApp){
		"no key":    func(a *ImportApp) { a.Key = nil },
		"empty key": func(a *ImportApp) { a.Key = &ImportKey{ID: uuid.Must(uuid.NewV7()).String()} },
		"no token": func(a *ImportApp) {
			a.Spec.Source.Auth, a.Spec.Source.URL, a.Token = "token", "https://github.com/acme/shop.git", ""
		},
		"no secret":    func(a *ImportApp) { a.WebhookSecret = "" },
		"bad name":     func(a *ImportApp) { a.Name = "Shop!" },
		"bad runtime":  func(a *ImportApp) { a.Spec.Run.Runtime = "docker@nobody" },
		"unknown auth": func(a *ImportApp) { a.Spec.Source.Auth = "ftp" },
	} {
		x := in
		x.Name, x.ID = "other", uuid.Must(uuid.NewV7()).String()
		mut(&x)
		if err := svc.CheckImport(ctx, x); err == nil {
			t.Fatalf("%s: check passed", name)
		}
		if _, err := svc.Import(ctx, x); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if n := keys(); n != 2 {
			t.Fatalf("%s: a refused import left a key (%d)", name, n)
		}
	}

	plain := in
	plain.Name, plain.ID, plain.PreviewPassword, plain.Paused = "plain", "{"+uuid.Must(uuid.NewV7()).String()+"}", "", false
	imp, err = svc.Import(ctx, plain)
	if err != nil || imp.App.Paused || imp.App.Spec.Preview.Enabled || len(imp.Notes) != 2 {
		t.Fatalf("no preview password: %+v %v", imp, err)
	}
	rows, _ := svc.deps.Store.Q.ListApps(ctx, store.LocalNode)
	if len(rows) != 3 {
		t.Fatalf("apps %d", len(rows))
	}
	if err := svc.CheckImport(ctx, plain); !errors.Is(err, ErrExists) {
		t.Fatalf("check of a taken name: %v", err)
	}

	var refs []SiteRef
	svc.deps.CheckSite = func(_ context.Context, ref SiteRef) error {
		refs = append(refs, ref)
		return invalid("name", "%s is reserved", ref.App)
	}
	site := in
	site.Name, site.ID = "panel", uuid.Must(uuid.NewV7()).String()
	if err := svc.CheckImport(ctx, site); !errors.Is(err, ErrInvalid) {
		t.Fatalf("check of a reserved site: %v", err)
	}
	if _, err := svc.Import(ctx, site); !errors.Is(err, ErrInvalid) || keys() != 3 {
		t.Fatalf("import of a reserved site: %v, keys %d", err, keys())
	}
	if len(refs) != 2 || refs[0].App != "panel" || refs[0].Domain != spec.Run.Domain {
		t.Fatalf("site checks %+v", refs)
	}
	site.Spec.Run.Domain = ""
	if _, err := svc.Import(ctx, site); err != nil || len(refs) != 2 {
		t.Fatalf("an app without a site was checked for one: %v %+v", err, refs)
	}
}

func TestImportGitHubApp(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	if _, err := svc.ImportGitHubApp(ctx, []byte("{")); err == nil {
		t.Fatal("broken settings accepted")
	}
	moved, err := svc.ImportGitHubApp(ctx, []byte(`{"id":7,"slug":"ingrest-old","name":"Ingrest old","pem":"pem-old","webhook_secret":"wh"}`))
	if err != nil || !moved {
		t.Fatalf("import: %v %v", moved, err)
	}
	g, err := svc.githubSecrets(ctx)
	if err != nil || g.ID != 7 || g.PEM != "pem-old" || g.WebhookSecret != "wh" {
		t.Fatalf("stored %+v %v", g, err)
	}
	moved, err = svc.ImportGitHubApp(ctx, []byte(`{"id":8,"slug":"other","pem":"pem-new"}`))
	if err != nil || moved {
		t.Fatalf("second import: %v %v", moved, err)
	}
	if g, _ := svc.githubSecrets(ctx); g.ID != 7 {
		t.Fatalf("the GitHub App of this panel was replaced: %+v", g)
	}
}
