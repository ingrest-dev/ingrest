package logs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestLoginOf(t *testing.T) {
	for _, c := range []struct {
		ident, msg string
		want       Login
		ok         bool
	}{
		{"sshd-session", "Accepted publickey for root from 198.51.100.25 port 43200 ssh2: ED25519 SHA256:Ag", Login{User: "root", IP: "198.51.100.25", Method: "publickey", KeyType: "ED25519", Fingerprint: "SHA256:Ag"}, true},
		{"sshd", "Accepted password for deploy from 2001:db8::7 port 50022 ssh2", Login{User: "deploy", IP: "2001:db8::7", Method: "password"}, true},
		{"login", "ROOT LOGIN ON tty1", Login{User: "root", Method: "console", TTY: "tty1"}, true},
		{"login", "ROOT LOGIN ON ttyS0 FROM pve", Login{User: "root", Method: "console", TTY: "ttyS0"}, true},
		{"login", "LOGIN ON tty2 BY ops", Login{User: "ops", Method: "console", TTY: "tty2"}, true},
		{"login", "DIALUP AT ttyS0 BY root", Login{}, false},
		{"login", "FAILED LOGIN 1 FROM tty1 FOR root, Authentication failure", Login{}, false},
		{"sshd-session", "Failed password for root from 1.2.3.4 port 5 ssh2", Login{}, false},
		{"cron", "Accepted publickey for root from 1.2.3.4 port 5 ssh2", Login{}, false},
	} {
		got, ok := loginOf(journalEntry{"SYSLOG_IDENTIFIER": c.ident, "_UID": "0", "_COMM": c.ident, "MESSAGE": c.msg})
		if ok != c.ok || got != c.want {
			t.Fatalf("%s %q: %v %+v", c.ident, c.msg, ok, got)
		}
	}
}

func TestLoginOfTrustsOnlyRootDaemons(t *testing.T) {
	accepted := "Accepted publickey for root from 198.51.100.25 port 43200 ssh2: ED25519 SHA256:Ag"
	tty := "ROOT LOGIN ON tty1"
	for _, c := range []struct {
		name                   string
		ident, uid, comm, unit string
		msg                    string
		ok, container          bool
	}{
		{"sshd-session as root", "sshd-session", "0", "sshd-session", "ssh.service", accepted, true, false},
		{"sshd-auth as root", "sshd", "0", "sshd-auth", "ssh.service", accepted, true, false},
		{"user logger with the sshd tag", "sshd", "1000", "logger", "", accepted, false, false},
		{"user process named sshd", "sshd-session", "1000", "sshd-session", "", accepted, false, false},
		{"root logger with the sshd tag", "sshd", "0", "logger", "cron.service", accepted, false, false},
		{"no trusted fields", "sshd", "", "", "", accepted, false, false},
		{"app container log tagged sshd", "sshd", "0", "dockerd", "docker.service", accepted, false, false},
		{"user logger with the login tag", "login", "1000", "logger", "", tty, false, false},
		{"root logger with the login tag", "login", "0", "logger", "cron.service", tty, false, false},
		{"login as root", "login", "0", "login", "getty@tty1.service", tty, true, false},
		{"sshd-session gone before journald read its name", "sshd-session", "0", "", "ssh.service", accepted, true, false},
		{"per-connection sshd gone before journald read its name", "sshd", "0", "", "ssh@3-192.0.2.1:22-198.51.100.25:43200.service", accepted, true, false},
		{"login gone before journald read its name", "login", "0", "", "getty@tty1.service", tty, true, false},
		{"serial login gone before journald read its name", "login", "0", "", "serial-getty@ttyS0.service", tty, true, false},
		{"root logger gone before journald read its name", "sshd", "0", "", "cron.service", accepted, false, false},
		{"root logger in a session gone before journald read its name", "sshd", "0", "", "", accepted, false, false},
		{"root logger with the login tag gone before journald read its name", "login", "0", "", "cron.service", tty, false, false},
		{"sshd unit name on a login line", "login", "0", "", "ssh.service", tty, false, false},
		{"user process gone before journald read its name", "sshd", "1000", "", "ssh.service", accepted, false, false},
		{"container log without a process name", "sshd", "0", "", "ssh.service", accepted, false, true},
		{"container log from a process named sshd", "sshd", "0", "sshd", "ssh.service", accepted, false, true},
	} {
		e := journalEntry{"SYSLOG_IDENTIFIER": c.ident, "MESSAGE": c.msg}
		for k, v := range map[string]string{"_UID": c.uid, "_COMM": c.comm, "_SYSTEMD_UNIT": c.unit} {
			if v != "" {
				e[k] = v
			}
		}
		if c.container {
			e["CONTAINER_ID"] = "0123456789ab"
		}
		if _, ok := loginOf(e); ok != c.ok {
			t.Fatalf("%s: login %v, want %v", c.name, ok, c.ok)
		}
		counts := newSSHCounts()
		counts.add(e)
		if got := len(counts.logins) == 1; got != c.ok {
			t.Fatalf("%s: counted %v, want %v", c.name, got, c.ok)
		}
	}
}

