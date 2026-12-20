package sites

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func exported(t *testing.T, c *confScene, id string) ImportSite {
	t.Helper()
	row, err := c.svc.st.Q.GetSite(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	files, err := c.svc.loadFiles(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	in := ImportSite{ID: row.ID, Name: row.Name, Type: Type(row.Type), Enabled: row.Enabled != 0, Spec: json.RawMessage(row.Spec), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if f, ok := files[id]; ok {
		in.File = &f
	}
	return in
}

func TestImportSites(t *testing.T) {
	from, to := newScene(t), newScene(t)
	save := t.TempDir()
	id := from.create(proxySite("shop", "shop.example.com"))
	const hand = "    # moved\n    gzip_vary on;\n"
	cfg := from.config(id)
	if _, err := from.svc.SetConf(from.ctx, id, strings.Replace(cfg.Content, "    server_name shop.example.com;\n", "    server_name shop.example.com;\n"+hand, 1), sudoOpts); err != nil {
		t.Fatal(err)
	}
	local := to.create(proxySite("blog", "blog.example.com"))
	localFile := func() SiteFile {
		t.Helper()
		files, err := to.svc.loadFiles(to.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return files[local]
	}
	localConf := localFile()

	check := func(step string, want ...string) {
		t.Helper()
		list, err := to.svc.List(to.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range list {
			names = append(names, s.Name)
		}
		if !slices.Equal(names, want) {
			t.Fatalf("%s: sites %v, want %v", step, names, want)
		}
		if got := localFile(); got != localConf {
			t.Fatalf("%s: the local site file changed:\n%s", step, got.Conf)
		}
	}

	in := exported(t, from, id)
	imp, err := to.svc.Import(to.ctx, in, save, sudoOpts)
	if err != nil || imp.ID != id || len(imp.Notes) != 0 {
		t.Fatalf("import %+v %v", imp, err)
	}
	check("import", "blog", "shop")
	if got := to.config(id).Content; !strings.Contains(got, hand) {
		t.Fatalf("hand edit lost:\n%s", got)
	}
	row, err := to.svc.st.Q.GetSite(to.ctx, id)
	if err != nil || !row.CreatedAt.Equal(in.CreatedAt) {
		t.Fatalf("row %+v %v", row, err)
	}

	if _, err := to.svc.Import(to.ctx, in, save, sudoOpts); !errors.Is(err, ErrImported) {
		t.Fatalf("second import: %v", err)
	}
	check("second import", "blog", "shop")

	other := in
	other.ID = uuid.Must(uuid.NewV7()).String()
	if _, err := to.svc.Import(to.ctx, other, save, sudoOpts); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("name taken: %v", err)
	}
	clash := exported(t, from, from.create(proxySite("clash", "blog.example.com")))
	if _, err := to.svc.Import(to.ctx, clash, save, sudoOpts); err == nil {
		t.Fatal("domain clash imported")
	}
	check("refusals", "blog", "shop")

	reserved := in
	reserved.Name = "ingrest-x"
	if _, err := to.svc.Import(to.ctx, reserved, save, sudoOpts); err == nil {
		t.Fatal("reserved name imported")
	}

	taken := exported(t, from, from.create(proxySite("twin", "twin.example.com")))
	taken.ID = local
	imp, err = to.svc.Import(to.ctx, taken, save, sudoOpts)
	if err != nil || imp.ID == local || len(imp.Notes) != 1 {
		t.Fatalf("taken id %+v %v", imp, err)
	}
	check("taken id", "blog", "shop", "twin")

	braced := exported(t, from, from.create(proxySite("braced", "braced.example.com")))
	braced.ID = "{" + braced.ID + "}"
	imp, err = to.svc.Import(to.ctx, braced, save, sudoOpts)
	if err != nil || imp.ID == braced.ID || len(imp.Notes) != 1 {
		t.Fatalf("braced id %+v %v", imp, err)
	}
	check("braced id", "blog", "braced", "shop", "twin")

	broken := exported(t, from, from.create(proxySite("broken", "broken.example.com")))
	broken.File.Conf = "server {\n"
	imp, err = to.svc.Import(to.ctx, broken, save, sudoOpts)
	if err != nil || len(imp.Notes) != 1 || !strings.Contains(imp.Notes[0], "fresh") {
		t.Fatalf("broken file %+v %v", imp, err)
	}
	if b, err := os.ReadFile(filepath.Join(save, "broken.conf")); err != nil || string(b) != "server {\n" {
		t.Fatalf("saved conf %q %v", b, err)
	}
	if got := to.config(imp.ID).Content; !strings.Contains(got, "server_name broken.example.com;") {
		t.Fatalf("fresh conf:\n%s", got)
	}
	check("broken file", "blog", "braced", "broken", "shop", "twin")

	edited := exported(t, from, from.create(proxySite("edited", "edited.example.com")))
	edited.File.Conf = strings.Replace(edited.File.Conf, "    server_name edited.example.com;\n", "    server_name edited.example.com;\n    client_max_body_size 20m;\n", 1)
	imp, err = to.svc.Import(to.ctx, edited, save, sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := to.svc.Get(to.ctx, imp.ID); err != nil || got.Spec.MaxBodySize != "20m" {
		t.Fatalf("hand edit not read into the settings: %+v %v", got, err)
	}
	check("edited file", "blog", "braced", "broken", "edited", "shop", "twin")

	bad := exported(t, from, from.create(proxySite("bad", "bad.example.com")))
	bad.Spec = json.RawMessage(`{"domains":["bad.example.com"],"proxy":{"upstream":"nope"}}`)
	if _, err := to.svc.Import(to.ctx, bad, save, sudoOpts); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid spec: %v", err)
	}
	check("invalid spec", "blog", "braced", "broken", "edited", "shop", "twin")
	if n, err := to.svc.st.Q.ListSites(to.ctx, store.LocalNode); err != nil || len(n) != 6 {
		t.Fatalf("rows %d %v", len(n), err)
	}
}

func TestImportFitsHost(t *testing.T) {
	c := newScene(t)
	if _, _, err := c.svc.edge.UpdateSettings(c.ctx, func(s *edge.Settings) { s.Modules = []string{"brotli"} }, edge.Meta{Actor: "test"}); err != nil {
		t.Fatal(err)
	}
	site := proxySite("fit", "fit.example.com")
	site.Spec.Listen = []string{"127.0.0.1", "192.0.2.10"}
	site.Spec.Cache = &Cache{Zone: "big"}
	site.Spec.Algorithms = []string{"gzip", "zstd"}
	notes, err := c.svc.fitHost(c.ctx, &site)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(site.Spec.Listen, []string{"127.0.0.1"}) || site.Spec.Cache.Zone != "" || !slices.Equal(site.Spec.Algorithms, []string{"gzip"}) || len(notes) != 3 {
		t.Fatalf("fixed %+v notes %q", site.Spec, notes)
	}
	only := proxySite("far", "far.example.com")
	only.Spec.Listen = []string{"192.0.2.10"}
	if _, err := c.svc.fitHost(c.ctx, &only); err == nil {
		t.Fatal("a site bound only to a missing address passed")
	}
}
