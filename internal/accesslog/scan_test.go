package accesslog

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

const sample = `{"time":"2026-10-26T10:11:19+00:00","remote_addr":"192.168.1.200","host":"load.gate.lan","method":"GET","uri":"/a?q=\"x\\y\"","status":200,"bytes":5404,"request_time":0.012,"upstream_addr":"","user_agent":"Mozilla \u001bé ok","site":"load"}`

func TestEach(t *testing.T) {
	var want map[string]any
	if err := json.Unmarshal([]byte(sample), &want); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	if !Each([]byte(sample+"\n"), func(k, v []byte) { got[string(k)] = string(v) }) {
		t.Fatal("not parsed")
	}
	if len(got) != len(want) {
		t.Fatalf("keys %v", slices.Collect(maps.Keys(got)))
	}
	for k, w := range want {
		switch w := w.(type) {
		case string:
			if got[k] != w {
				t.Errorf("%s: %q, want %q", k, got[k], w)
			}
		case float64:
			if Float([]byte(got[k])) != w {
				t.Errorf("%s: %q, want %v", k, got[k], w)
			}
		}
	}
	if Int([]byte(got["status"])) != 200 || Int([]byte(got["bytes"])) != 5404 {
		t.Error("numbers")
	}
	for _, bad := range []string{``, `{`, `[]`, `{"a":"b"`, `{"a":"b",}`, `{"a" "b"}`, `{"a":}`, `{"a":"b\"}`, `{"a":"b""c":1}`, `{a:1}`} {
		if Each([]byte(bad), func(k, v []byte) {}) {
			t.Errorf("%q parsed", bad)
		}
	}
	if !Each([]byte(`{}`), func(k, v []byte) { t.Error("member in empty object") }) {
		t.Error("empty object")
	}
}

func BenchmarkEach(b *testing.B) {
	line := []byte(sample)
	for b.Loop() {
		Each(line, func(k, v []byte) {})
	}
}
