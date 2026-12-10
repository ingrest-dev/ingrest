package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const sample = `package vm

import "testing"

type Host struct{}

func secondHost(t *testing.T) *Host { return nil }

func joinSecondNode(t *testing.T) { secondHost(t) }

func (h *Host) peer(t *testing.T) { joinSecondNode(t) }

func Ready(t *testing.T) *Host { return &Host{} }

func TestDirect(t *testing.T) { secondHost(t) }

func TestThroughMethod(t *testing.T) { Ready(t).peer(t) }

func TestSingle(t *testing.T) { Ready(t) }

func TestTinyVPS(t *testing.T) { _ = "VM_TINY"; Ready(t) }

func TestMain(m *testing.M) {}

func helperTest(t *testing.T) {}
`

func TestDiscoverSortsTestsByHosts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	helper := "package vm\n\nimport \"testing\"\n\nfunc TestInHelperFile(t *testing.T) { secondHost(t) }\n"
	if err := os.WriteFile(filepath.Join(dir, "harness.go"), []byte(helper), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tag := range map[string]string{"tagged_test.go": "vm", "dast_test.go": "vm && dast", "other_test.go": "!vm"} {
		test := "Test" + strings.TrimSuffix(strings.ToUpper(name[:1])+name[1:], "_test.go")
		src := "//go:build " + tag + "\n\npackage vm\n\nimport \"testing\"\n\nfunc " + test + "(t *testing.T) {}\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := discover(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []vmTest{{"TestDirect", twoHost}, {"TestSingle", single}, {"TestTagged", single}, {"TestThroughMethod", twoHost}, {"TestTinyVPS", tiny}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
}

func TestDiscoverReadsTheRealSuite(t *testing.T) {
	got, err := discover("../../test/vm")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]kind{}
	for _, v := range got {
		kinds[v.Name] = v.Kind
	}
	for name, k := range map[string]kind{"TestMultiNode": twoHost, "TestMultiNodeVersions": twoHost, "TestBrowserFlows": twoHost, "TestTinyVPS": tiny, "TestBackupRestore": single} {
		if kinds[name] != k {
			t.Fatalf("%s: kind %d, want %d (%d tests found)", name, kinds[name], k, len(got))
		}
	}
}

func TestSplitBalancesByDuration(t *testing.T) {
	durations := map[string]float64{"A": 300, "B": 200, "C": 150, "D": 100, "E": 50}
	parts := split([]string{"A", "B", "C", "D", "E", "F"}, durations, 2)
	sum := func(p []string) (s float64) {
		for _, n := range p {
			if d, ok := durations[n]; ok {
				s += d
			} else {
				s += unknownSeconds
			}
		}
		return s
	}
	a, b := sum(parts[0]), sum(parts[1])
	if len(parts[0])+len(parts[1]) != 6 || a-b > 60 || b-a > 60 {
		t.Fatalf("unbalanced: %v (%v) %v (%v)", parts[0], a, parts[1], b)
	}
}

func TestPlanLanes(t *testing.T) {
	all := []vmTest{{"TestA", single}, {"TestB", single}, {"TestPair", twoHost}, {"TestTinyVPS", tiny}}
	every := regexp.MustCompile(".")
	full := hostSet{host: "h1", reset: "r1", host2: "h2", reset2: "r2", tiny: "h3", resetTiny: "r3"}
	steps := []struct {
		name   string
		re     *regexp.Regexp
		hosts  hostSet
		phases string
	}{
		{"all hosts", every, full, "a:h1:TestA|b:h2:TestB|tiny:h3:TestTinyVPS / pair:h1:TestPair"},
		{"no second host", every, hostSet{host: "h1", reset: "r1"}, "a:h1:TestA,TestB,TestTinyVPS,TestPair"},
		{"one test", regexp.MustCompile("^TestPair$"), full, "pair:h1:TestPair"},
		{"singles only", regexp.MustCompile("^TestA$"), full, "a:h1:TestA"},
	}
	for _, s := range steps {
		phases := plan(all, s.re, map[string]float64{"TestA": 100, "TestB": 90}, s.hosts)
		var ps []string
		for _, p := range phases {
			var ls []string
			for _, l := range p {
				ls = append(ls, l.Name+":"+l.Env["VM_HOST"]+":"+strings.Join(l.Tests, ","))
				if l.Name != "pair" && l.Env["VM_HOST2"] != "" {
					t.Fatalf("%s: lane %s sees the second host", s.name, l.Name)
				}
				if l.Name == "b" && l.Env["VM_RESET"] != "r2" {
					t.Fatalf("%s: lane b resets %q", s.name, l.Env["VM_RESET"])
				}
				if l.Name == "pair" && (l.Env["VM_HOST2"] != "h2" || l.Env["VM_RESET2"] != "r2") {
					t.Fatalf("%s: pair lane env %v", s.name, l.Env)
				}
				if l.Name == "tiny" && l.Env["VM_TINY"] != "h3" {
					t.Fatalf("%s: tiny lane env %v", s.name, l.Env)
				}
			}
			ps = append(ps, strings.Join(ls, "|"))
		}
		if got := strings.Join(ps, " / "); got != s.phases {
			t.Fatalf("%s: %s, want %s", s.name, got, s.phases)
		}
	}
}

func TestResultsReadTopLevelLines(t *testing.T) {
	log := "=== RUN   TestA\n--- PASS: TestA (12.50s)\n    --- PASS: TestA/sub (1.00s)\n--- FAIL: TestB (3.00s)\n--- SKIP: TestC (0.00s)\nok\n"
	got := results(strings.NewReader(log))
	if len(got) != 3 || got[0] != (result{"TestA", "PASS", 12.5}) || got[1].Status != "FAIL" || got[2].Status != "SKIP" {
		t.Fatalf("%+v", got)
	}
	if p := runPattern([]string{"TestA", "TestB"}); p != "^(TestA|TestB)$" {
		t.Fatal(p)
	}
}
