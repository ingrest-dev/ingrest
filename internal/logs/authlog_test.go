package logs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSSHDLines(t *testing.T) {
	for _, c := range []struct {
		msg    string
		fields map[string]string
		level  string
	}{
		{"Accepted publickey for root from 198.51.100.25 port 43200 ssh2: ED25519 SHA256:AgNIJVrm4BKCp", map[string]string{"action": "login", "user": "root", "ip": "198.51.100.25", "port": "43200", "method": "publickey", "key_type": "ED25519", "fingerprint": "SHA256:AgNIJVrm4BKCp"}, LevelInfo},
		{"Accepted publickey for ci from 10.1.2.3 port 5 ssh2: ED25519-CERT SHA256:Cert1 ID ci-runner (serial 7) CA ED25519 SHA256:Ca2", map[string]string{"action": "login", "user": "ci", "ip": "10.1.2.3", "port": "5", "method": "publickey", "key_type": "ED25519-CERT", "fingerprint": "SHA256:Cert1"}, LevelInfo},
		{"Accepted keyboard-interactive/pam for ops from 10.1.2.3 port 5 ssh2", map[string]string{"action": "login", "user": "ops", "ip": "10.1.2.3", "port": "5", "method": "keyboard-interactive/pam"}, LevelInfo},
		{"Accepted password for deploy from 2001:db8::7 port 50022 ssh2", map[string]string{"action": "login", "user": "deploy", "ip": "2001:db8::7", "port": "50022", "method": "password"}, LevelInfo},
		{"Failed password for root from 203.0.113.45 port 41234 ssh2", map[string]string{"action": "fail", "user": "root", "ip": "203.0.113.45", "port": "41234", "method": "password"}, LevelWarn},
		{"Failed password for invalid user admin from 203.0.113.45 port 41234 ssh2", map[string]string{"action": "fail", "user": "admin", "ip": "203.0.113.45", "port": "41234", "method": "password", "invalid_user": "true"}, LevelWarn},
		{"Failed none for invalid user  from 10.0.0.5 port 22 ssh2", map[string]string{"action": "fail", "ip": "10.0.0.5", "port": "22", "method": "none", "invalid_user": "true"}, LevelWarn},
		{"Invalid user pi from 198.51.100.197 port 60000", map[string]string{"action": "invalid", "user": "pi", "ip": "198.51.100.197", "port": "60000"}, LevelWarn},
		{"Invalid user  from 198.51.100.197 port 60000", map[string]string{"action": "invalid", "ip": "198.51.100.197", "port": "60000"}, LevelWarn},
		{"error: maximum authentication attempts exceeded for root from 1.2.3.4 port 5 ssh2 [preauth]", map[string]string{"action": "fail", "user": "root", "ip": "1.2.3.4", "port": "5"}, LevelWarn},
		{"Disconnected from user root 198.51.100.25 port 43200", map[string]string{"action": "disconnect", "user": "root", "ip": "198.51.100.25", "port": "43200"}, LevelInfo},
		{"Disconnected from invalid user admin 1.2.3.4 port 5 [preauth]", map[string]string{"action": "disconnect", "user": "admin", "ip": "1.2.3.4", "port": "5"}, LevelInfo},
		{"Connection closed by authenticating user root 1.2.3.4 port 5 [preauth]", map[string]string{"action": "disconnect", "user": "root", "ip": "1.2.3.4", "port": "5"}, LevelInfo},
		{"Connection closed by 1.2.3.4 port 5 [preauth]", map[string]string{"action": "disconnect", "ip": "1.2.3.4", "port": "5"}, LevelInfo},
		{"Connection closed by invalid user  1.2.3.4 port 5 [preauth]", map[string]string{"action": "disconnect", "ip": "1.2.3.4", "port": "5"}, LevelInfo},
		{"Failed password for invalid user x from 6.6.6.6 port 1 from 203.0.113.45 port 41234 ssh2", map[string]string{"action": "fail", "user": "x from 6.6.6.6 port 1", "ip": "203.0.113.45", "port": "41234", "method": "password", "invalid_user": "true"}, LevelWarn},
		{"Failed publickey for root from 1.2.3.4 port 5 ssh2: ED25519 SHA256:abc", map[string]string{"action": "fail", "user": "root", "ip": "1.2.3.4", "port": "5", "method": "publickey"}, LevelWarn},
		{"Failed publickey for root from 1.2.3.4 port 5 ssh2: ED25519-CERT SHA256:a ID ops key (serial 7) CA ED25519 SHA256:c", map[string]string{"action": "fail", "user": "root", "ip": "1.2.3.4", "port": "5", "method": "publickey"}, LevelWarn},
		{"Failed publickey for root from 1.2.3.4 port 5 ssh2: ED25519-CERT SHA256:a ID k from 6.6.6.6 port 1 ssh2: ED25519-CERT SHA256:b ID z (serial 1) CA ED25519 SHA256:c", map[string]string{"action": "fail", "method": "publickey"}, LevelWarn},
		{"Failed publickey for x from 6.6.6.6 port 1 ssh2: ED25519-CERT SHA256:b ID from 1.2.3.4 port 5 ssh2: ED25519-CERT SHA256:a ID k (serial 1) CA ED25519 SHA256:c", map[string]string{"action": "fail", "method": "publickey"}, LevelWarn},
		{"Invalid user x from 6.6.6.6 port 1 from 198.51.100.7 port 600", map[string]string{"action": "invalid", "user": "x from 6.6.6.6 port 1", "ip": "198.51.100.7", "port": "600"}, LevelWarn},
		{"error: maximum authentication attempts exceeded for invalid user x from 6.6.6.6 port 1 from 1.2.3.4 port 5 ssh2 [preauth]", map[string]string{"action": "fail", "user": "x from 6.6.6.6 port 1", "ip": "1.2.3.4", "port": "5"}, LevelWarn},
		{"Connection closed by invalid user x 6.6.6.6 port 1 1.2.3.4 port 5 [preauth]", map[string]string{"action": "disconnect", "user": "x 6.6.6.6 port 1", "ip": "1.2.3.4", "port": "5"}, LevelInfo},
	} {
		l, ok := sshdLine(journalEntry{"MESSAGE": c.msg, "SYSLOG_IDENTIFIER": "sshd-session"})
		if !ok || !maps.Equal(l.Fields, c.fields) || l.Level != c.level || l.Who != "sshd" || l.Source != SourceSecurity {
			t.Fatalf("%q: %v %+v", c.msg, ok, l)
		}
	}
	for _, msg := range []string{
		"pam_unix(sshd:session): session opened for user root(uid=0) by root(uid=0)",
		"Received disconnect from 1.2.3.4 port 5:11: disconnected by user",
		"Server listening on 0.0.0.0 port 22.",
	} {
		if _, ok := sshdLine(journalEntry{"MESSAGE": msg}); ok {
			t.Fatalf("%q kept", msg)
		}
	}
}

