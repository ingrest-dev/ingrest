package vulns

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestFingerprint(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "app", "composer.lock")
	if err := os.WriteFile(lock, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	tg := target{kind: KindSite, path: dir}
	rep := &report{Results: []result{{Target: "app/composer.lock"}, {Target: "app/composer.lock"}, {Target: "/etc/passwd"}, {Target: "../x"}}}
	inputs := reportInputs(tg, rep)
	if !slices.Equal(inputs, []string{"app/composer.lock"}) {
		t.Fatalf("inputs %v", inputs)
	}
	base := fingerprint(tg, inputs)
	if fingerprint(tg, inputs) != base {
		t.Fatal("unstable")
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(lock, later, later); err != nil {
		t.Fatal(err)
	}
	changed := fingerprint(tg, inputs)
	if changed == base {
		t.Fatal("lock change missed")
	}
	if err := os.WriteFile(filepath.Join(dir, "app", "package-lock.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fingerprint(tg, inputs) == changed {
		t.Fatal("new lock file in a scanned dir missed")
	}
	tg.php = true
	if fingerprint(tg, inputs) == changed {
		t.Fatal("php flag ignored")
	}
	c := target{kind: KindContainer, iid: "sha256:a", containerID: "c1", started: time.Unix(1, 0)}
	cf := fingerprint(c, nil)
	c.iid = "sha256:b"
	if fingerprint(c, nil) == cf {
		t.Fatal("image change missed")
	}
	if reportInputs(c, rep) != nil {
		t.Fatal("container inputs")
	}
}

func TestWebURL(t *testing.T) {
	for in, want := range map[string]string{"https://avd.aquasec.com/nvd/cve-2021-44228": "https://avd.aquasec.com/nvd/cve-2021-44228", "javascript:alert(1)": "", "data:text/html,x": "", "": ""} {
		if got := webURL(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
