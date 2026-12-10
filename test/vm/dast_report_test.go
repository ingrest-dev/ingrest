//go:build vm && dast

package vm

import (
	"os"
	"regexp"
	"testing"
)

var (
	labUUID = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	labLAN  = regexp.MustCompile(`\b(?:192\.168|10\.10)\.\d{1,3}\.\d{1,3}\b`)
)

func labRedact(s string, panel, scanner *Host) string {
	for _, h := range []struct {
		host *Host
		name string
	}{{panel, "<panel-ip>"}, {scanner, "<scanner-ip>"}} {
		if h.host != nil {
			s = regexp.MustCompile(regexp.QuoteMeta(h.host.IP)+`\b`).ReplaceAllString(s, h.name)
		}
	}
	return labUUID.ReplaceAllString(labLAN.ReplaceAllString(s, "<lan-ip>"), "<id>")
}

func writeReport(t *testing.T, env, text string, panel, scanner *Host) {
	t.Helper()
	if out := os.Getenv(env); out != "" {
		if err := os.WriteFile(out, []byte(labRedact(text, panel, scanner)), 0o644); err != nil {
			t.Error(err)
		}
	}
}

func TestLabRedact(t *testing.T) {
	in := "GET `https://192.168.56.10:44822/api/v1/postgres/01a26033-8384-776b-ada6-e301c8e3cd3c` evidence `192.168.56.11:42010`, 192.168.56.12, 172.20.0.2, sha256:a7dbc319b1438115"
	want := "GET `https://<panel-ip>:44822/api/v1/postgres/<id>` evidence `<scanner-ip>:42010`, <lan-ip>, 172.20.0.2, sha256:a7dbc319b1438115"
	if got := labRedact(in, &Host{IP: "192.168.56.10"}, &Host{IP: "192.168.56.11"}); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}
