package geoip

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/geoip/mmdbtest"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func countryDB() []byte {
	return mmdbtest.Country(map[string]string{"203.0.113.0/24": "NL", "198.51.100.0/25": "XA", "198.51.100.128/25": "XA"})
}

func asnDB() []byte {
	return mmdbtest.ASN(map[string]mmdbtest.AS{"203.0.113.0/24": {Number: 64500, Org: "Example Net"}})
}

func newService(t *testing.T) (*Service, *jobs.Runner) {
	t.Helper()
	root := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(root, "db"))
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	runner := jobs.NewRunner(st, events.NewBroker(), 1)
	s := NewService(st, box, runner, filepath.Join(root, "geoip"))
	s.now = func() time.Time { return time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC) }
	ctx, cancel := context.WithCancel(context.Background())
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})
	return s, runner
}

func gz(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tarball(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range []struct {
		name string
		body []byte
	}{{"GeoLite2/COPYRIGHT.txt", []byte("c")}, {"GeoLite2/" + name, data}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return gz(t, b.Bytes())
}

func wait(t *testing.T, runner *jobs.Runner, id string) *jobs.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, err := runner.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Done() {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return nil
}

func TestUpdateFromIPLocationDB(t *testing.T) {
	s, runner := newService(t)
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		switch r.URL.Path {
		case "/user-country.mmdb":
			_, _ = w.Write(countryDB())
		case "/origin-asn.mmdb":
			_, _ = w.Write(asnDB())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.freeURL = srv.URL
	updated := 0
	s.OnUpdate(func(context.Context) error { updated++; return nil })

	id, err := s.Submit(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := wait(t, runner, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %s: %s", j.Status, j.Error)
	}
	if updated != 1 {
		t.Fatalf("onUpdate called %d times", updated)
	}
	if len(hits) != 2 {
		t.Fatalf("requests: %v", hits)
	}
	info := s.Lookup(netip.MustParseAddr("203.0.113.9"))
	if info.Country != "NL" || info.ASN != 64500 || info.Org != "Example Net" {
		t.Fatalf("lookup: %+v", info)
	}
	if got := s.Lookup(netip.MustParseAddr("::ffff:198.51.100.200")); got.Country != "XA" || got.ASN != 0 {
		t.Fatalf("mapped lookup: %+v", got)
	}
	st, err := s.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.LastError != "" || st.LastAttempt == nil || !st.Databases[0].Present || st.Databases[1].Type == "" {
		t.Fatalf("status: %+v", st)
	}
	entries, _ := os.ReadDir(s.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".download") {
			t.Fatalf("leftover %s", e.Name())
		}
	}
}

func TestOldProviderFilesAreReplaced(t *testing.T) {
	s, _ := newService(t)
	ctx := t.Context()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range Editions {
		if err := os.WriteFile(filepath.Join(s.dir, e.File), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		fresh := s.now()
		if err := os.Chtimes(filepath.Join(s.dir, e.File), fresh, fresh); err != nil {
			t.Fatal(err)
		}
	}
	s.saveState(ctx, state{LastAttempt: s.now().Add(-2 * time.Hour), Installed: "dbip"})
	if !s.due(ctx) {
		t.Fatal("files of the old provider must be replaced at the next check")
	}
	s.saveState(ctx, state{LastAttempt: s.now().Add(-2 * time.Hour), Installed: ProviderFree})
	if s.due(ctx) {
		t.Fatal("fresh files of the current provider are not due")
	}
}

func TestSettingsRefuseTheOldProvider(t *testing.T) {
	s, _ := newService(t)
	var fe *fielderr.Error
	if err := s.SaveSettings(t.Context(), SettingsInput{Provider: "dbip"}); !errors.As(err, &fe) || fe.Field != "provider" {
		t.Fatalf("dbip: %v", err)
	}
}

func TestUpdateMaxMind(t *testing.T) {
	s, runner := newService(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "12345" || pass != "secret_key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/GeoLite2-Country/download":
			_, _ = w.Write(tarball(t, "GeoLite2-Country.mmdb", countryDB()))
		case "/GeoLite2-ASN/download":
			_, _ = w.Write(tarball(t, "GeoLite2-ASN.mmdb", asnDB()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.mmURL = srv.URL

	key := "wrong_key"
	if err := s.SaveSettings(t.Context(), SettingsInput{Provider: ProviderMaxMind, AccountID: "12345", LicenseKey: &key}); err != nil {
		t.Fatal(err)
	}
	id, err := s.Submit(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := wait(t, runner, id); j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "license key") {
		t.Fatalf("job %s: %s", j.Status, j.Error)
	}
	if st, _ := s.Status(t.Context()); st.LastError == "" || st.Databases[0].Present {
		t.Fatalf("status after failure: %+v", st)
	}

	key = "secret_key"
	if err := s.SaveSettings(t.Context(), SettingsInput{Provider: ProviderMaxMind, AccountID: "12345", LicenseKey: &key, AutoUpdate: true}); err != nil {
		t.Fatal(err)
	}
	id, err = s.Submit(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if j := wait(t, runner, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %s: %s", j.Status, j.Error)
	}
	if info := s.Lookup(netip.MustParseAddr("203.0.113.1")); info.Country != "NL" || info.ASN != 64500 {
		t.Fatalf("lookup: %+v", info)
	}
}

func TestSettingsValidation(t *testing.T) {
	s, _ := newService(t)
	ctx := t.Context()
	var fe *fielderr.Error
	if err := s.SaveSettings(ctx, SettingsInput{Provider: "nope"}); !errors.As(err, &fe) || fe.Field != "provider" {
		t.Fatalf("provider: %v", err)
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderMaxMind, AccountID: "abc"}); !errors.As(err, &fe) || fe.Field != "account_id" {
		t.Fatalf("account: %v", err)
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderMaxMind, AccountID: "1"}); !errors.As(err, &fe) || fe.Field != "license_key" {
		t.Fatalf("missing key: %v", err)
	}
	key := "abcdef123"
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderMaxMind, AccountID: "1", LicenseKey: &key}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderMaxMind, AccountID: "2", AutoUpdate: true}); err != nil {
		t.Fatalf("keeping the stored key: %v", err)
	}
	st, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.HasLicenseKey || st.AccountID != "2" {
		t.Fatalf("status: %+v", st)
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderOff}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(ctx); st.HasLicenseKey {
		t.Fatal("license key kept after switching provider")
	}
	if _, err := s.Submit(ctx, "admin"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("submit while off: %v", err)
	}
}

func TestVerifyRejectsWrongEdition(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.mmdb")
	if err := os.WriteFile(path, countryDB(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := verify(path, "asn"); err == nil {
		t.Fatal("country database accepted as asn")
	}
	if _, err := verify(path, "country"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := verify(path, "country"); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestCountryNetworks(t *testing.T) {
	s, _ := newService(t)
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "country.mmdb"), countryDB(), 0o644); err != nil {
		t.Fatal(err)
	}
	s.reload()
	nets, err := s.CountryNetworks([]string{"xa"})
	if err != nil {
		t.Fatal(err)
	}
	got := nets["XA"]
	if len(got) != 2 || got[0].String() != "198.51.100.0/25" || got[1].String() != "198.51.100.128/25" || len(nets) != 1 {
		t.Fatalf("networks: %v", nets)
	}
}

func TestASNNetworks(t *testing.T) {
	s, _ := newService(t)
	if _, err := s.ASNNetworks([]uint32{64500}); err == nil {
		t.Fatal("no database, no error")
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db := mmdbtest.ASN(map[string]mmdbtest.AS{
		"198.51.100.0/24": {Number: 64500, Org: "a"},
		"203.0.113.0/24":  {Number: 64501, Org: "b"},
	})
	if err := os.WriteFile(filepath.Join(s.dir, "asn.mmdb"), db, 0o644); err != nil {
		t.Fatal(err)
	}
	s.reload()
	nets, err := s.ASNNetworks([]uint32{64500})
	if err != nil {
		t.Fatal(err)
	}
	if got := nets[64500]; len(got) != 1 || len(nets) != 1 || got[0].String() != "198.51.100.0/24" {
		t.Fatalf("networks: %v", nets)
	}
}

func TestNetworksFollowTheDatabase(t *testing.T) {
	s, _ := newService(t)
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	install := func(records map[string]string) {
		t.Helper()
		tmp := filepath.Join(s.dir, "next")
		if err := os.WriteFile(tmp, mmdbtest.Country(records), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(s.dir, "country.mmdb")); err != nil {
			t.Fatal(err)
		}
		s.reload()
	}
	check := func(step string, codes []string, want map[string][]string) {
		t.Helper()
		for range 2 {
			nets, err := s.CountryNetworks(codes)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			got := map[string][]string{}
			for code, list := range nets {
				for i, p := range list {
					got[code] = append(got[code], p.String())
					list[i] = netip.Prefix{}
				}
				nets[code] = nil
			}
			if !maps.EqualFunc(got, want, slices.Equal) {
				t.Fatalf("%s: got %v, want %v", step, got, want)
			}
		}
	}
	install(map[string]string{"198.51.100.0/24": "XA", "203.0.113.0/24": "XB"})
	check("one country", []string{"XA"}, map[string][]string{"XA": {"198.51.100.0/24"}})
	check("one more", []string{"xa", "XB", "XC"}, map[string][]string{"XA": {"198.51.100.0/24"}, "XB": {"203.0.113.0/24"}})
	check("fewer again", []string{"XB"}, map[string][]string{"XB": {"203.0.113.0/24"}})
	check("none", nil, map[string][]string{})
	install(map[string]string{"198.51.100.0/24": "XC", "192.0.2.0/24": "XA"})
	check("new database", []string{"XA", "XB", "XC"}, map[string][]string{"XA": {"192.0.2.0/24"}, "XC": {"198.51.100.0/24"}})
}

func TestDue(t *testing.T) {
	s, _ := newService(t)
	ctx := t.Context()
	if !s.due(ctx) {
		t.Fatal("missing databases should be due")
	}
	s.saveState(ctx, state{LastAttempt: s.now().Add(-2 * time.Hour), LastError: "boom"})
	if s.due(ctx) {
		t.Fatal("retry before backoff")
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderFree, AutoUpdate: false}); err != nil {
		t.Fatal(err)
	}
	s.saveState(ctx, state{})
	if s.due(ctx) {
		t.Fatal("auto update disabled")
	}
}

func staged(t *testing.T, s *Service, name string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(s.staging, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.staging, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func installWith(t *testing.T, s *Service, runner *jobs.Runner, name, path string) *jobs.Job {
	t.Helper()
	id, err := s.Install(t.Context(), name, path, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return wait(t, runner, id)
}

func leftovers(t *testing.T, s *Service) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(s.dir, ".*"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestOwnDatabaseSequence(t *testing.T) {
	s, runner := newService(t)
	s.staging = filepath.Join(t.TempDir(), "staging")
	ctx := t.Context()
	notified := 0
	s.OnUpdate(func(context.Context) error { notified++; return nil })
	addr := netip.MustParseAddr("203.0.113.9")

	if _, err := s.Install(ctx, "country", staged(t, s, "c.mmdb", countryDB()), "admin"); !errors.Is(err, ErrNotOwn) {
		t.Fatalf("install while downloading: %v", err)
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderCustom, AutoUpdate: true}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Provider != ProviderCustom || st.UploadDir != s.staging {
		t.Fatalf("status: %+v", st)
	}
	if _, err := s.Submit(ctx, "admin"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("download with own files: %v", err)
	}
	if s.due(ctx) {
		t.Fatal("own files must never be replaced on schedule")
	}

	var fe *fielderr.Error
	for _, bad := range []struct{ name, path, field string }{
		{"city", s.staging + "/c.mmdb", "name"},
		{"country", "c.mmdb", "path"},
		{"country", s.staging + "/missing", "path"},
		{"country", s.staging, "path"},
	} {
		if _, err := s.Install(ctx, bad.name, bad.path, "admin"); !errors.As(err, &fe) || fe.Field != bad.field {
			t.Fatalf("%s %s: %v", bad.name, bad.path, err)
		}
	}
	link := filepath.Join(s.staging, "link")
	if err := os.Symlink(s.staging+"/c.mmdb", link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(ctx, "country", link, "admin"); !errors.As(err, &fe) || fe.Field != "path" {
		t.Fatalf("symlink: %v", err)
	}

	path := s.staging + "/c.mmdb"
	if j := installWith(t, s, runner, "country", path); j.Status != jobs.StatusSucceeded {
		t.Fatalf("install: %+v", j)
	}
	if got := s.Lookup(addr).Country; got != "NL" {
		t.Fatalf("lookup after install: %q", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("staged file kept: %v", err)
	}
	if fi, err := os.Stat(s.Path("country")); err != nil || fi.Mode().Perm() != fileMode {
		t.Fatalf("installed file: %v %v", fi, err)
	}
	if notified != 1 {
		t.Fatalf("consumers notified %d times", notified)
	}

	for name, data := range map[string][]byte{
		"garbage":     []byte("garbage"),
		"asn":         asnDB(),
		"flat":        mmdbtest.Build("Custom", []mmdbtest.Record{{Prefix: "203.0.113.0/24", Data: map[string]any{"country": "DE"}}}),
		"other field": mmdbtest.Build("Custom", []mmdbtest.Record{{Prefix: "203.0.113.0/24", Data: map[string]any{"country_code": "DE"}}}),
		"lower case":  mmdbtest.Build("Custom", []mmdbtest.Record{{Prefix: "203.0.113.0/24", Data: map[string]any{"country": map[string]any{"iso_code": "de"}}}}),
	} {
		path := staged(t, s, "bad.mmdb", data)
		if j := installWith(t, s, runner, "country", path); j.Status != jobs.StatusFailed {
			t.Fatalf("%s accepted: %+v", name, j)
		}
		if got := s.Lookup(addr).Country; got != "NL" {
			t.Fatalf("%s changed the lookup: %q", name, got)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: staged file kept", name)
		}
		if left := leftovers(t, s); len(left) != 0 {
			t.Fatalf("%s left %v", name, left)
		}
	}
	if notified != 1 {
		t.Fatalf("a refused file notified consumers: %d", notified)
	}

	outside := filepath.Join(t.TempDir(), "mine.mmdb")
	own := mmdbtest.Country(map[string]string{"203.0.113.0/24": "XX"})
	if err := os.WriteFile(outside, own, 0o600); err != nil {
		t.Fatal(err)
	}
	if j := installWith(t, s, runner, "country", outside); j.Status != jobs.StatusSucceeded {
		t.Fatalf("install from a path: %+v", j)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("a file outside the upload folder was removed: %v", err)
	}
	if got := s.Lookup(addr).Country; got != "XX" {
		t.Fatalf("replaced lookup: %q", got)
	}
	if j := installWith(t, s, runner, "asn", staged(t, s, "a.mmdb", asnDB())); j.Status != jobs.StatusSucceeded {
		t.Fatalf("asn: %+v", j)
	}
	if got := s.Lookup(addr); got.ASN != 64500 || got.Country != "XX" {
		t.Fatalf("both: %+v", got)
	}

	s.now = func() time.Time { return time.Date(2026, 10, 2, 2, 0, 0, 0, time.UTC) }
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderFree, AutoUpdate: true}); err != nil {
		t.Fatal(err)
	}
	if !s.due(ctx) {
		t.Fatal("fresh own files must not outlive the switch back to a provider")
	}
	if st, _ := s.Status(ctx); st.UploadDir != "" {
		t.Fatalf("upload dir after the switch: %q", st.UploadDir)
	}
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderCustom}); err != nil {
		t.Fatal(err)
	}
	if got := s.Lookup(addr).Country; got != "XX" {
		t.Fatalf("switching the source changed the data: %q", got)
	}
}

func TestSweepClearsInterruptedInstall(t *testing.T) {
	s, _ := newService(t)
	s.staging = filepath.Join(t.TempDir(), "staging")
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(s.dir, "country.mmdb")
	for _, name := range []string{keep, filepath.Join(s.dir, ".install-1"), filepath.Join(s.dir, ".download-1")} {
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := staged(t, s, "u.mmdb", []byte("x"))
	s.sweep()
	if left := leftovers(t, s); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("staged file kept")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("installed database removed")
	}
}

func TestNextDownloadMatchesDue(t *testing.T) {
	s, _ := newService(t)
	ctx := t.Context()
	now := s.now()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := func(age time.Duration) {
		t.Helper()
		for _, e := range Editions {
			p := filepath.Join(s.dir, e.File)
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
				t.Fatal(err)
			}
		}
	}
	agree := func(step string, wantDue bool) {
		t.Helper()
		due := s.due(ctx)
		next := s.nextDownload(ctx)
		shown := next != nil && !next.After(s.now())
		if due != wantDue || shown != due {
			t.Fatalf("%s: due %v (want %v), next %v", step, due, wantDue, next)
		}
	}
	agree("missing files", true)
	s.saveState(ctx, state{LastAttempt: now.Add(-10 * time.Minute), LastError: "boom"})
	agree("missing files, failed just now", false)
	if next := s.nextDownload(ctx); next == nil || next.Before(now.Add(retryAfter-time.Hour)) {
		t.Fatalf("failed just now: next %v", next)
	}
	s.saveState(ctx, state{LastAttempt: now.Add(-retryAfter - time.Minute), LastError: "boom"})
	agree("missing files, backoff over", true)
	files(time.Hour)
	s.saveState(ctx, state{LastAttempt: now.Add(-2 * time.Hour), Installed: ProviderFree})
	agree("fresh files", false)
	files(19 * time.Hour)
	s.saveState(ctx, state{LastAttempt: now.Add(-20 * time.Hour), Installed: ProviderFree})
	agree("19-hour-old free files", false)
	s.saveState(ctx, state{LastAttempt: now.Add(-2 * time.Hour), Installed: "dbip"})
	agree("old provider", true)
	s.saveState(ctx, state{LastAttempt: now.Add(-10 * time.Minute), Installed: "dbip"})
	agree("old provider, tried just now", false)
	files(maxAge[ProviderFree] + time.Hour)
	s.saveState(ctx, state{LastAttempt: now.Add(-2 * time.Hour), Installed: ProviderFree})
	agree("stale files", true)
	s.saveState(ctx, state{LastAttempt: now.Add(-10 * time.Minute), Installed: ProviderFree})
	agree("stale files, tried just now", false)
}

func TestDownloadAgePerProvider(t *testing.T) {
	s, _ := newService(t)
	ctx := t.Context()
	now := s.now()
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	age := func(d time.Duration) {
		t.Helper()
		for _, e := range Editions {
			p := filepath.Join(s.dir, e.File)
			if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, now.Add(-d), now.Add(-d)); err != nil {
				t.Fatal(err)
			}
		}
	}
	key := "abcdef_123456"
	steps := []struct {
		provider string
		age      time.Duration
		due      bool
		next     time.Duration
	}{
		{ProviderFree, 2 * time.Hour, false, 18 * time.Hour},
		{ProviderFree, 19 * time.Hour, false, time.Hour},
		{ProviderFree, 21 * time.Hour, true, 0},
		{ProviderFree, 24 * time.Hour, true, 0},
		{ProviderMaxMind, 25 * time.Hour, false, 47 * time.Hour},
		{ProviderMaxMind, 71 * time.Hour, false, time.Hour},
		{ProviderMaxMind, 73 * time.Hour, true, 0},
		{ProviderFree, 19 * time.Hour, false, time.Hour},
		{ProviderFree, 73 * time.Hour, true, 0},
	}
	for _, st := range steps {
		in := SettingsInput{Provider: st.provider, AutoUpdate: true}
		if st.provider == ProviderMaxMind {
			in.AccountID, in.LicenseKey = "123456", &key
		}
		if err := s.SaveSettings(ctx, in); err != nil {
			t.Fatal(err)
		}
		age(st.age)
		s.saveState(ctx, state{LastAttempt: now.Add(-st.age), Installed: st.provider})
		if got := s.due(ctx); got != st.due {
			t.Fatalf("%s at %v: due %v, want %v", st.provider, st.age, got, st.due)
		}
		next := s.nextDownload(ctx)
		want := now.Add(st.next)
		if st.next == 0 {
			want = now.Add(-st.age).Add(maxAge[st.provider])
		}
		if next == nil || !next.Equal(want) {
			t.Fatalf("%s at %v: next %v, want %v", st.provider, st.age, next, want)
		}
	}
}

func TestUploadFolderIsPrivate(t *testing.T) {
	s, _ := newService(t)
	s.staging = filepath.Join(t.TempDir(), "staging")
	ctx := t.Context()
	if err := s.SaveSettings(ctx, SettingsInput{Provider: ProviderCustom}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.staging, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.staging, 0o777); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(s.staging, "country.mmdb")
	if err := os.WriteFile(planted, []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		st, err := s.Status(ctx)
		if err != nil || st.UploadDir != s.staging {
			t.Fatalf("status %+v %v", st, err)
		}
		fi, err := os.Lstat(s.staging)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("upload folder %v %v", fi.Mode(), err)
		}
		if _, err := os.Lstat(planted); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a file planted before the folder was made private survived: %v", err)
		}
	}
	if err := os.RemoveAll(s.staging); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), s.staging); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Status(ctx); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(s.staging); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("a symlinked upload folder kept: %v %v", fi, err)
	}
}
