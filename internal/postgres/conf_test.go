package postgres

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestParseConf(t *testing.T) {
	text := "# comment\n  #shared_buffers = 1GB\nmax_connections = 100 # note\n\nwork_mem 8MB\r\nTimeZone='Etc/UTC'\nlog_line_prefix = '%m ''x'' \\'y # z' # tail\nwork_mem = 16MB\ninclude 'extra.conf'\ncustom.opt = on\n"
	got := parseConf(text)
	want := []confEntry{
		{"max_connections", "100", 3},
		{"work_mem", "8MB", 5},
		{"timezone", "Etc/UTC", 6},
		{"log_line_prefix", "%m 'x' 'y # z", 7},
		{"work_mem", "16MB", 8},
		{"include", "extra.conf", 9},
		{"custom.opt", "on", 10},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
	if v := confValues(got)["work_mem"]; v != "16MB" {
		t.Fatalf("last value wins, got %s", v)
	}
}

func TestLockedErrors(t *testing.T) {
	old := parseConf("unix_socket_directories = '/run'\ninclude 'a'\ninclude 'b'\n")
	errs := lockedErrors(parseConf("unix_socket_directories = '/run'\ninclude 'a'\ninclude 'b'\nport = 5433\nDATA_DIRECTORY = '/etc'\ninclude_dir 'x'\nwork_mem = 1MB\n"), old)
	if len(errs) != 3 || errs[0].Line != 4 || errs[1].Line != 5 || errs[2].Line != 6 {
		t.Fatalf("got %+v", errs)
	}
	if errs = lockedErrors(parseConf("include 'a'\n"), old); len(errs) != 2 || errs[0].Line != 0 {
		t.Fatalf("removed lines: %+v", errs)
	}
}

func TestParseCheck(t *testing.T) {
	entries := parseConf("work_mem = 1MB\nwork_mem = banana\n")
	output := `2026-10-30 10:03:02.423 GMT [91] LOG:  unrecognized configuration parameter "foo_bar" in file "/var/lib/postgresql/18/docker/.ingrest-check.1.conf" line 890
2026-10-30 10:03:02.423 GMT [91] FATAL:  configuration file "/var/lib/postgresql/18/docker/.ingrest-check.1.conf" contains errors
`
	got := parseCheck(`LOG:  unrecognized configuration parameter "work_mem" in file "/d/postgresql.auto.conf" line 3`, entries)
	if len(got) != 1 || got[0].Line != 0 || got[0].Message != `postgresql.auto.conf: unrecognized configuration parameter "work_mem"` {
		t.Fatalf("got %+v", got)
	}
	got = parseCheck(output, entries)
	if len(got) != 1 || got[0].Line != 890 || got[0].Message != `unrecognized configuration parameter "foo_bar"` {
		t.Fatalf("got %+v", got)
	}
	got = parseCheck(`2026-10-30 10:03:02.475 UTC [99] LOG:  invalid value for parameter "work_mem": "banana"`+"\n", entries)
	if len(got) != 1 || got[0].Line != 2 {
		t.Fatalf("value error uses the last line of the setting: %+v", got)
	}
	got = parseCheck(`2026-10-30 10:03:02.583 GMT [115] LOG:  syntax error in file "/x/.ingrest-check.1.conf" line 7, near token "="`+"\n", entries)
	if len(got) != 1 || got[0].Line != 7 || got[0].Message != `syntax error, near token "="` {
		t.Fatalf("got %+v", got)
	}
	if got = parseCheck("sh: boom\n", entries); len(got) != 1 || got[0].Message != "sh: boom" {
		t.Fatalf("got %+v", got)
	}
}

func TestConfChanges(t *testing.T) {
	got := confChanges(map[string]string{"a": "1", "b": "2", "c": "3"}, map[string]string{"a": "1", "b": "9", "d": "4"})
	want := []PgConfChange{{Name: "b", From: "2", To: "9"}, {Name: "c", From: "3", Removed: true}, {Name: "d", To: "4"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestDefaultMajor(t *testing.T) {
	if got := DefaultMajor(); got != slices.Max(Majors()) {
		t.Fatalf("got %d", got)
	}
}

func TestStartReason(t *testing.T) {
	logs := "2026-10-30 10:00:00.000 UTC [1] LOG:  starting\n2026-10-30 10:00:00.100 UTC [1] FATAL:  could not map anonymous shared memory: Cannot allocate memory\n2026-10-30 10:00:00.100 UTC [1] LOG:  database system is shut down"
	if got := startReason(logs); got != "could not map anonymous shared memory: Cannot allocate memory" {
		t.Fatalf("got %q", got)
	}
	if got := startReason(""); got != "the container exited" {
		t.Fatalf("got %q", got)
	}
	logs = "FATAL:  terminating connection due to administrator command\nLOG:  starting\nPANIC:  could not write to file\nLOG:  shut down"
	if got := startReason(logs); got != "could not write to file" {
		t.Fatalf("got %q", got)
	}
}

func TestResolveOverrides(t *testing.T) {
	overrides := []PgConfOverride{
		{Name: "shared_buffers", Value: "493MB", Source: confAuto},
		{Name: "work_mem", Value: "4MB", Source: confAuto},
		{Name: "archive_mode", Value: "on", Source: confPitr},
		{Name: "listen_addresses", Value: "*", Source: confCommand},
	}
	changes := []PgConfChange{
		{Name: "archive_mode", To: "off"},
		{Name: "listen_addresses", From: "*", To: "localhost"},
		{Name: "shared_buffers", From: "128MB", To: "256MB"},
		{Name: "temp_buffers", To: "16MB"},
		{Name: "work_mem", From: "8MB", Removed: true},
		{Name: "zero", From: "1"},
	}
	overrides = append(overrides, PgConfOverride{Name: "zero", Value: "1", Source: confAuto})
	released := resolveOverrides(changes, overrides)
	if !slices.Equal(released, []string{"shared_buffers", "zero"}) {
		t.Fatalf("released %v", released)
	}
	want := []PgConfChange{
		{Name: "archive_mode", To: "off", Overridden: true},
		{Name: "listen_addresses", From: "*", To: "localhost", Overridden: true},
		{Name: "shared_buffers", From: "493MB", To: "256MB", Released: true},
		{Name: "temp_buffers", To: "16MB"},
		{Name: "work_mem", From: "8MB", Removed: true, Overridden: true},
		{Name: "zero", From: "1", Released: true},
	}
	if !slices.Equal(changes, want) {
		t.Fatalf("got %+v", changes)
	}
}

func TestPitrSetting(t *testing.T) {
	for name, want := range map[string]bool{"archive_mode": true, "archive_command": true, "restore_command": true, "recovery_target_time": true, "shared_buffers": false} {
		if pitrSetting(name) != want {
			t.Fatalf("%s", name)
		}
	}
}

func TestLiteral(t *testing.T) {
	for in, want := range map[string]string{"a'b": `'a''b'`, `a\'b`: `E'a\\''b'`, "plain": "'plain'"} {
		if got := literal(in); got != want {
			t.Fatalf("%s: got %s", in, got)
		}
	}
}

func TestReplaceConfSequence(t *testing.T) {
	overrides := []PgConfOverride{{Name: "shared_buffers", Value: "493MB", Source: confAuto}, {Name: "work_mem", Value: "4MB", Source: confAuto}}
	start := map[string]string{"shared_buffers": "493MB", "work_mem": "4MB"}
	file, auto := "v0", maps.Clone(start)
	var failReload bool
	failReset := ""
	var stmts []string
	write := func(text string) error {
		file = text
		return nil
	}
	exec := func(stmt string) error {
		stmts = append(stmts, stmt)
		if name, ok := strings.CutPrefix(stmt, "ALTER SYSTEM RESET "); ok {
			name = strings.Trim(name, `"`)
			if name == failReset {
				return errors.New("injected reset")
			}
			delete(auto, name)
			return nil
		}
		var name, value string
		if _, err := fmt.Sscanf(stmt, "ALTER SYSTEM SET %s = %s", &name, &value); err != nil {
			t.Fatalf("unexpected statement %q", stmt)
		}
		auto[strings.Trim(name, `"`)] = strings.Trim(value, "'")
		return nil
	}
	reload := func() error {
		if failReload {
			return errors.New("injected reload")
		}
		return nil
	}
	released := []string{"shared_buffers", "work_mem"}
	step := func(name, content string, wantErr bool, wantFile string, wantAuto map[string]string) {
		t.Helper()
		stmts = nil
		err := replaceConf(content, file, released, overrides, write, exec, reload)
		if (err != nil) != wantErr {
			t.Fatalf("%s: err %v, want error %v", name, err, wantErr)
		}
		if file != wantFile {
			t.Fatalf("%s: postgresql.conf holds %q, want %q", name, file, wantFile)
		}
		if !maps.Equal(auto, wantAuto) {
			t.Fatalf("%s: postgresql.auto.conf holds %v, want %v (statements %q)", name, auto, wantAuto, stmts)
		}
	}

	failReload = true
	step("reload fails", "v1", true, "v0", start)
	if !slices.Contains(stmts, `ALTER SYSTEM SET "shared_buffers" = '493MB'`) || !slices.Contains(stmts, `ALTER SYSTEM SET "work_mem" = '4MB'`) {
		t.Fatalf("released settings not set back: %q", stmts)
	}
	failReload = false
	failReset = "work_mem"
	step("second reset fails", "v2", true, "v0", start)
	failReset = ""
	step("ok", "v3", false, "v3", map[string]string{})
	auto = maps.Clone(start)
	released = nil
	failReload = true
	step("reload fails with nothing released", "v4", true, "v3", start)
	if len(stmts) != 0 {
		t.Fatalf("statements without released settings: %q", stmts)
	}
}
