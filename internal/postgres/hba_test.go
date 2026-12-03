package postgres

import (
	"errors"
	"strings"
	"testing"
)

func TestReplaceHbaSequence(t *testing.T) {
	file, loaded := "v0", "v0"
	var failWrite, failReload, failRestore, failRead bool
	writes := 0
	write := func(text string) error {
		writes++
		if failWrite || (failRestore && writes > 1) {
			return errors.New("injected write")
		}
		file = text
		return nil
	}
	reload := func() error {
		if failReload {
			return errors.New("injected reload")
		}
		loaded = file
		return nil
	}
	read := func() (*PgHba, error) {
		if failRead {
			return nil, errors.New("injected read")
		}
		out := &PgHba{Content: loaded}
		for i, line := range strings.Split(loaded, "\n") {
			h := PgHbaRule{Line: i + 1}
			if strings.Contains(line, "bad") {
				h.Error = "invalid line"
			}
			out.Rules = append(out.Rules, h)
		}
		return out, nil
	}
	step := func(name, content string, wantErr bool, wantFile string) {
		t.Helper()
		old := file
		got, err := replaceHba(content, old, write, reload, read)
		if (err != nil) != wantErr {
			t.Fatalf("%s: err %v, want error %v", name, err, wantErr)
		}
		if file != wantFile {
			t.Fatalf("%s: pg_hba.conf holds %q, want %q", name, file, wantFile)
		}
		if err == nil && got.Content != content {
			t.Fatalf("%s: returned %q", name, got.Content)
		}
	}

	step("ok", "v1", false, "v1")
	failReload = true
	step("reload fails", "v2", true, "v1")
	failReload = false
	if loaded != "v1" {
		t.Fatalf("server left on %q", loaded)
	}
	step("rule error", "v3 bad", true, "v1")
	if loaded != "v1" {
		t.Fatalf("server left on %q after a rule error", loaded)
	}
	failRead = true
	step("read fails", "v4", true, "v1")
	failRead = false
	failWrite = true
	step("write fails", "v5", true, "v1")
	failWrite = false
	step("ok after failures", "v6", false, "v6")

	failRestore, writes = true, 0
	_, err := replaceHba("v7 bad", file, write, reload, read)
	if err == nil || !strings.Contains(err.Error(), "restore pg_hba.conf") {
		t.Fatalf("failed restore not reported: %v", err)
	}
	failRestore = false
}
