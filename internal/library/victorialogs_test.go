package library

import (
	"errors"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func TestVictoriaLogsFlushInterval(t *testing.T) {
	b, err := loadBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	m := b["victorialogs"]
	if m == nil {
		t.Fatal("no victorialogs manifest")
	}
	if m.Version == "1.54.0" {
		t.Fatal("manifest change needs a revision suffix, or installs are not offered it")
	}
	flag := func(step string, vals map[string]string, want string) {
		t.Helper()
		if vals["FLUSH_INTERVAL"] != want {
			t.Fatalf("%s: FLUSH_INTERVAL %q, want %q (%v)", step, vals["FLUSH_INTERVAL"], want, vals)
		}
		f := renderFiles(m, renderInput{name: "vl", port: 30000, params: vals})
		if !strings.Contains(f.Compose, "-inmemoryDataFlushInterval=${FLUSH_INTERVAL}") || !strings.Contains(f.Env, "FLUSH_INTERVAL="+quoteEnv(want)+"\n") {
			t.Fatalf("%s: render lacks the flush flag:\n%s\n%s", step, f.Compose, f.Env)
		}
	}
	resolve := func(step string, in map[string]any, prev map[string]string) map[string]string {
		t.Helper()
		v, err := m.ResolveParams(in, prev)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return v
	}

	fresh := resolve("install", nil, nil)
	flag("install", fresh, "1m")

	old := map[string]string{"RETENTION": "90d", "DISK_PERCENT": "30"}
	up := resolve("upgrade of an older install", nil, old)
	flag("upgrade of an older install", up, "1m")
	if up["RETENTION"] != "90d" || up["DISK_PERCENT"] != "30" {
		t.Fatalf("upgrade lost params: %v", up)
	}

	cur := resolve("set 10s", map[string]any{"FLUSH_INTERVAL": "10s"}, up)
	flag("set 10s", cur, "10s")
	cur = resolve("edit retention", map[string]any{"RETENTION": "7d"}, cur)
	flag("edit retention", cur, "10s")
	if cur["RETENTION"] != "7d" {
		t.Fatalf("retention %v", cur)
	}

	var fe *fielderr.Error
	for _, bad := range []string{"", "0s", "100s", "6m", "1h", "1m30s", "5", "-1s", "1 m"} {
		if _, err := m.ResolveParams(map[string]any{"FLUSH_INTERVAL": bad}, cur); !errors.As(err, &fe) || fe.Field != "params.FLUSH_INTERVAL" {
			t.Errorf("%q accepted: %v", bad, err)
		}
		flag("after rejected "+bad, resolve("keep", nil, cur), "10s")
	}
	for k, bad := range map[string]any{"RETENTION": "", "DISK_PERCENT": ""} {
		if _, err := m.ResolveParams(map[string]any{k: bad}, cur); !errors.As(err, &fe) || fe.Field != "params."+k {
			t.Errorf("empty %s accepted: %v", k, err)
		}
	}
	for _, good := range []string{"1s", "5s", "99s", "1m", "5m"} {
		flag("set "+good, resolve("set "+good, map[string]any{"FLUSH_INTERVAL": good}, cur), good)
	}
}
