package sites

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type certSet struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (c *certSet) has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[id]
}

func (c *certSet) drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.ids, id)
}

func (c *certSet) Files(id string) (string, string, bool) {
	return "/x/certs/" + id + "/fullchain.pem", "/x/certs/" + id + "/privkey.pem", c.has(id)
}

func (c *certSet) Exists(_ context.Context, id string) (bool, error) { return c.has(id), nil }

const (
	certA = "01a00000-0000-7000-8000-00000000000a"
	certB = "01a00000-0000-7000-8000-00000000000b"
)

func tlsSite(name, domain, cert string) Site {
	s := proxySite(name, domain)
	s.Spec.TLS = &TLS{Certificate: cert}
	return s
}

func TestRollbackSurvivesDeletedCertificates(t *testing.T) {
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	m := edge.NewManager(testPaths(root), st, nil, testHost{})
	if err := m.AllowQUIC(t.Context()); err != nil {
		t.Fatal(err)
	}
	certs := &certSet{ids: map[string]bool{testCert: true, certA: true, certB: true}}
	svc := NewService(st, m, certs)
	ctx := t.Context()

	names := func() []string {
		t.Helper()
		list, err := svc.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range list {
			out = append(out, s.Name)
		}
		slices.Sort(out)
		return out
	}
	snapshotNames := func(version string) []string {
		t.Helper()
		v, err := m.Version(ctx, version)
		if err != nil {
			t.Fatal(err)
		}
		var snap []snapSite
		if err := json.Unmarshal([]byte(v.Snapshot), &snap); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range snap {
			out = append(out, s.Name)
		}
		slices.Sort(out)
		return out
	}

	keep, err := svc.Create(ctx, proxySite("keep", "keep.test"), sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := svc.Create(ctx, tlsSite("gone", "gone.test", certA), sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := svc.Create(ctx, tlsSite("moved", "moved.test", certB), sudoOpts)
	if err != nil {
		t.Fatal(err)
	}
	withAll := moved.Version

	g := gone.Site
	g.Enabled = false
	off, err := svc.Update(ctx, g.ID, *g, plainOpts)
	if err != nil {
		t.Fatal(err)
	}
	del, err := svc.Delete(ctx, g.ID, plainOpts)
	if err != nil {
		t.Fatal(err)
	}
	if del.Version != off.Version {
		t.Fatalf("deleting a disabled site changed the files: %s -> %s", off.Version, del.Version)
	}
	if got := snapshotNames(del.Version); !slices.Equal(got, []string{"keep", "moved"}) {
		t.Fatalf("current version snapshot after delete = %v", got)
	}
	certs.drop(certA)

	mv := moved.Site
	mv.Spec.TLS = &TLS{Certificate: testCert}
	if _, err := svc.Update(ctx, mv.ID, *mv, plainOpts); err != nil {
		t.Fatal(err)
	}
	certs.drop(certB)

	dry, err := svc.Rollback(ctx, del.Version, Options{Actor: "test", Sudo: true, DryRun: true})
	if err != nil {
		t.Fatalf("dry run to the version before the cert change: %v", err)
	}
	if !slices.ContainsFunc(dry.Notes, func(n string) bool { return strings.Contains(n, "moved keeps its current settings") }) {
		t.Fatalf("notes = %v", dry.Notes)
	}
	if got := names(); !slices.Equal(got, []string{"keep", "moved"}) {
		t.Fatalf("dry run changed sites: %v", got)
	}

	dry, err = svc.Rollback(ctx, withAll, Options{Actor: "test", Sudo: true, DryRun: true})
	if err != nil {
		t.Fatalf("dry run to the version with the deleted site: %v", err)
	}
	if !slices.ContainsFunc(dry.Notes, func(n string) bool { return strings.Contains(n, "gone is not restored") }) {
		t.Fatalf("notes = %v", dry.Notes)
	}

	if _, err := svc.Rollback(ctx, withAll, sudoOpts); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"keep", "moved"}) {
		t.Fatalf("sites after rollback = %v", got)
	}
	cur, err := svc.Get(ctx, mv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Spec.TLS == nil || cur.Spec.TLS.Certificate != testCert {
		t.Fatalf("moved lost its current certificate: %+v", cur.Spec.TLS)
	}
	if _, err := svc.Get(ctx, keep.Site.ID); err != nil {
		t.Fatal(err)
	}
}
