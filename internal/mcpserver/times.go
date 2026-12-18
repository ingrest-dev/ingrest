package mcpserver

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

const relativeNote = "RFC 3339 time, or a time back from now: 30m, 1h, 2d, 1w"

var relativeUnit = regexp.MustCompile(`^(\d+)\s*(s|sec|m|min|h|hr|d|day|days|w|week|weeks)$`)

func relativeTime(v string, now time.Time) (time.Time, bool) {
	s := strings.ToLower(strings.TrimSpace(v))
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "-"), "ago"))
	if m := relativeUnit.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n > 1<<20 {
			return time.Time{}, false
		}
		unit := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[m[2][0]]
		return now.Add(-time.Duration(n) * unit), true
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), true
	}
	return time.Time{}, false
}

func markTime(prop any) bool {
	m, ok := prop.(map[string]any)
	if !ok || m["format"] != "date-time" {
		return false
	}
	delete(m, "format")
	if cur, _ := m["description"].(string); cur != "" {
		m["description"] = strings.TrimSuffix(cur, ".") + ". " + relativeNote
	} else {
		m["description"] = relativeNote
	}
	return true
}

func (t *tool) relativeTimes(args map[string]any, now time.Time) {
	for name := range t.times {
		if v, ok := args[name].(string); ok {
			if at, ok := relativeTime(v, now); ok {
				args[name] = at.UTC().Format(time.RFC3339)
			}
		}
	}
}
