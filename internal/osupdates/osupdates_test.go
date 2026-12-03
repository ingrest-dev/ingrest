package osupdates

import (
	"context"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type fakeRunner struct{ calls []string }

func (f *fakeRunner) LookPath(name string) bool { return name == "apt-get" }

func (f *fakeRunner) Exists(string) bool { return true }

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name)
	if name == "apt" {
		return []byte("Listing...\nbash/stable-security 5.2.37-2+deb13u1 amd64 [upgradable from: 5.2.37-2]\ncurl/stable 8.14.1-3 amd64 [upgradable from: 8.14.1-2]\n"), nil
	}
	return nil, nil
}

func TestParseApt(t *testing.T) {
	list := ParseApt([]byte("Listing...\nbash/stable-security 5.2.37-2+deb13u1 amd64 [upgradable from: 5.2.37-2]\nlibc6/noble-updates,noble-security 2.39-0ubuntu8.4 amd64 [upgradable from: 2.39-0ubuntu8.3]\n"))
	if len(list) != 2 || list[0].Name != "bash" || !list[0].Security || list[0].From != "5.2.37-2" || list[0].Version != "5.2.37-2+deb13u1" || !list[1].Security {
		t.Fatalf("%+v", list)
	}
}

func TestParseDnf(t *testing.T) {
	out := []byte("\nkernel.x86_64    6.12.0-55.el10   baseos\nopenssl-libs.x86_64   1:3.2.2-16.el10   baseos\nObsoleting Packages\n")
	sec := []byte("RHSA-2025:1 Important/Sec. openssl-libs-1:3.2.2-16.el10.x86_64\n")
	list := ParseDnf(out, sec)
	if len(list) != 2 || list[0].Name != "kernel" || list[0].Security || list[1].Name != "openssl-libs" || !list[1].Security {
		t.Fatalf("%+v", list)
	}
}

func TestCheck(t *testing.T) {
	st := storetest.Open(t)
	changed := 0
	s := NewService(st, &fakeRunner{}, func() { changed++ })
	res, err := s.Check(t.Context())
	if err != nil || res.Manager != "apt" || res.Total != 2 || res.Security != 1 || res.CheckedAt == nil || !res.RebootRequired || changed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	again, err := s.Status(t.Context())
	if err != nil || again.Total != 2 || again.Packages[1].Name != "curl" {
		t.Fatalf("%+v %v", again, err)
	}
}
