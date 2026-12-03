package audit

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMaskSQLHidesValues(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ALTER ROLE app PASSWORD 'hunter2'", "ALTER ROLE app PASSWORD '***'"},
		{"ALTER ROLE app PASSWORD $$hunter2$$", "ALTER ROLE app PASSWORD $$***$$"},
		{"ALTER ROLE app PASSWORD $q1$hunter2$$ $q1$", "ALTER ROLE app PASSWORD $$***$$"},
		{`ALTER ROLE app PASSWORD E'a\'hunter2'`, "ALTER ROLE app PASSWORD E'***'"},
		{"SELECT 'it''s hunter2'", "SELECT '***'"},
		{"SELECT 'hunter2", "SELECT '***'"},
		{"SELECT $$hunter2", "SELECT $$***$$"},
		{`SELECT "col""x" FROM "t"`, `SELECT "col""x" FROM "t"`},
		{`SELECT "hunter2`, `SELECT "***"`},
		{"SELECT $1, a$b$c, 'x'", "SELECT $1, a$b$c, '***'"},
		{"SELECT 1 -- hunter2\n, 2", "SELECT 1 \n, 2"},
		{"SELECT /* a /* hunter2 */ b */ 1", "SELECT   1"},
		{"/* hunter2", " "},
		{"SELECT 1 --hunter2", "SELECT 1 "},
		{"CREATE TABLE like'x'", "CREATE TABLE like'***'"},
	} {
		if got := MaskSQL(tc.in); got != tc.want {
			t.Errorf("MaskSQL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSQLShowsTheRealCommand(t *testing.T) {
	padded := "/*" + strings.Repeat("x", 4096) + "*/" + strings.Repeat(" ", 4096) + "DROP TABLE users"
	if got := SQL(padded); got != "DROP TABLE users" {
		t.Fatalf("padding hides the command: %q", got)
	}
	long := SQL("SELECT " + strings.Repeat("ф, ", maxSQL))
	if !utf8.ValidString(long) || len(long) > maxSQL+len("…") || !strings.HasSuffix(long, "…") {
		t.Fatalf("long statement: %d bytes", len(long))
	}
}

func TestCommandHidesSecrets(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
		gone string
	}{
		{[]string{"ls", "-la", "/srv"}, "ls -la /srv", ""},
		{[]string{"curl", "-H", "Authorization: Bearer abc.def", "https://x"}, "", ""},
		{[]string{"curl", "https://u:hunter2@host/"}, "curl https://u:***@host/", "hunter2"},
		{[]string{"app", "--password", "hunter2", "--port", "1"}, "app --password *** --port 1", "hunter2"},
		{[]string{"app", "--token=hunter2"}, "app --token=***", "hunter2"},
		{[]string{"env", "API_KEY=hunter2", "run"}, "env API_KEY=*** run", "hunter2"},
		{[]string{"sh", "-c", "PGPASSWORD='hunter 2' psql -c \"ALTER ROLE a PASSWORD 'hunter2'\""}, "", "hunter"},
		{[]string{"sh", "-c", "mysql --password hunter2 -e 'select 1'"}, "sh -c mysql --password *** -e 'select 1'", "hunter2"},
	} {
		got := Command(tc.in)
		if tc.want != "" && tc.gone != "" && got != tc.want {
			t.Errorf("Command(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if tc.gone != "" && strings.Contains(got, tc.gone) {
			t.Errorf("Command(%q) leaks: %q", tc.in, got)
		}
	}
	if got := Command([]string{"curl", "-H", "Authorization: Bearer abc.def"}); strings.Contains(got, "abc.def") {
		t.Fatalf("bearer token leaks: %q", got)
	}
	long := Command([]string{"sh", "-c", strings.Repeat("я", maxCommand)})
	if !utf8.ValidString(long) || len(long) > maxCommand+len("…") {
		t.Fatalf("long command: %d bytes", len(long))
	}
}

func TestMaskText(t *testing.T) {
	cases := map[string]string{
		"connect postgres://app:hunter2@db:5432/app failed":            "connect postgres://app:***@db:5432/app failed",
		`{"level":"info","password":"hunter2","user":"bob"}`:           `{"level":"info","password":"***","user":"bob"}`,
		"Authorization: Bearer abc.def.ghi":                            "Authorization: *** ***",
		"env API_KEY=sk-1234567890abcdefghijklmn ok":                   "env API_KEY=*** ok",
		"token ghp_abcdefghijklmnopqrstuvwxyz0123 leaked":              "token *** leaked",
		"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlXzE": "jwt ***",
		"GET /health 200 12ms":                                         "GET /health 200 12ms",
		"line one\nsecret: x1\nline three":                             "line one\nsecret: ***\nline three",
	}
	for in, want := range cases {
		if got := MaskText(in); got != want {
			t.Errorf("MaskText(%q) = %q, want %q", in, got, want)
		}
	}
}
