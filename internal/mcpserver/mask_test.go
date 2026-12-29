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
		"MODE=prod run":                          "MODE=prod run",
		"git clone https://u:pw@host.test/r.git": "git clone https://u:***[2 hidden]@host.test/r.git",
		"a=https://u:$(date)@host.test":          "a=https://u:$(date)@host.test",
	} {
		if got := maskLines(in); got != want {
			t.Errorf("%q shown as %q, want %q", in, got, want)
		}
	}
}
