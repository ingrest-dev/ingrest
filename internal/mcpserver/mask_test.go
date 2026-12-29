package mcpserver

import "testing"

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
		"DB_PASSWORD='ab;cd":                     "DB_PASSWORD=***[6 hidden]",
		"password: my long phrase":               "password: ***[14 hidden]",
		"password = my long phrase":              "password = ***[14 hidden]",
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
