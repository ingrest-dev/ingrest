package logs

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	f2bJournal    = "SYSTEMD-JOURNAL"
	f2bDefaultLog = "/var/log/fail2ban.log"
	f2bStopped    = "STOPPED"
	f2bFiles      = 5
	f2bTargetTTL  = time.Minute
)

const sshTail = `(?: ssh2(?:: \S+ \S+)?)?(?: \[preauth\])?$`

var (
	sshdIdents = []string{"sshd", "sshd-session"}
	sshdComms  = []string{"sshd", "sshd-session", "sshd-auth"}

	sshAccepted = regexp.MustCompile(`^Accepted (\S+) for (\S+) from (\S+) port (\d+)(?: ssh2: (\S+) (SHA256:\S+))?`)
	sshFailed   = regexp.MustCompile(`^Failed (\S+) for (invalid user )?(.*) from (\S+) port (\d+)` + sshTail)
	sshCertTail = ` ssh2: \S+-CERT \S+ ID .* \(serial \d+\) CA \S+ \S+$`
	sshCert     = regexp.MustCompile(`^Failed (\S+) for (invalid user )?(.*) from (\S+) port (\d+)` + sshCertTail)
	sshCertLazy = regexp.MustCompile(`^Failed (\S+) for (invalid user )?(.*?) from (\S+) port (\d+)` + sshCertTail)
	sshInvalid  = regexp.MustCompile(`^Invalid user (.*) from (\S+) port (\d+)` + sshTail)
	sshMaxAuth  = regexp.MustCompile(`^error: maximum authentication attempts exceeded for (invalid user )?(.*) from (\S+) port (\d+)` + sshTail)
	sshGone     = regexp.MustCompile(`^(?:Disconnected from|Connection closed by)(?: (?:authenticating|invalid) user (.*)| user (.*))? (\S+) port (\d+)` + sshTail)

	f2bAction = regexp.MustCompile(`\[(\S+)\] (Ban|Unban|Restore Ban) (\S+)`)
	f2bStamp  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}),\d+ `)
)

func isSSHD(e journalEntry) bool {
	return slices.Contains(sshdIdents, e.str("SYSLOG_IDENTIFIER")) && sentBy(e, sshdComms, sshdUnit)
}

func sshdUnit(u string) bool {
	return u == "ssh.service" || u == "sshd.service" || templated(u, "ssh@") || templated(u, "sshd@")
}

func loginUnit(u string) bool {
	return u == "console-getty.service" || templated(u, "getty@") || templated(u, "serial-getty@") || templated(u, "container-getty@")
}

func templated(unit, prefix string) bool {
	return strings.HasPrefix(unit, prefix) && strings.HasSuffix(unit, ".service")
}

func sentBy(e journalEntry, comms []string, unit func(string) bool) bool {
	if e.str("_UID") != "0" || e.str("CONTAINER_ID") != "" {
		return false
	}
	if comm := e.str("_COMM"); comm != "" {
		return slices.Contains(comms, comm)
	}
	return unit(e.str("_SYSTEMD_UNIT"))
}

func trustedSSHDLine(e journalEntry) (LogEntry, bool) {
	if !isSSHD(e) {
		return LogEntry{}, false
	}
	return sshdLine(e)
}

func sshdLine(e journalEntry) (LogEntry, bool) {
	msg := strings.TrimSpace(e.str("MESSAGE"))
	l := LogEntry{Time: journalTime(e), Source: SourceSecurity, Who: "sshd", Level: LevelInfo, Message: msg, Fields: map[string]string{}}
	set := func(action, user, ip, port string) {
		l.Fields["action"] = action
		if user != "" {
			l.Fields["user"] = user
		}
		if ip != "" {
			l.Fields["ip"], l.Fields["port"] = ip, port
		}
	}
	switch {
	case sshAccepted.MatchString(msg):
		m := sshAccepted.FindStringSubmatch(msg)
		set("login", m[2], m[3], m[4])
		l.Fields["method"] = m[1]
		if m[6] != "" {
			l.Fields["key_type"], l.Fields["fingerprint"] = m[5], m[6]
		}
	case sshFailed.MatchString(msg) || sshCert.MatchString(msg):
		m := failedLogin(msg)
		set("fail", m[3], m[4], m[5])
		l.Fields["method"] = m[1]
		if m[2] != "" {
			l.Fields["invalid_user"] = "true"
		}
		l.Level = LevelWarn
	case sshInvalid.MatchString(msg):
		m := sshInvalid.FindStringSubmatch(msg)
		set("invalid", m[1], m[2], m[3])
		l.Level = LevelWarn
	case sshMaxAuth.MatchString(msg):
		m := sshMaxAuth.FindStringSubmatch(msg)
		set("fail", m[2], m[3], m[4])
		l.Level = LevelWarn
	case sshGone.MatchString(msg):
		m := sshGone.FindStringSubmatch(msg)
		set("disconnect", m[1]+m[2], m[3], m[4])
	default:
		return l, false
	}
	return l, true
}

func failedLogin(msg string) []string {
	if m := sshFailed.FindStringSubmatch(msg); m != nil {
		return m
	}
	m := sshCert.FindStringSubmatch(msg)
	if first := sshCertLazy.FindStringSubmatch(msg); first[4] != m[4] || first[5] != m[5] {
		m[3], m[4], m[5] = "", "", ""
	}
	return m
}

func fail2banLine(at time.Time, msg string) (LogEntry, bool) {
	m := f2bAction.FindStringSubmatch(msg)
	if m == nil {
		return LogEntry{}, false
	}
	action := map[string]string{"Ban": "ban", "Unban": "unban", "Restore Ban": "ban"}[m[2]]
	l := LogEntry{
		Time: at, Source: SourceSecurity, Who: "fail2ban", Level: LevelInfo, Message: fmt.Sprintf("[%s] %s %s", m[1], m[2], m[3]),
		Fields: map[string]string{"jail": m[1], "action": action, "ip": m[3]},
	}
	if action == "ban" {
		l.Level = LevelWarn
	}
	if m[2] == "Restore Ban" {
		l.Fields["restored"] = "true"
	}
	return l, true
}

func parseFail2banRaw(raw []byte) (LogEntry, bool) {
	line := string(raw)
	m := f2bStamp.FindStringSubmatch(line)
	if m == nil {
		return LogEntry{}, false
	}
	at, err := time.ParseInLocation(time.DateTime, m[1], time.Local)
	if err != nil {
		return LogEntry{}, false
	}
	return fail2banLine(at.UTC(), line)
}

func fail2banJournalLine(e journalEntry) (LogEntry, bool) {
	return fail2banLine(journalTime(e), e.str("MESSAGE"))
}

func readFail2banFile(ctx context.Context, path string, from, to time.Time, fn func(LogEntry) bool) error {
	for i := range f2bFiles {
		name := path
		if i > 0 {
			name = fmt.Sprintf("%s.%d", path, i)
		}
		oldest, lines, err := scanFail2banFile(ctx, name, from, to)
		if os.IsNotExist(err) && i > 0 {
			if oldest, lines, err = scanFail2banFile(ctx, name+".gz", from, to); os.IsNotExist(err) {
				return nil
			}
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		for j := len(lines) - 1; j >= 0; j-- {
			if !fn(lines[j]) {
				return nil
			}
		}
		if !oldest.IsZero() && !oldest.After(from) {
			return nil
		}
	}
	return nil
}

func scanFail2banFile(ctx context.Context, name string, from, to time.Time) (time.Time, []LogEntry, error) {
	f, err := os.Open(name)
	if err != nil {
		return time.Time{}, nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(name, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return time.Time{}, nil, err
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}
	var oldest time.Time
	var out []LogEntry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	read := 0
	for sc.Scan() {
		if read++; read%4096 == 0 && ctx.Err() != nil {
			return oldest, nil, ctx.Err()
		}
		line := sc.Text()
		if !oldest.IsZero() && !strings.Contains(line, "Ban ") && !strings.Contains(line, "Unban ") {
			continue
		}
		m := f2bStamp.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		at, err := time.ParseInLocation(time.DateTime, m[1], time.Local)
		if err != nil {
			continue
		}
		at = at.UTC()
		if oldest.IsZero() {
			oldest = at
		}
		if at.Before(from) || at.After(to) {
			continue
		}
		if l, ok := fail2banLine(at, line); ok {
			if out = append(out, l); len(out) >= 2*maxJournalRead {
				out = append(out[:0], out[maxJournalRead:]...)
			}
		}
	}
	return oldest, out, sc.Err()
}

type f2bTarget struct {
	mu    sync.Mutex
	value string
	until time.Time
	read  func(ctx context.Context) string
}

func (t *f2bTarget) get(ctx context.Context, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now.Before(t.until) {
		return t.value
	}
	switch v := t.read(ctx); {
	case v == f2bStopped:
		if t.value == "" {
			t.value = stoppedTarget()
		}
	case v != "" || t.until.IsZero():
		t.value = v
	}
	t.until = now.Add(f2bTargetTTL)
	return t.value
}

func fail2banLogTarget(ctx context.Context) string {
	bin, err := exec.LookPath("fail2ban-client")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "get", "logtarget").Output()
	if err != nil {
		return f2bStopped
	}
	return parseLogTarget(string(out))
}

func stoppedTarget() string {
	if _, err := os.Stat(f2bDefaultLog); err == nil {
		return f2bDefaultLog
	}
	return f2bJournal
}

func parseLogTarget(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "`- "); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *Service) readAuth(ctx context.Context, a *agg) error {
	var errs []error
	if s.journal != "" {
		var matches []string
		for _, id := range sshdIdents {
			matches = append(matches, "SYSLOG_IDENTIFIER="+id)
		}
		errs = append(errs, s.readJournal(ctx, a, SourceSecurity, matches, maxJournalRead, trustedSSHDLine))
	}
	switch target := s.f2b.get(ctx, s.d.Now()); {
	case target != "" && !strings.HasPrefix(target, "/") && s.journal != "":
		errs = append(errs, s.readJournal(ctx, a, SourceSecurity, []string{"_SYSTEMD_UNIT=fail2ban.service"}, maxJournalRead, fail2banJournalLine))
	case strings.HasPrefix(target, "/"):
		read, kept := 0, 0
		errs = append(errs, readFail2banFile(ctx, target, a.p.From, a.p.To, func(l LogEntry) bool {
			read++
			if a.add(l) {
				kept++
			}
			if read >= maxJournalRead || kept >= maxJournalLines {
				a.truncate(SourceSecurity)
				return false
			}
			return true
		}))
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