func TestWatchLoginsSessions(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	s := NewService(Deps{Store: st, Now: func() time.Time { return now }})
	dir := t.TempDir()
	out, argsFile := filepath.Join(dir, "out.json"), filepath.Join(dir, "args")
	s.journal = filepath.Join(dir, "journalctl")
	if err := os.WriteFile(s.journal, []byte("#!/bin/sh\necho \"$@\" > "+argsFile+"\ncat "+out+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	entry := func(cursor, ident string, at time.Time, msg string) string {
		b, _ := json.Marshal(map[string]string{"__CURSOR": cursor, "__REALTIME_TIMESTAMP": strconv.FormatInt(at.UnixMicro(), 10), "SYSLOG_IDENTIFIER": ident, "_UID": "0", "_COMM": ident, "MESSAGE": msg})
		return string(b) + "\n"
	}
	var got []string
	var fail string
	fn := func(_ context.Context, l Login) error {
		if l.User == fail {
			return errors.New("db busy")
		}
		got = append(got, l.User+"@"+l.IP+"/"+strconv.FormatBool(l.Prime))
		return nil
	}
	stats := func(name string, logins, failed int64, users string) {
		t.Helper()
		sum, err := s.SSHSummary(t.Context(), now.Add(-365*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, u := range sum.Users {
			names = append(names, u.Name+"="+strconv.FormatInt(u.Count, 10))
		}
		if sum.Logins != logins || sum.Failed != failed || strings.Join(names, " ") != users {
			t.Fatalf("%s: stats %+v, want %d logins (%s), %d failed", name, sum, logins, users, failed)
		}
	}
	session := func(name string, lines string, wantArg string, want []string, wantPos string, wantErr bool) {
		t.Helper()
		got = nil
		if err := os.WriteFile(out, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		err := s.loginSession(t.Context(), fn)
		if (err != nil) != wantErr {
			t.Fatalf("%s: err %v", name, err)
		}
		args, _ := os.ReadFile(argsFile)
		if !strings.Contains(string(args), wantArg) || !strings.Contains(string(args), "SYSLOG_IDENTIFIER=sshd SYSLOG_IDENTIFIER=sshd-session SYSLOG_IDENTIFIER=login") {
			t.Fatalf("%s: args %q", name, args)
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("%s: logins %v, want %v", name, got, want)
		}
		if pos, _ := st.Q.GetSetting(t.Context(), loginsKey); pos != wantPos {
			t.Fatalf("%s: position %q, want %q", name, pos, wantPos)
		}
	}
	accepted := func(user, ip string) string {
		return "Accepted publickey for " + user + " from " + ip + " port 22 ssh2: ED25519 SHA256:x"
	}
	nowArg := "@" + strconv.FormatInt(now.Unix(), 10)

	session("first start reads 30 days and only learns", "", "--since=@"+strconv.FormatInt(now.Add(-loginsBackfill).Unix(), 10), nil, nowArg, false)
	session("an empty journal resumes from the first start", entry("c1", "sshd", now.Add(-10*24*time.Hour), accepted("root", "198.51.100.1"))+
		entry("c2", "sshd", now.Add(-time.Hour), "Failed password for root from 1.2.3.4 port 5 ssh2")+
		entry("c3", "sshd-session", now.Add(-time.Minute), accepted("deploy", "198.51.100.2"))+
		entry("c4", "login", now.Add(-time.Second), "ROOT LOGIN ON tty1"),
		"--since="+nowArg, []string{"root@198.51.100.1/true", "deploy@198.51.100.2/false", "root@/false"}, "c4", false)
	stats("first session", 3, 1, "root=2 deploy=1")
	now = now.Add(time.Hour)
	fail = "ops"
	session("a failed alert keeps the position before it", entry("c5", "sshd", now.Add(-2*24*time.Hour), accepted("root", "198.51.100.3"))+
		entry("c6", "sshd", now.Add(-time.Minute), "Failed password for root from 1.2.3.4 port 5 ssh2")+
		entry("c7", "sshd", now, accepted("ops", "198.51.100.4"))+
		entry("c8", "sshd", now, accepted("root", "198.51.100.5")),
		"--after-cursor=c4", []string{"root@198.51.100.3/true"}, "c6", true)
	stats("a failed alert counts only up to its position", 4, 2, "root=3 deploy=1")
	fail = ""
	session("the retry sends the failed one and the rest", entry("c7", "sshd", now, accepted("ops", "198.51.100.4"))+
		entry("c8", "sshd", now, accepted("root", "198.51.100.5"))+
		entry("c9", "sshd", now, "Failed password for root from 1.2.3.4 port 5 ssh2"),
		"--after-cursor=c6", []string{"ops@198.51.100.4/false", "root@198.51.100.5/false"}, "c9", false)
	stats("the retry counts each line once", 6, 3, "root=4 deploy=1 ops=1")
	sum, err := s.SSHSummary(t.Context(), now.Add(-365*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if sum.IPs != 5 || sum.Methods["publickey"] != 5 || sum.Methods["console"] != 1 || sum.FailedIPs != 1 || len(sum.TopFailures) != 1 || sum.TopFailures[0] != (SSHCount{Name: "1.2.3.4", Count: 3}) {
		t.Fatalf("summary %+v", sum)
	}
	if late, _ := s.SSHSummary(t.Context(), now.Add(-30*time.Minute)); late.Logins != 2 || late.Failed != 2 {
		t.Fatalf("window of 30 minutes: %+v", late)
	}
	if _, err := st.DB.ExecContext(t.Context(), `CREATE TRIGGER fail_ssh_stats BEFORE INSERT ON ssh_failure_stats BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	broken := entry("c10", "sshd", now, "Failed password for root from 1.2.3.4 port 5 ssh2") +
		entry("c11", "sshd", now, accepted("web", "198.51.100.6"))
	session("a failed write keeps the position and stores nothing", broken, "--after-cursor=c9", []string{"web@198.51.100.6/false"}, "c9", true)
	stats("a failed write stores nothing", 6, 3, "root=4 deploy=1 ops=1")
	if _, err := st.DB.ExecContext(t.Context(), `DROP TRIGGER fail_ssh_stats`); err != nil {
		t.Fatal(err)
	}
	session("the retry after a failed write", broken, "--after-cursor=c9", []string{"web@198.51.100.6/false"}, "c11", false)
	stats("the retry after a failed write counts each line once", 7, 4, "root=4 deploy=1 ops=1 web=1")
	now = now.Add(sshLoginsKeep + time.Hour)
	if err := s.PruneSSHStats(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.SSHSummary(t.Context(), time.Time{}); left.Logins != 0 || left.Failed != 0 {
		t.Fatalf("prune keeps %+v", left)
	}
}
