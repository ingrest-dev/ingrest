package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestApprovalShowsWholeCommand(t *testing.T) {
	for in, want := range map[string]string{
		"TOKEN=1; systemctl restart app":         "TOKEN=***[1 hidden]; systemctl restart app",
		"export TOKEN=abc && run me":             "export TOKEN=***[3 hidden] && run me",
		"TOKEN=$(date) run":                      "TOKEN=$(date) run",
		`TOKEN="$(date)" run`:                    `TOKEN="$(date)" run`,
		"TOKEN='a b' run":                        "TOKEN=***[5 hidden] run",
		"DB_PASSWORD: s1":                        "DB_PASSWORD: ***[2 hidden]",
		"+  DB_PASSWORD=s1":                      "+  DB_PASSWORD=***[2 hidden]",
		"Authorization: Bearer abcd":             "Authorization: ***[11 hidden]",
		"DB_PASSWORD=ab$cd9xyz":                  "DB_PASSWORD=***[9 hidden]",
		`DB_PASSWORD="pa$word"`:                  "DB_PASSWORD=***[9 hidden]",
		`DB_PASSWORD="p\"a\\b$"`:                 "DB_PASSWORD=***[10 hidden]",
		`DB_PASSWORD=a\;b\ c$ run`:               "DB_PASSWORD=***[8 hidden] run",
		"DB_PASSWORD=${X:-abc} run":              "DB_PASSWORD=***[9 hidden] run",
		"DB_PASSWORD=ab'c d'\"e f\" run":         "DB_PASSWORD=***[12 hidden] run",
		"DB_PASSWORD='ab;cd":                     "DB_PASSWORD=***[3 hidden];cd",
		"TOKEN= rm -rf /srv/x":                   "TOKEN= rm -rf /srv/x",
		"TOKEN=basic reboot":                     "TOKEN=***[5 hidden] reboot",
		"X='\nTOKEN='; reboot":                   "X='\nTOKEN='; reboot",
		"X='\nTOKEN='; reboot; echo '":           "X='\nTOKEN='; reboot; echo '",
		"X='\npassword: ' reboot":                "X='\npassword: ' reboot",
		`X='"'"` + "\nTOKEN=\"; reboot; \"":      `X='"'"` + "\nTOKEN=\"; reboot; \"",
		"X=$'\\'x'y'\nTOKEN='; reboot; '":        "X=$'\\'x'y'\nTOKEN='; reboot; '",
		"cat <<E\nTOKEN='\nE\nreboot; echo '":    "cat <<E\nTOKEN='\nE\nreboot; echo '",
		"X='a'\nTOKEN='b; c'\nMODE=1":            "X='a'\nTOKEN=***[6 hidden]\nMODE=1",
		"X='\npassword = \\' reboot":             "X='\npassword = ***[2 hidden] reboot",
		"X=1 # don't\nTOKEN='a b' run":           "X=1 # don't\nTOKEN=***[5 hidden] run",
		"D=$(date)\nTOKEN='a b' run":             "D=$(date)\nTOKEN=***[5 hidden] run",
		"D=\"${A:-b}\"\nTOKEN='a b' run":         "D=\"${A:-b}\"\nTOKEN=***[5 hidden] run",
		"X=${Y:-a # '\nTOKEN='}; reboot; '":      "X=${Y:-a # '\nTOKEN=***[2 hidden]; reboot; '",
		"X=$((1 # '\nTOKEN=')); reboot; '":       "X=$((1 # '\nTOKEN=')); reboot; '",
		`TOKEN=$$'\\'; reboot #'`:                `TOKEN=***[6 hidden]; reboot #'`,
		`TOKEN=\\$'\\'; reboot #'`:               `TOKEN=***[7 hidden]; reboot #'`,
		"TOKEN=\"a${ reboot; }\"":                "TOKEN=***[2 hidden]${ reboot; }\"",
		"X=a\\\npassword: reboot now":            "X=a\\\npassword: ***[6 hidden] now",
		"password: don't tell anyone":            "password: ***[17 hidden]",
		"password: don't; reboot":                "password: ***[5 hidden]; reboot",
		"password = 'x y' WHERE id = 1":          "password = ***[5 hidden] WHERE id = 1",
		"password::text = 'x' OR true":           "password::text = 'x' OR true",
		"# don't\nTOKEN='ab' run":                "# don't\nTOKEN=***[4 hidden] run",
		"DB_PASSWORD=$'it\\'s secret' run":       "DB_PASSWORD=***[7 hidden] secret' run",
		"MODE=prod DB_PASSWORD=s1 run":           "MODE=prod DB_PASSWORD=***[2 hidden] run",
		"cd /srv && DB_PASSWORD=s1 run":          "cd /srv && DB_PASSWORD=***[2 hidden] run",
		"cd /srv;DB_PASSWORD=s1 run":             "cd /srv;DB_PASSWORD=***[2 hidden] run",
		"run --password=s1 --mode=2":             "run --password=***[2 hidden] --mode=2",
		`sh -c "TOKEN=ab run"; reboot`:           `sh -c "TOKEN=***[2 hidden] run"; reboot`,
		`sh -c "TOKEN='a b' run"`:                `sh -c "TOKEN=***[2 hidden] b' run"`,
		`echo "TOKEN="; reboot`:                  `echo "TOKEN="; reboot`,
		"password: my long phrase":               "password: ***[14 hidden]",
		"password = my long phrase":              "password = ***[2 hidden] long phrase",
		"password: x; reboot":                    "password: ***[1 hidden]; reboot",
		"DB_PASSWORD=ab$(date)cd":                "DB_PASSWORD=***[2 hidden]$(date)cd",
		"DB_PASSWORD=\"ab`date`\"":               "DB_PASSWORD=***[3 hidden]`date`\"",
		"DB_PASSWORD=":                           "DB_PASSWORD=",
		"MODE=prod run":                          "MODE=prod run",
		"git clone https://u:pw@host.test/r.git": "git clone https://u:***[2 hidden]@host.test/r.git",
		"a=https://u:$(date)@host.test":          "a=https://u:$(date)@host.test",
	} {
		if got := maskLines(in); got != want {
			t.Errorf("%q shown as %q, want %q", in, got, want)
		}
	}
}