func writeGz(t *testing.T, name, body string) {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(body))
	_ = w.Close()
	if err := os.WriteFile(name, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func f2bFixture(t *testing.T) (string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "fail2ban.log")
	at := func(d time.Duration) string {
		return time.Date(2026, 11, 15, 12, 0, 0, 0, time.Local).Add(d).Format(time.DateTime) + ",123"
	}
	files := map[string]string{
		log: at(47*time.Hour) + " fail2ban.server         [760]: INFO    Starting Fail2ban v1.1.0\n" +
			at(48*time.Hour) + " fail2ban.actions        [760]: NOTICE  [sshd] Unban 203.0.113.45\n" +
			at(49*time.Hour) + " fail2ban.server         [760]: INFO    Reload finished.\n",
		log + ".1": at(24*time.Hour) + " fail2ban.actions        [758]: NOTICE  [sshd] Ban 203.0.113.45\n" +
			at(24*time.Hour+time.Minute) + " fail2ban.filter         [758]: INFO    [sshd] Found 203.0.113.45 - 2026-11-16 12:01:00\n",
	}
	for name, body := range files {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeGz(t, log+".2.gz", at(0)+" fail2ban.actions        [700]: NOTICE  [recidive] Restore Ban 198.51.100.197\n")
	writeGz(t, log+".3.gz", at(-72*time.Hour)+" fail2ban.actions        [700]: NOTICE  [sshd] Ban 9.9.9.9\n")
	return log, time.Date(2026, 11, 15, 12, 0, 0, 0, time.Local)
}

func TestFail2banFileRotations(t *testing.T) {
	log, base := f2bFixture(t)
	read := func(from, to time.Time) []string {
		var out []string
		if err := readFail2banFile(context.Background(), log, from, to, func(l LogEntry) bool {
			out = append(out, l.Fields["action"]+" "+l.Fields["jail"]+" "+l.Fields["ip"])
			return true
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := strings.Join(read(base.Add(-time.Hour), base.Add(72*time.Hour)), ", ")
	if got != "unban sshd 203.0.113.45, ban sshd 203.0.113.45, ban recidive 198.51.100.197" {
		t.Fatalf("all: %s", got)
	}
	if got := strings.Join(read(base.Add(23*time.Hour), base.Add(25*time.Hour)), ", "); got != "ban sshd 203.0.113.45" {
		t.Fatalf("one day: %s", got)
	}
	if got := read(base.Add(-100*time.Hour), base.Add(-90*time.Hour)); len(got) != 0 {
		t.Fatalf("outside: %v", got)
	}
	if err := readFail2banFile(context.Background(), filepath.Join(t.TempDir(), "missing.log"), base, base.Add(time.Hour), func(LogEntry) bool { return true }); err != nil {
		t.Fatalf("missing log: %v", err)
	}
	if got := parseLogTarget("Current logging target is:\n`- /var/log/fail2ban.log\n"); got != "/var/log/fail2ban.log" {
		t.Fatal(got)
	}
	if got := parseLogTarget("Current logging target is:\n`- SYSTEMD-JOURNAL\n"); got != f2bJournal {
		t.Fatal(got)
	}
}

func TestSecuritySearchReadsSSHAndBans(t *testing.T) {
	log, base := f2bFixture(t)
	now := base.Add(50 * time.Hour).UTC()
	sent := func(d time.Duration, ident, msg string, trusted map[string]string) string {
		e := map[string]string{"__REALTIME_TIMESTAMP": jsonMicros(now.Add(-d)), "SYSLOG_IDENTIFIER": ident, "_SYSTEMD_UNIT": "ssh.service", "MESSAGE": msg, "PRIORITY": "6"}
		maps.Copy(e, trusted)
		b, _ := json.Marshal(e)
		return string(b) + "\n"
	}
	entry := func(d time.Duration, ident, msg string) string {
		return sent(d, ident, msg, map[string]string{"_UID": "0", "_COMM": ident})
	}
	out := filepath.Join(t.TempDir(), "out.json")
	body := entry(time.Minute, "sshd-session", "Accepted publickey for root from 198.51.100.25 port 43200 ssh2: ED25519 SHA256:x") +
		entry(2*time.Minute, "sshd-session", "Failed password for invalid user admin from 203.0.113.45 port 41234 ssh2") +
		entry(3*time.Minute, "sshd-session", "pam_unix(sshd:session): session opened for user root(uid=0) by root(uid=0)") +
		entry(4*time.Minute, "sshd", "Invalid user pi from 198.51.100.197 port 60000") +
		sent(5*time.Minute, "sshd-session", "Failed password for root from 192.0.2.10 port 1 ssh2", map[string]string{"_UID": "0"}) +
		sent(5*time.Minute, "sshd", "Accepted password for root from 192.0.2.65 port 1 ssh2", map[string]string{"_UID": "0", "_SYSTEMD_UNIT": "cron.service"}) +
		sent(6*time.Minute, "sshd", "Accepted password for root from 192.0.2.66 port 1 ssh2", map[string]string{"_UID": "1000", "_COMM": "logger"}) +
		sent(7*time.Minute, "sshd", "Accepted password for root from 192.0.2.67 port 1 ssh2", map[string]string{"_UID": "0", "_COMM": "dockerd", "CONTAINER_ID": "0123456789ab"}) +
		sent(8*time.Minute, "sshd", "Accepted password for root from 192.0.2.68 port 1 ssh2", map[string]string{"_UID": "0", "CONTAINER_ID": "0123456789ab"}) +
		sent(9*time.Minute, "sshd", "Accepted password for root from 192.0.2.69 port 1 ssh2", nil)
	if err := os.WriteFile(out, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	args := filepath.Join(t.TempDir(), "args")
	script := filepath.Join(t.TempDir(), "journalctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$@\" >> "+args+"\ncat "+out+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{Now: func() time.Time { return now }})
	s.journal = script
	s.f2b.read = func(context.Context) string { return log }
	search := func(q string, noSecurity bool) []string {
		t.Helper()
		res := s.Search(context.Background(), Params{From: base.Add(-time.Hour), To: now, Limit: 100, Sources: []string{SourceSecurity}, Only: true, Query: q, NoSecurity: noSecurity})
		var lines []string
		for _, l := range res.Lines {
			lines = append(lines, l.Who+" "+l.Fields["action"]+" "+l.Fields["ip"])
		}
		return lines
	}
	if got := strings.Join(search("", false), ", "); got != "fail2ban ban 198.51.100.197, fail2ban ban 203.0.113.45, fail2ban unban 203.0.113.45, sshd fail 192.0.2.10, sshd invalid 198.51.100.197, sshd fail 203.0.113.45, sshd login 198.51.100.25" {
		t.Fatalf("all: %s", got)
	}
	if got := strings.Join(search("ip:203.0.113.45", false), ", "); got != "fail2ban ban 203.0.113.45, fail2ban unban 203.0.113.45, sshd fail 203.0.113.45" {
		t.Fatalf("by address: %s", got)
	}
	if got := strings.Join(search("user:root", false), ", "); got != "sshd fail 192.0.2.10, sshd login 198.51.100.25" {
		t.Fatalf("by user: %s", got)
	}
	if got := strings.Join(search("jail:recidive", false), ", "); got != "fail2ban ban 198.51.100.197" {
		t.Fatalf("by jail: %s", got)
	}
	if got := search("", true); len(got) != 0 {
		t.Fatalf("security hidden without the scope: %v", got)
	}
	a, _ := os.ReadFile(args)
	if !strings.Contains(string(a), "SYSLOG_IDENTIFIER=sshd SYSLOG_IDENTIFIER=sshd-session") {
		t.Fatalf("journal matches: %s", a)
	}
}

func TestShipperRoutesAuthLines(t *testing.T) {
	sh := &shipper{s: NewService(Deps{}), sources: set(Sources), skip: map[string]bool{}}
	e := journalEntry{"SYSLOG_IDENTIFIER": "sshd-session", "_UID": "0", "_COMM": "sshd-session", "_SYSTEMD_UNIT": "ssh.service", "MESSAGE": "Accepted publickey for root from 1.2.3.4 port 5 ssh2", "__REALTIME_TIMESTAMP": "1"}
	got := sh.journalLines(e)
	if len(got) != 2 || got[0].Source != SourceSystem || got[1].Source != SourceSecurity || got[1].Fields["user"] != "root" {
		t.Fatalf("%+v", got)
	}
	sh.sources = set([]string{SourceSystem})
	if got := sh.journalLines(e); len(got) != 1 {
		t.Fatalf("security not shipped, still emitted: %+v", got)
	}
	sh.sources = set(Sources)
	f := journalEntry{"SYSLOG_IDENTIFIER": "fail2ban-server", "_SYSTEMD_UNIT": "fail2ban.service", "MESSAGE": "NOTICE  [sshd] Ban 1.2.3.4", "__REALTIME_TIMESTAMP": "1"}
	if got := sh.journalLines(f); len(got) != 2 || got[1].Fields["jail"] != "sshd" || got[1].Fields["action"] != "ban" {
		t.Fatalf("%+v", got)
	}
}

func TestShipFail2banFile(t *testing.T) {
	s, f, base := newShipTest(t)
	now := time.Now().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "fail2ban.log")
	line := func(at time.Time, msg string) string {
		return at.Format(time.DateTime) + ",123 fail2ban.actions [1]: NOTICE  [sshd] " + msg + "\n"
	}
	body := line(now.Add(-48*time.Hour), "Ban 9.9.9.9") + line(now, "Found 1.1.1.1") + line(now, "Ban 1.1.1.1") + line(now, "Unban 1.1.1.1")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), stats: map[string]*LogShipper{SourceSecurity: {Source: SourceSecurity}}, st: shipState{Since: now.Add(-backfill)}}
	if _, err := sh.fileStep(context.Background(), SourceSecurity, path, parseFail2banRaw); err != nil {
		t.Fatal(err)
	}
	if len(f.records) != 2 {
		t.Fatalf("records %v", f.records)
	}
	for i, want := range []string{"ban", "unban"} {
		r := f.records[i]
		if r["action"] != want || r["ip"] != "1.1.1.1" || r["jail"] != "sshd" || r["source"] != SourceSecurity {
			t.Errorf("record %d %v", i, r)
		}
	}
	if _, ok := parseFail2banRaw([]byte("garbage")); ok {
		t.Error("garbage parsed")
	}
}

func TestSecuritySearchFollowsLogTarget(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	b, _ := json.Marshal(map[string]string{"__REALTIME_TIMESTAMP": jsonMicros(now.Add(-time.Minute)), "SYSLOG_IDENTIFIER": "fail2ban.actions", "_SYSTEMD_UNIT": "fail2ban.service", "MESSAGE": "NOTICE  [sshd] Ban 198.51.100.7", "PRIORITY": "5"})
	out := filepath.Join(t.TempDir(), "out.json")
	if err := os.WriteFile(out, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "journalctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase \"$*\" in *fail2ban*) cat "+out+";; esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ target, want string }{
		{"SYSLOG", "ban 198.51.100.7"},
		{"STDOUT", "ban 198.51.100.7"},
		{f2bJournal, "ban 198.51.100.7"},
		{"", ""},
	} {
		s := NewService(Deps{Now: func() time.Time { return now }})
		s.journal = script
		s.f2b.read = func(context.Context) string { return tc.target }
		res := s.Search(context.Background(), Params{From: now.Add(-time.Hour), To: now, Limit: 10, Sources: []string{SourceSecurity}, Only: true, Query: "who:fail2ban"})
		var got []string
		for _, l := range res.Lines {
			got = append(got, l.Fields["action"]+" "+l.Fields["ip"])
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("target %q: %v", tc.target, got)
		}
	}
}

func TestFail2banFileStopsAtNewest(t *testing.T) {
	log := filepath.Join(t.TempDir(), "fail2ban.log")
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.Local)
	var body strings.Builder
	for i := range 3 {
		fmt.Fprintf(&body, "%s,1 fail2ban.actions [1]: NOTICE  [sshd] Ban 10.0.0.%d\n", base.Add(time.Duration(i)*time.Minute).Format(time.DateTime), i)
	}
	if err := os.WriteFile(log, []byte(body.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	writeGz(t, log+".1.gz", base.Add(-time.Hour).Format(time.DateTime)+",1 fail2ban.actions [1]: NOTICE  [sshd] Ban 10.0.1.1\n")
	var got []string
	if err := readFail2banFile(context.Background(), log, base.Add(-2*time.Hour), base.Add(time.Hour), func(l LogEntry) bool {
		got = append(got, l.Fields["ip"])
		return len(got) < 2
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "10.0.0.2,10.0.0.1" {
		t.Fatalf("a stopped read must keep the newest bans and open no older file: %v", got)
	}
}

func TestFail2banTargetSurvivesStoppedDaemon(t *testing.T) {
	answers := []string{"/var/log/fail2ban.log", f2bStopped, "", "SYSTEMD-JOURNAL"}
	tg := &f2bTarget{read: func(context.Context) string { v := answers[0]; answers = answers[1:]; return v }}
	now := time.Now()
	for i, want := range []string{"/var/log/fail2ban.log", "/var/log/fail2ban.log", "/var/log/fail2ban.log", "SYSTEMD-JOURNAL"} {
		if got := tg.get(context.Background(), now.Add(time.Duration(i)*2*f2bTargetTTL)); got != want {
			t.Fatalf("step %d: %q, want %q", i, got, want)
		}
	}
}
