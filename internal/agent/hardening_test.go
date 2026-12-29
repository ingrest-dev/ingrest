package agent

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestNodeResponseHeaders(t *testing.T) {
	for h, drop := range map[string]bool{
		"Content-Security-Policy": true, "X-Frame-Options": true, "Cross-Origin-Resource-Policy": true, "cross-origin-opener-policy": true,
		"X-Content-Type-Options": true, "Referrer-Policy": true, "Set-Cookie": true, "Access-Control-Allow-Origin": true,
		"NEL": true, "Report-To": true, "Reporting-Endpoints": true, "Permissions-Policy-Report-Only": true, "Document-Policy": true, "Accept-CH": true, "SourceMap": true,
		"ETag": false, "Content-Disposition": false, "Location": false, "Tus-Resumable": false, "Upload-Offset": false, "Upload-Skipped": false, "X-Logs-Truncated": false,
		"Content-Type": false, "Content-Length": false, "Retry-After": false, "X-Ingrest-Job": false,
	} {
		if dropResponseHeader(h) != drop {
			t.Errorf("%s: drop %v", h, !drop)
		}
	}
}

func TestClipNodeErrors(t *testing.T) {
	for _, s := range []string{"short", strings.Repeat("я", 400), strings.Repeat("x", 5000)} {
		got := clip(s)
		if !utf8.ValidString(got) || len(got) > 310 || !strings.HasPrefix(s, strings.TrimSuffix(got, "…")) {
			t.Fatalf("clip(%d bytes) = %d bytes %q", len(s), len(got), got[:20])
		}
	}
	if clip("short") != "short" {
		t.Fatal("short text changed")
	}
	if got := clip("bad\r\nX-Forged: 1\x1b[2J\x00"); strings.ContainsFunc(got, unicode.IsControl) || got != "bad  X-Forged: 1 [2J " {
		t.Fatalf("control characters kept: %q", got)
	}
	if got := clip("node \u202egnp.exe\u200b ok"); got != "node  gnp.exe  ok" {
		t.Fatalf("format characters kept: %q", got)
	}
}

func TestOneNodePerAgent(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	insert := func(id, name, fp string) error {
		_, err := st.DB.ExecContext(ctx, `INSERT INTO nodes (id, name, created_at, address, fingerprint) VALUES (?, ?, '2026-11-13T00:00:00Z', '10.0.0.1:42010', ?)`, id, name, fp)
		return err
	}
	if err := insert("n1", "a", "fp1"); err != nil {
		t.Fatal(err)
	}
	if err := insert("n2", "b", "fp1"); err == nil {
		t.Fatal("two node rows for one agent fingerprint")
	}
	if err := insert("n3", "c", "fp2"); err != nil {
		t.Fatal(err)
	}
}

func joinCodeFor(t testing.TB, addr, fp, secret string) string {
	t.Helper()
	b, err := json.Marshal(joinPayload{Address: addr, Fingerprint: fp, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	return codePrefix + base64.RawURLEncoding.EncodeToString(b)
}

func TestCleanInfoCollidingKeys(t *testing.T) {
	long := strings.Repeat("k", 400)
	raw := json.RawMessage(`{"a\u0000":"ctl","a ":"plain","\u202ea":"bidi","` + long + `x":1,"` + long + `y":2,"n":{"b\u0001":1,"b ":2}}`)
	want := ""
	for i := range 50 {
		got := string(cleanInfo(raw))
		if i == 0 {
			want = got
		}
		if got != want {
			t.Fatalf("run %d: unstable output\n%s\n%s", i, got, want)
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(got), &v); err != nil {
			t.Fatal(err)
		}
		if v["a "] != "plain" || v["n"].(map[string]any)["b "] != 2.0 {
			t.Fatalf("a control-character key shadows a clean one: %s", got)
		}
		if len(v) != 4 {
			t.Fatalf("keys %v", v)
		}
	}
}