func TestApprovalMasksByKind(t *testing.T) {
	for _, tc := range []struct{ key, in, want string }{
		{"sql", "UPDATE u SET password='a b',admin=true WHERE id=1", "UPDATE u SET password=***[5 hidden],admin=true WHERE id=1"},
		{"sql", "UPDATE u SET\n\"password\" = 'x' WHERE id = 1", "UPDATE u SET\n\"password\" = ***[3 hidden] WHERE id = 1"},
		{"sql", "ALTER ROLE app PASSWORD 'it''s'; DROP TABLE x", "ALTER ROLE app PASSWORD ***[7 hidden]; DROP TABLE x"},
		{"sql", `UPDATE u SET password=E'\'',admin='t'--'`, `UPDATE u SET password=E***[4 hidden],admin='t'--'`},
		{"sql", "SELECT 1 # '\npassword='; DROP TABLE x; --'", "SELECT 1 # '\npassword='; DROP TABLE x; --'"},
		{"sql", "SELECT $$'$$, password='; DROP TABLE x; --'", "SELECT $$'$$, password=***[20 hidden]"},
		{"sql", "SELECT 1 -- '\n; DROP TABLE x --' password=''", "SELECT 1 -- '\n; DROP TABLE x --' password=''"},
		{"sql", "UPDATE u SET password=$$x y$$ WHERE id=1", "UPDATE u SET password=***[7 hidden] WHERE id=1"},
		{"sql", "ALTER ROLE app PASSWORD /* new */ 'ab'", "ALTER ROLE app PASSWORD /* new */ ***[4 hidden]"},
		{"sql", "CREATE SUBSCRIPTION s CONNECTION 'host=db password=ab' PUBLICATION p", "CREATE SUBSCRIPTION s CONNECTION 'host=db password=***[2 hidden]' PUBLICATION p"},
		{"sql", "SELECT dblink('user=a password=''ab'' host=b', 'DROP TABLE x')", "SELECT dblink('user=a password=***[6 hidden] host=b', 'DROP TABLE x')"},
		{"sql", "DO $$ BEGIN ALTER ROLE app PASSWORD 'ab'; DROP TABLE x; END $$", "DO $$ BEGIN ALTER ROLE app PASSWORD ***[4 hidden]; DROP TABLE x; END $$"},
		{"sql", "DO $$ BEGIN x := ' password='; DROP TABLE x; --' END $$", "DO $$ BEGIN x := ' password='; DROP TABLE x; --' END $$"},
		{"sql", "DO $$ BEGIN PERFORM 1 FROM t WHERE token = fn_a('/x'); END $$", "DO $$ BEGIN PERFORM 1 FROM t WHERE token = fn_a('/x'); END $$"},
		{"sql", "SELECT dblink('x', 'SELECT 1 WHERE token = fn_a (1)')", "SELECT dblink('x', 'SELECT 1 WHERE token = fn_a (1)')"},
		{"sql", "SELECT dblink('x', 'SELECT 1 WHERE token = fn_a/**/(1)')", "SELECT dblink('x', 'SELECT 1 WHERE token = fn_a/**/(1)')"},
		{"sql", "SELECT dblink('x', 'SELECT 1 WHERE token = fn_a --\n(1)')", "SELECT dblink('x', 'SELECT 1 WHERE token = fn_a --\n(1)')"},
		{"sql", "SELECT dblink('host=b password=ab', 'DROP TABLE x')", "SELECT dblink('host=b password=***[2 hidden]', 'DROP TABLE x')"},
		{"sql", "SELECT dblink('password=ab host=b user=c', 'DROP TABLE x')", "SELECT dblink('password=***[2 hidden] host=b user=c', 'DROP TABLE x')"},
		{"sql", "DO $$ BEGIN PERFORM dblink('host=b password=ab'); END $$", "DO $$ BEGIN PERFORM dblink('host=b password=***[2 hidden]'); END $$"},
		{"sql", "CREATE SUBSCRIPTION s CONNECTION $$host=db password=ab$$ PUBLICATION p", "CREATE SUBSCRIPTION s CONNECTION $$host=db password=***[2 hidden]$$ PUBLICATION p"},
		{"sql", "SELECT dblink($c$host=b password=ab $c$, 'DROP TABLE x')", "SELECT dblink($c$host=b password=***[2 hidden] $c$, 'DROP TABLE x')"},
		{"sql", "SELECT dblink('postgres://h/db?password=ab&sslmode=require', 'DROP TABLE x')", "SELECT dblink('postgres://h/db?password=***[2 hidden]&sslmode=require', 'DROP TABLE x')"},
		{"sql", "DO $$ BEGIN PERFORM dblink('host=b password=ab '); END $$", "DO $$ BEGIN PERFORM dblink('host=b password=***[2 hidden] '); END $$"},
		{"sql", "SELECT dblink('x', 'SELECT token = 1/fn_a /* a /* b */ */ -- c\r (1)')", "SELECT dblink('x', 'SELECT token = 1/fn_a /* a /* b */ */ -- c\r (1)')"},
		{"sql", "-- \r SELECT '\n password='; DROP TABLE x; --'", "-- \r SELECT '\n password='; DROP TABLE x; --'"},
		{"sql", "DO $$ BEGIN DELETE FROM t WHERE token = x-- AND id = 1\n; END $$", "DO $$ BEGIN DELETE FROM t WHERE token = x-- AND id = 1\n; END $$"},
		{"sql", "DO $$ BEGIN DELETE FROM t WHERE token = token; END $$", "DO $$ BEGIN DELETE FROM t WHERE token = token; END $$"},
		{"sql", "SELECT dblink('x', E'SELECT 1 WHERE token = fn_a\\n(1)')", "SELECT dblink('x', E'SELECT 1 WHERE token = fn_a\\n(1)')"},
		{"sql", "DO $$ BEGIN PERFORM 1 FROM t WHERE token = a.\"fn\"(1); END $$", "DO $$ BEGIN PERFORM 1 FROM t WHERE token = a.\"fn\"(1); END $$"},
		{"sql", "DO $$ BEGIN PERFORM 1 FROM t WHERE token = a . fn (1); END $$", "DO $$ BEGIN PERFORM 1 FROM t WHERE token = a . fn (1); END $$"},
		{"sql", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password = fn_a()')", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password = fn_a()')"},
		{"sql", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=fn_a()/**/OR user=b')", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=fn_a()/**/OR user=b')"},
		{"sql", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=a/**/OR user=b')", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=a/**/OR user=b')"},
		{"sql", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=password')", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=password')"},
		{"sql", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=a OR user=b')", "SELECT dblink('x', 'DELETE FROM t WHERE ' || 'password=a OR user=b')"},
		{"sql", "SELECT dblink('password=ab--cd host=db options=xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx', 'DROP TABLE x')", "SELECT dblink('password=***[6 hidden] host=db options=xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx', 'DROP TABLE x')"},
		{"sql", "SELECT dblink('host=b password=ab$cd&e;f,g|h user=c', 'DROP TABLE x')", "SELECT dblink('host=b password=***[13 hidden] user=c', 'DROP TABLE x')"},
		{"sql", "SELECT dblink('host=b password=''a b;c''', 'DROP TABLE x')", "SELECT dblink('host=b password=***[9 hidden]', 'DROP TABLE x')"},
		{"sql", "SELECT dblink($c$host=b password='a b'$c$, 'DROP TABLE x')", "SELECT dblink($c$host=b password=***[5 hidden]$c$, 'DROP TABLE x')"},
		{"sql", "SELECT fn(name => 'b', password => 'ab')", "SELECT fn(name => 'b', password => ***[4 hidden])"},
		{"sql", "DO $$ BEGIN password := 'ab'; ALTER ROLE app PASSWORD E'ab'; END $$", "DO $$ BEGIN password := ***[4 hidden]; ALTER ROLE app PASSWORD ***[5 hidden]; END $$"},
		{"sql", "SELECT dblink('host=b password=''ab", "SELECT dblink('host=b password=''ab"},
		{"sql", "SELECT $", "SELECT $"},
		{"sql", "SELECT '", "SELECT '"},
		{"sql", "SELECT $$", "SELECT $$"},
		{"env", "JAVA_OPTS=-Xmx1g -Ddb.password=ab\nARGS=--token=ab -v", "JAVA_OPTS=-Xmx1g -Ddb.password=***[2 hidden]\nARGS=--token=***[2 hidden] -v"},
		{"env", "KEY_SECRET=\"-----BEGIN PRIVATE KEY-----\nabcd\nef==\n-----END PRIVATE KEY-----\"\nMODE=1", "KEY_SECRET=***[28 hidden]\n***[4 hidden]\n***[4 hidden]\n***[26 hidden]\nMODE=1"},
		{"env", "KEY_SECRET=\"-----BEGIN PRIVATE KEY-----\nabcd\nNO_AUTH=1", "KEY_SECRET=***[28 hidden]\n***[4 hidden]\nNO_AUTH=1"},
		{"env", "MODE=1\nAUTHORIZATION=Bearer abc\n# don't\nDB_PASSWORD='a b'", "MODE=1\nAUTHORIZATION=***[10 hidden]\n# don't\nDB_PASSWORD=***[5 hidden]"},
		{"script", "AUTHORIZATION=Bearer reboot", "AUTHORIZATION=***[6 hidden] reboot"},
	} {
		got := mask(map[string]any{tc.key: tc.in}, maskLines, approvalText).(map[string]any)[tc.key]
		if got != tc.want {
			t.Errorf("%s %q shown as %q, want %q", tc.key, tc.in, got, tc.want)
		}
	}
}

func TestPreviewMasksEachString(t *testing.T) {
	in := `{"release":"./migrate --token=abc","strategy":"recreate","run":"a && TOKEN=b c","size":12345678901234567890}`
	want := `{"release":"./migrate --token=***[3 hidden]","strategy":"recreate","run":"a && TOKEN=***[1 hidden] c","size":12345678901234567890}`
	got := maskPreview(in)
	if got != want || !json.Valid([]byte(got)) {
		t.Errorf("preview shown as %s", got)
	}
	if got := maskPreview(in[:26] + "\n[preview cut]"); got != `{"release":"./migrate --to`+"\n[preview cut]" {
		t.Errorf("cut preview shown as %s", got)
	}
}

func TestMaskLargeSQLIsFast(t *testing.T) {
	start := time.Now()
	for _, part := range []string{"token=a/* ", "host=a ", "'host=a password=b ", "password=''a"} {
		approvalText["sql"]("DO $$" + strings.Repeat(part, 100_000) + "$$")
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("took %s", took)
	}
}
