package logs

import "testing"

func FuzzParseQuery(f *testing.F) {
	for _, s := range []string{"", "a b", "-a", "who:=web", "status:>=500", `msg:"a b"`, "-", ":", "a:", `"`, "x:~[", "level:error -who:x", "t:>1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		q := ParseQuery(s)
		if q.Err() != nil {
			return
		}
		entry := &LogEntry{Source: "web", Who: "site", Level: "info", Message: s, Fields: map[string]string{"status": "500", "path": s}}
		first := q.Match(entry)
		if second := ParseQuery(s).Match(entry); first != second {
			t.Fatalf("match of %q is not stable", s)
		}
	})
}

func FuzzParseAccess(f *testing.F) {
	for _, s := range []string{
		"",
		"{}",
		`{"time":"2026-11-01T01:22:51+00:00","remote_addr":"127.0.0.1","host":"a","method":"GET","uri":"/","status":200,"bytes":1,"request_time":0.1}`,
		`{"time":"x","status":"y","bytes":-1}`,
		`{"uri":"\"\\\u0000"}`,
		`{"a"`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		entry, ok := parseAccess(raw)
		if !ok {
			return
		}
		ParseQuery("status:>=500 who:x").Match(&entry)
	})
}
