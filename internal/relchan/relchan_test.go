package relchan

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/minisign"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.5.0", "0.4.9", true},
		{"v0.5.0", "0.5.0", false},
		{"0.5.0", "0.5.0-rc.1", true},
		{"0.5.0-rc.2", "0.5.0-rc.1", true},
		{"0.5.0-rc.10", "0.5.0-rc.9", true},
		{"0.5.0-rc.9", "0.5.0-rc.10", false},
		{"0.5.0-rc.1.1", "0.5.0-rc.1", true},
		{"0.5.0-rc.1", "0.5.0-1", true},
		{"0.5.0-rc.1", "0.5.0-rc.1.1", false},
		{"0.5.0-rc.01", "0.5.0-rc.1", false},
		{"0.5.0-rc.1", "0.5.0-rc.01", false},
		{"0.4.0", "0.5.0", false},
		{"0.5.0", "3605f1d-dirty", true},
		{"latest", "0.1.0", false},
		{"0.1.1-dev.5.g07a21ad6", "0.1.0", true},
		{"0.1.1", "0.1.1-dev.5.g07a21ad6", true},
		{"0.1.1-dev.12.gabc", "0.1.1-dev.5.gabc", true},
		{"0.1.1-dev.5.gabc.dirty", "0.1.1-dev.5.gabc", true},
		{"0.2.0-beta.2", "0.2.0-beta.1.dev.3.gabc", true},
		{"0.2.0-beta.1.dev.3.gabc", "0.2.0-beta.1", true},
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestFetchVerifies(t *testing.T) {
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := minisign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"channel":"stable"}`)
	sig := sec.Sign(body, "file:stable.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable.json":
			_, _ = w.Write(body)
		case "/stable.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/tampered.json":
			_, _ = w.Write(append(body, ' '))
		case "/tampered.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/beta.json":
			_, _ = w.Write(body)
		case "/beta.json.minisig":
			_, _ = w.Write([]byte(sig))
		case "/edge.json":
			_, _ = w.Write(body)
		case "/edge.json.minisig":
			_, _ = w.Write([]byte(sec.Sign(body, "file:edge.json version:1.31.8.1")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	got, err := Fetch(t.Context(), srv.Client(), pub, srv.URL, "stable.json")
	if err != nil || string(got) != string(body) {
		t.Fatalf("Fetch = %q, %v", got, err)
	}
	if _, err := Fetch(t.Context(), srv.Client(), otherPub, srv.URL, "stable.json"); err == nil {
		t.Fatal("a signature by another key passed")
	}
	if _, err := Fetch(t.Context(), srv.Client(), pub, srv.URL, "tampered.json"); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("tampered manifest: %v", err)
	}
	if _, err := Fetch(t.Context(), srv.Client(), pub, srv.URL, "missing.json"); err == nil {
		t.Fatal("missing manifest passed")
	}
	if _, err := Fetch(t.Context(), srv.Client(), pub, srv.URL, "beta.json"); err == nil || !strings.Contains(err.Error(), `signature is for "stable.json"`) {
		t.Fatalf("a manifest signed for another file: %v", err)
	}
	if _, err := Fetch(t.Context(), srv.Client(), pub, srv.URL, "edge.json"); err != nil {
		t.Fatalf("space-separated trusted comment: %v", err)
	}
}

func TestPublished(t *testing.T) {
	for v, want := range map[string]bool{
		"0.1.0": true, "v0.1.0": true, "0.2.0-beta.1": true, "0.2.0-rc.1": true,
		"0.1.1-dev.5.g07a21ad6": false, "0.2.0-beta.1.dev.3.gabc": false, "07a21ad6": false, "dev": false, "": false,
		"0.1.0-devel": true,
	} {
		if got := Published(v); got != want {
			t.Errorf("Published(%q) = %v", v, got)
		}
	}
}

func TestSatisfies(t *testing.T) {
	cases := []struct {
		v, minimum string
		want       bool
	}{
		{"0.1.2", "", true},
		{"0.1.2", "0.1.2", true},
		{"v0.1.3", "0.1.2", true},
		{"0.1.1", "0.1.2", false},
		{"0.1.2-dev.267.g9c6f4815", "0.1.2", true},
		{"0.1.2-beta.1", "0.1.2", true},
		{"0.1.2-beta.1.dev.3.gabc", "0.1.2", true},
		{"0.1.1-dev.5.g07a21ad6", "0.1.2", false},
		{"0.1.2-dev.1.gabc", "0.1.3", false},
		{"0.1.2", "0.1.2-beta.1", true},
		{"0.1.2-beta.1", "0.1.2-beta.2", false},
		{"0.1.2-beta.2", "0.1.2-beta.2", true},
		{"0.1.2-beta.2.dev.3.gabc", "0.1.2-beta.2", true},
		{"0.1.3-dev.1.gabc", "0.1.2-beta.2", true},
		{"0.1.2-dev.3.gabc", "0.1.2-beta.2", false},
		{"0.1.2-dev.3.gabc", "0.1.2-alpha.1", false},
		{"0.1.2-dev.3.gabc", "0.1.2-rc.1", false},
		{"0.1.2", "not-a-version", true},
		{"dev", "9.0.0", true},
		{"07a21ad6", "9.0.0", true},
	}
	for _, c := range cases {
		if got := Satisfies(c.v, c.minimum); got != c.want {
			t.Errorf("Satisfies(%q, %q) = %v", c.v, c.minimum, got)
		}
	}
}

func TestHourlyWakesCheckEveryTime(t *testing.T) {
	const run = 40 * time.Second
	for _, auto := range []string{"hourly"} {
		now := time.Date(2026, 11, 20, 0, 3, 0, 0, time.UTC)
		var checked *time.Time
		manual := now.Add(5*time.Hour + 20*time.Minute)
		skipped := 0
		for range 48 {
			if checked != nil && !manual.After(now) && manual.After(*checked) {
				m := manual
				checked = &m
				manual = now.Add(100 * time.Hour)
			}
			if Due(checked, now) {
				at := now.Add(run / 2)
				checked = &at
			} else {
				skipped++
				if now.Sub(*checked) >= CheckInterval {
					t.Fatalf("%s at %s: skipped a check %s after the last one", auto, now, now.Sub(*checked))
				}
			}
			now = now.Add(run + time.Hour)
		}
		if skipped != 1 {
			t.Fatalf("%s: %d wakes skipped, want only the one after the manual check", auto, skipped)
		}
	}
}

func TestEdgeKeyFromMinisignCLI(t *testing.T) {
	pub := "untrusted comment: minisign public key 0DB9B4EB80FE3458\nRWRYNP6A67S5DS6H54taTJojK5Bd/FqdN5rn8/CsDmch71JXbFJeyHKV\n"
	if _, err := minisign.ParsePublicKey(pub); err != nil {
		t.Fatal(err)
	}
}

func TestGetEnforcesLimit(t *testing.T) {
	body := "12345"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	var out strings.Builder
	n, err := Get(t.Context(), srv.Client(), srv.URL, 5, &out)
	if err != nil || n != 5 || out.String() != body {
		t.Fatalf("exact limit: %d %q %v", n, out.String(), err)
	}
	body = "123456"
	if _, err := Get(t.Context(), srv.Client(), srv.URL, 5, &strings.Builder{}); err == nil {
		t.Fatal("a body over the limit passed")
	}
}

func TestNextCheckMatchesDue(t *testing.T) {
	start := time.Date(2026, 3, 28, 0, 7, 0, 0, time.UTC)
	checked := start.Add(-5 * time.Hour)
	for now := start; now.Before(start.Add(72 * time.Hour)); now = now.Add(10 * time.Minute) {
		next := NextCheck(&checked, now)
		if due := Due(&checked, now); due != !next.After(now) {
			t.Fatalf("at %s: due %v, next %s", now, due, next)
		}
		if next.After(now) && !Due(&checked, next) {
			t.Fatalf("at %s: nothing due at the shown time %s", now, next)
		}
		if Due(&checked, now) {
			checked = now
		}
	}
	if got := NextCheck(nil, start); !got.Equal(start) {
		t.Fatalf("never checked: %s", got)
	}
}

func TestSame(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v1.2.3", "1.2.3", true}, {"1.2.3", "1.2.3", true}, {"1.2.3", "1.2.4", false}, {"1.2.3-rc.1", "1.2.3", false}, {"dev", "dev", false}, {"", "", false}} {
		if got := Same(c.a, c.b); got != c.want {
			t.Errorf("Same(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
