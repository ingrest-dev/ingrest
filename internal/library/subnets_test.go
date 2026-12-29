package library

import (
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/stacks"
)

const subnetApp = `slug: net
name: Net
version: "%v"
category: other
description: d
params:
  type: object
  properties:
    SUBNET:
      type: string
      title: Subnet
      default: 172.30.0.0/16
compose: |
  services:
    a:
      image: nginx:%v
      networks: [n]
  networks:
    n:
      ipam:
        config:
          - subnet: %s
`

func subnetManifest(version, subnet string) string {
	return strings.NewReplacer("%v", version, "%s", subnet).Replace(subnetApp)
}

func TestManifestSubnets(t *testing.T) {
	for subnet, ok := range map[string]bool{
		"172.30.0.0/16": true, "192.168.1.0/24": true, "fd00:1::/64": true, "${SUBNET}": true,
		"203.0.113.0/24": false, "2001:db8::/64": false, "0.0.0.0/0": false,
	} {
		m, err := ParseManifest([]byte(subnetManifest("1.0", subnet)))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(t.Context(), false); (err == nil) != ok {
			t.Errorf("%s: %v", subnet, err)
		}
	}
}

func TestInstalledSubnetSequence(t *testing.T) {
	e := newEnv(t)
	ctx := t.Context()
	log := &testLog{}
	save := func(raw string, ok bool) {
		t.Helper()
		if _, err := e.svc.SaveLocalApp(ctx, raw, true); (err == nil) != ok {
			t.Fatalf("save: %v", err)
		}
	}
	const public, private = "203.0.113.0/24", "172.30.0.0/16"
	save(subnetManifest("1.0", public), false)
	save(subnetManifest("1.0", "${SUBNET}"), true)

	in := LibraryInstallInput{Catalog: CatalogLocal, Slug: "net", Name: "net1", Params: map[string]any{"SUBNET": public}}
	if _, err := e.svc.Plan(ctx, in); err == nil || !strings.Contains(err.Error(), public) {
		t.Fatalf("plan with a public subnet: %v", err)
	}
	_, refused, err := e.svc.Install(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunInstall(ctx, log, "admin", refused); err == nil || !strings.Contains(err.Error(), public) || len(e.st.bundles) != 0 {
		t.Fatalf("install with a public subnet: %v, stacks %v", err, e.st.bundles)
	}
	in.Name, in.Params = "net2", nil
	_, jp, err := e.svc.Install(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RunInstall(ctx, log, "admin", jp); err != nil {
		t.Fatal(err)
	}
	list, err := e.svc.Installs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(l LibraryInstall) bool { return l.Name == "net2" })
	if i < 0 {
		t.Fatalf("installs %+v", list)
	}
	id := list[i].ID
	state := func(step, version, subnet string) {
		t.Helper()
		cur, err := e.svc.Installed(ctx, id)
		if err != nil || cur.Version != version || cur.Status != StatusInstalled {
			t.Fatalf("%s: %+v %v", step, cur, err)
		}
		if f := e.st.files("stack-net2"); !strings.Contains(f.Compose+f.Env, subnet) {
			t.Fatalf("%s: files without %s: %+v", step, subnet, f)
		}
	}
	change := func(step, mode string, cfg *LibraryConfigure, ok bool) {
		t.Helper()
		_, jp, err := e.svc.PrepareChange(ctx, id, mode, cfg, false)
		if err == nil {
			err = e.svc.RunChange(ctx, log, "admin", jp)
		}
		if (err == nil) != ok {
			t.Fatalf("%s: %v", step, err)
		}
	}
	state("install", "1.0", private)
	change("public parameter", "configure", &LibraryConfigure{Params: map[string]any{"SUBNET": public}}, false)
	state("refused parameter", "1.0", private)

	old := subnetManifest("1.0", public)
	if _, err := e.svc.deps.Store.DB.ExecContext(ctx, "UPDATE library_installs SET manifest = ? WHERE id = ?", old, id); err != nil {
		t.Fatal(err)
	}
	running := e.st.files("stack-net2")
	running.Compose = strings.ReplaceAll(running.Compose, "${SUBNET}", public)
	e.st.bundles["stack-net2"] = stacks.Simple(running)
	state("installed by an older panel", "1.0", public)
	change("configure what runs", "configure", &LibraryConfigure{Params: map[string]any{"SUBNET": private}}, true)
	state("configure what runs", "1.0", public)
	save(subnetManifest("1.1", private), true)
	change("upgrade", "upgrade", nil, true)
	state("upgrade", "1.1", private)
	change("rollback", "rollback", nil, true)
	state("rollback", "1.0", public)
	change("upgrade again", "upgrade", nil, true)
	state("upgrade again", "1.1", private)
}
