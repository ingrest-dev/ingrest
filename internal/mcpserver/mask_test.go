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
		"# don't\nTOKEN='ab' run":                "# don't\nTOKEN=***[4 hidden] run",
		"DB_PASSWORD=$'it\\'s secret' run":       "DB_PASSWORD=***[15 hidden] run",
		"MODE=prod DB_PASSWORD=s1 run":           "MODE=prod DB_PASSWORD=***[2 hidden] run",
		"cd /srv && DB_PASSWORD=s1 run":          "cd /srv && DB_PASSWORD=***[2 hidden] run",
		"cd /srv;DB_PASSWORD=s1 run":             "cd /srv;DB_PASSWORD=***[2 hidden] run",
		"run --password=s1 --mode=2":             "run --password=***[2 hidden] --mode=2",
		`sh -c "TOKEN=ab run"; reboot`:           `sh -c "TOKEN=***[2 hidden] run"; reboot`,
		`sh -c "TOKEN='a b' run"`:                `sh -c "TOKEN=***[2 hidden] b' run"`,
		`echo "TOKEN="; reboot`:                  `echo "TOKEN="; reboot`,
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
