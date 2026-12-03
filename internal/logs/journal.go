package logs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	maxJournalEntry  = 1 << 20
	maxJournalStderr = 512
)

type journalEntry map[string]any

func (e journalEntry) str(k string) string {
	switch v := e[k].(type) {
	case string:
		return v
	case []any:
		b := make([]byte, 0, len(v))
		for _, x := range v {
			if f, ok := x.(float64); ok {
				b = append(b, byte(f))
			}
		}
		return string(b)
	}
	return ""
}

func readJournal(ctx context.Context, bin string, from, to time.Time, lines int, matches []string, fn func(journalEntry) bool) error {
	args := []string{
		"--output=json", "--no-pager", "--reverse", "--lines=" + strconv.Itoa(lines),
		fmt.Sprintf("--since=@%d", from.Unix()), fmt.Sprintf("--until=@%d", to.Unix()+1),
	}
	return runJournal(ctx, bin, append(args, matches...), fn)
}

type stderrTail struct{ b []byte }

func (t *stderrTail) Write(p []byte) (int, error) {
	if room := maxJournalStderr - len(t.b); room > 0 {
		t.b = append(t.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func readEntry(r *bufio.Reader, buf []byte) ([]byte, error) {
	over := false
	for {
		part, err := r.ReadSlice('\n')
		over = over || len(buf)+len(part) > maxJournalEntry
		if !over {
			buf = append(buf, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if over {
			return nil, err
		}
		return buf, err
	}
}

func runJournal(ctx context.Context, bin string, args []string, fn func(journalEntry) bool) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr stderrTail
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	r := bufio.NewReaderSize(out, 64<<10)
	buf := make([]byte, 0, 64<<10)
	for {
		line, rerr := readEntry(r, buf[:0])
		var e journalEntry
		if len(line) > 0 && json.Unmarshal(line, &e) == nil && !fn(e) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil
		}
		if line != nil {
			buf = line
		}
		if rerr == nil {
			continue
		}
		if !errors.Is(rerr, io.EOF) && ctx.Err() == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return rerr
		}
		break
	}
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		text := strings.TrimSpace(string(stderr.b))
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 && (text == "" || strings.Contains(strings.ToLower(text), "no entries")) {
			return nil
		}
		if text != "" {
			return fmt.Errorf("journalctl: %w: %s", err, text)
		}
		return err
	}
	return ctx.Err()
}

func journalTime(e journalEntry) time.Time {
	us, err := strconv.ParseInt(e.str("__REALTIME_TIMESTAMP"), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMicro(us).UTC()
}

func priorityLevel(p string) string {
	switch p {
	case "0", "1", "2", "3":
		return LevelError
	case "4":
		return LevelWarn
	case "7":
		return LevelDebug
	}
	return LevelInfo
}

func systemLine(e journalEntry) LogEntry {
	who := e.str("SYSLOG_IDENTIFIER")
	unit := e.str("_SYSTEMD_UNIT")
	if who == "" {
		who = strings.TrimSuffix(unit, ".service")
	}
	if who == "" {
		who = "kernel"
	}
	l := LogEntry{Time: journalTime(e), Source: SourceSystem, Who: who, Level: priorityLevel(e.str("PRIORITY")), Message: e.str("MESSAGE"), Fields: map[string]string{}}
	if unit != "" {
		l.Fields["unit"] = unit
	}
	if pid := e.str("_PID"); pid != "" {
		l.Fields["pid"] = pid
	}
	return l
}

func panelLine(e journalEntry) LogEntry {
	l := LogEntry{Time: journalTime(e), Source: SourcePanel, Who: "ingrest", Level: priorityLevel(e.str("PRIORITY")), Message: e.str("MESSAGE"), Fields: map[string]string{}}
	var rec map[string]any
	if !strings.HasPrefix(l.Message, "{") || json.Unmarshal([]byte(l.Message), &rec) != nil {
		return l
	}
	if lv, ok := rec["level"].(string); ok {
		l.Level = slogLevel(lv)
	}
	if msg, ok := rec["msg"].(string); ok {
		l.Message = msg
	}
	for k, v := range rec {
		if k == "level" || k == "msg" || k == "time" {
			continue
		}
		switch x := v.(type) {
		case string:
			l.Fields[k] = x
		case float64:
			l.Fields[k] = strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			l.Fields[k] = strconv.FormatBool(x)
		case nil:
		default:
			if b, err := json.Marshal(x); err == nil {
				l.Fields[k] = string(b)
			}
		}
	}
	return l
}

func slogLevel(s string) string {
	switch {
	case strings.HasPrefix(s, "ERROR"):
		return LevelError
	case strings.HasPrefix(s, "WARN"):
		return LevelWarn
	case strings.HasPrefix(s, "DEBUG"):
		return LevelDebug
	}
	return LevelInfo
}
