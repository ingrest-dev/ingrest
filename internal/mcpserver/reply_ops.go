package mcpserver

import (
	"cmp"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
)

func compactAdvisories(doc map[string]any) {
	items, _ := doc["items"].([]any)
	for i, item := range items {
		a, ok := item.(map[string]any)
		if !ok {
			continue
		}
		row := map[string]any{"full_kb": float64(len(mustJSON(a))*10/1024) / 10}
		for _, k := range []string{"id", "severity", "cvss", "cvss_vector", "fixable", "runtime", "title"} {
			if v, ok := a[k]; ok {
				row[k] = v
			}
		}
		if intel, ok := a["intel"].(map[string]any); ok {
			row["kev"] = intel["kev"]
			if e := fmt.Sprint(intel["epss"]); e != "0" && e != "<nil>" {
				row["epss"] = intel["epss"]
			}
		}
		affected, _ := a["affected"].([]any)
		row["targets"] = targetLines(affected)
		items[i] = row
	}
}

type targetGroup struct {
	name, kind              string
	pkgs, versions, fixes   []string
	open, fixed, ignored, n int
}

func targetLines(affected []any) []string {
	var groups []*targetGroup
	byKey := map[string]*targetGroup{}
	for _, item := range affected {
		f, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, kind := str(f["target_name"]), str(f["target_kind"])
		g := byKey[kind+"\x00"+name]
		if g == nil {
			g = &targetGroup{name: name, kind: kind}
			byKey[kind+"\x00"+name] = g
			groups = append(groups, g)
		}
		g.n++
		switch str(f["status"]) {
		case "fixed":
			g.fixed++
		case "ignored":
			g.ignored++
		default:
			g.open++
		}
		g.pkgs = addUnique(g.pkgs, str(f["pkg"]))
		g.versions = addUnique(g.versions, str(f["version"]))
		g.fixes = addUnique(g.fixes, str(f["fixed_version"]))
	}
	var keys []string
	names := map[string][]string{}
	for _, g := range groups {
		rest := fmt.Sprintf("%s %s → %s", listOf(g.pkgs, "pkg"), span(g.versions), cmp.Or(span(g.fixes), "no fix"))
		if g.fixed > 0 || g.ignored > 0 {
			rest += fmt.Sprintf(" (open %d, fixed %d, ignored %d)", g.open, g.fixed, g.ignored)
		}
		key := g.kind + "\x00" + rest
		if _, ok := names[key]; !ok {
			keys = append(keys, key)
		}
		names[key] = append(names[key], g.name)
	}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		kind, rest, _ := strings.Cut(key, "\x00")
		out = append(out, targetsOf(names[key], kind)+": "+rest)
	}
	return out
}

func targetsOf(names []string, kind string) string {
	if len(names) <= 3 {
		return fmt.Sprintf("%s (%s)", strings.Join(names, ", "), kind)
	}
	return fmt.Sprintf("%d %ss: %s, %s, …", len(names), kind, names[0], names[1])
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func addUnique(list []string, s string) []string {
	if s == "" || slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

func listOf(names []string, unit string) string {
	switch {
	case len(names) == 0:
		return "no " + unit
	case len(names) <= 3:
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%d %ss: %s, %s, …", len(names), unit, names[0], names[1])
}

func span(vals []string) string {
	if len(vals) <= 2 {
		return strings.Join(vals, ", ")
	}
	s := slices.Clone(vals)
	slices.Sort(s)
	return s[0] + "…" + s[len(s)-1]
}

const (
	logTemplatesFrom = 50
	logTemplates     = 30
	logRare          = 10
	logTail          = 10
)

var levelRank = map[string]int{"error": 0, "warn": 1, "info": 2, "debug": 3}

const textLogScan = 5 << 20

var levelWords = []struct {
	re    *regexp.Regexp
	level string
}{
	{regexp.MustCompile(`(?i)\b(?:error|err|fatal|panic|critical|crit|exception|failed)\b`), "error"},
	{regexp.MustCompile(`(?i)\b(?:warn|warning)\b`), "warn"},
}

func compactTextLogs(text string) map[string]any {
	scanned := text
	if len(scanned) > textLogScan {
		scanned = scanned[len(scanned)-textLogScan:]
		scanned = scanned[strings.IndexByte(scanned, '\n')+1:]
	}
	var lines []any
	for raw := range strings.Lines(scanned) {
		raw = strings.TrimRight(raw, "\r\n")
		if raw == "" {
			continue
		}
		t, msg, _ := strings.Cut(raw, " ")
		if _, err := time.Parse(time.RFC3339Nano, t); err != nil {
			t, msg = "", raw
		}
		stream := ""
		if s, rest, ok := strings.Cut(msg, " "); ok && (s == "stdout" || s == "stderr") {
			stream, msg = s, rest
		}
		level := ""
		for _, w := range levelWords {
			if w.re.MatchString(msg) {
				level = w.level
				break
			}
		}
		lines = append(lines, map[string]any{"t": t, "source": stream, "level": level, "msg": msg})
	}
	pats, more := pickPatterns(logPatterns(lines))
	doc := map[string]any{"lines_total": len(lines)}
	if len(scanned) < len(text) {
		doc["scanned_bytes"], doc["total_bytes"] = len(scanned), len(text)
	}
	if more > 0 {
		doc["patterns_more"] = more
	}
	doc["patterns"] = pats
	tail := make([]string, 0, logTail)
	for _, l := range lines[max(0, len(lines)-logTail):] {
		m := l.(map[string]any)
		tail = append(tail, strings.TrimSpace(strings.Join([]string{str(m["t"]), str(m["source"]), str(m["msg"])}, " ")))
	}
	doc["lines"] = tail
	doc["lines_note"] = fmt.Sprintf("last %d lines; levels are guessed from words; narrow with since/until for raw text", len(tail))
	return doc
}

func compactLogs(doc map[string]any) {
	if hist, ok := doc["histogram"].([]any); ok {
		doc["histogram"] = histSummary(hist)
	}
	if sources, ok := doc["sources"].([]any); ok {
		doc["sources"] = slices.DeleteFunc(sources, func(s any) bool {
			m, ok := s.(map[string]any)
			return ok && fmt.Sprint(m["count"]) == "0"
		})
	}
	lines, _ := doc["lines"].([]any)
	if len(lines) <= logTemplatesFrom {
		if trimFields(lines) {
			doc["lines_note"] = fieldsNote
		}
		shareFields(doc, lines)
		return
	}
	pats, more := pickPatterns(logPatterns(lines))
	if more > 0 {
		doc["patterns_more"] = more
	}
	doc["patterns"] = pats
	tail := lines[len(lines)-logTail:]
	doc["lines"] = tail
	doc["lines_note"] = fmt.Sprintf("last %d of %d lines; patterns group all of them (narrow with q or levels for raw lines)", logTail, len(lines))
	if trimFields(tail) {
		doc["lines_note"] = doc["lines_note"].(string) + "; " + fieldsNote
	}
	shareFields(doc, tail)
}

const whoFieldsNote = "fields equal on every line of a who are in who_fields"

func shareFields(doc map[string]any, lines []any) {
	byWho := map[string][]map[string]any{}
	for _, item := range lines {
		l, ok := item.(map[string]any)
		if who := str(l["who"]); ok && who != "" {
			byWho[who] = append(byWho[who], l)
		}
	}
	shared := map[string]any{}
	for who, group := range byWho {
		if len(group) < 2 {
			continue
		}
		first, _ := group[0]["fields"].(map[string]any)
		common := map[string]any{}
		for k, v := range first {
			if !slices.ContainsFunc(group[1:], func(l map[string]any) bool {
				f, _ := l["fields"].(map[string]any)
				other, ok := f[k]
				return !ok || !reflect.DeepEqual(other, v)
			}) {
				common[k] = v
			}
		}
		if len(common) == 0 {
			continue
		}
		shared[who] = common
		for _, l := range group {
			f, _ := l["fields"].(map[string]any)
			for k := range common {
				delete(f, k)
			}
			if len(f) == 0 {
				delete(l, "fields")
			}
		}
	}
	if len(shared) == 0 {
		return
	}
	doc["who_fields"] = shared
	note, _ := doc["lines_note"].(string)
	doc["lines_note"] = strings.TrimPrefix(note+"; "+whoFieldsNote, "; ")
}

const (
	fieldInMsg = 4
	fieldsNote = "fields whose value is already in msg, who or level are left out"
)

var (
	whoKeys   = map[string]bool{"container": true, "service": true, "site": true, "unit": true, "host": true, "server": true}
	levelKeys = map[string]bool{"severity": true, "level": true, "lvl": true, "priority": true}
)

func trimFields(lines []any) bool {
	trimmed := false
	for _, item := range lines {
		l, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fields, ok := l["fields"].(map[string]any)
		if !ok {
			continue
		}
		msg, who, level := str(l["msg"]), str(l["who"]), str(l["level"])
		for k, v := range fields {
			val, ok := v.(string)
			if ok && val != "" && (whoKeys[k] && val == who || levelKeys[k] && val == level || len(val) >= fieldInMsg && hasToken(msg, val)) {
				delete(fields, k)
				trimmed = true
			}
		}
		if len(fields) == 0 {
			delete(l, "fields")
		}
	}
	return trimmed
}

func histSummary(hist []any) map[string]any {
	levels := map[string]int{}
	peakT, peak := "", 0
	for _, b := range hist {
		m, ok := b.(map[string]any)
		if !ok {
			continue
		}
		sum := 0
		for k, v := range m {
			if k == "t" {
				continue
			}
			var n int
			_, _ = fmt.Sscan(fmt.Sprint(v), &n)
			levels[k] += n
			sum += n
		}
		if sum > peak {
			peak, peakT = sum, str(m["t"])
		}
	}
	out := map[string]any{"levels": levels, "buckets": len(hist)}
	if peak > 0 {
		out["peak"] = map[string]any{"t": peakT, "count": peak}
	}
	return out
}

var logMasks = []struct {
	re  *regexp.Regexp
	sub string
}{
	{regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`), "<time>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "<uuid>"},
	{regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`), "<ip>"},
	{regexp.MustCompile(`(?i)\b[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){3,7}\b`), "<ip>"},
	{regexp.MustCompile(`(?i)\b0x[0-9a-f]+\b|\b[0-9a-f]{12,}\b`), "<hex>"},
	{regexp.MustCompile(`\d+(?:\.\d+)?`), "<n>"},
}

func logPattern(msg string) string {
	for _, m := range logMasks {
		msg = m.re.ReplaceAllString(msg, m.sub)
	}
	return msg
}

type logPat struct {
	Pattern string         `json:"pattern"`
	Count   int            `json:"count"`
	Level   string         `json:"level,omitempty"`
	Source  string         `json:"source,omitempty"`
	Who     string         `json:"who,omitempty"`
	Status  string         `json:"status,omitempty"`
	First   string         `json:"first"`
	Last    string         `json:"last"`
	Example map[string]any `json:"example"`
}

func logPatterns(lines []any) []*logPat {
	var pats []*logPat
	byKey := map[string]*logPat{}
	for _, item := range lines {
		l, ok := item.(map[string]any)
		if !ok {
			continue
		}
		p := &logPat{Pattern: logPattern(str(l["msg"])), Level: str(l["level"]), Source: str(l["source"]), Who: str(l["who"])}
		if fields, ok := l["fields"].(map[string]any); ok && fields["status"] != nil {
			p.Status = fmt.Sprint(fields["status"])
		}
		key := strings.Join([]string{p.Level, p.Source, p.Who, p.Status, p.Pattern}, "\x00")
		if have := byKey[key]; have != nil {
			p = have
		} else {
			p.First = str(l["t"])
			byKey[key] = p
			pats = append(pats, p)
		}
		p.Count++
		p.Last = str(l["t"])
		p.Example = map[string]any{"t": l["t"], "msg": l["msg"]}
		if id, ok := l["id"]; ok {
			p.Example["id"] = id
		}
	}
	slices.SortStableFunc(pats, func(a, b *logPat) int {
		return cmp.Or(cmp.Compare(rank(a.Level), rank(b.Level)), cmp.Compare(b.Count, a.Count))
	})
	return pats
}

func pickPatterns(pats []*logPat) ([]*logPat, int) {
	if len(pats) <= logTemplates {
		return pats, 0
	}
	keep := pats[:logTemplates-logRare]
	rest := slices.Clone(pats[logTemplates-logRare:])
	slices.SortStableFunc(rest, func(a, b *logPat) int { return cmp.Compare(a.Count, b.Count) })
	out := slices.Concat(keep, rest[:logRare])
	slices.SortStableFunc(out, func(a, b *logPat) int {
		return cmp.Or(cmp.Compare(rank(a.Level), rank(b.Level)), cmp.Compare(b.Count, a.Count))
	})
	return out, len(pats) - len(out)
}

func rank(level string) int {
	if r, ok := levelRank[level]; ok {
		return r
	}
	return len(levelRank)
}

func compactContainers(doc map[string]any) {
	items, _ := doc["items"].([]any)
	for _, item := range items {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id := str(c["image_id"]); id != "" && strings.HasSuffix(str(c["image"]), "@"+id) {
			delete(c, "image_id")
		}
		if fmt.Sprint(c["restart_loop"]) == "false" && fmt.Sprint(c["restart_count"]) == "0" && fmt.Sprint(c["recent_dies"]) == "0" {
			delete(c, "restart_loop")
			delete(c, "restart_count")
			delete(c, "recent_dies")
		}
		if str(c["state"]) == "running" && fmt.Sprint(c["exit_code"]) == "0" {
			delete(c, "exit_code")
		}
		for _, k := range []string{"created_at", "started_at", "finished_at"} {
			if ts, err := time.Parse(time.RFC3339Nano, str(c[k])); err == nil {
				c[k] = ts.UTC().Format(time.RFC3339)
			}
		}
		if nets, ok := c["networks"].([]any); ok {
			for i, n := range nets {
				if m, ok := n.(map[string]any); ok {
					nets[i] = strings.TrimSpace(str(m["name"]) + " " + str(m["ip"]))
				}
			}
		}
		if ports, ok := c["ports"].([]any); ok {
			for i, p := range ports {
				if m, ok := p.(map[string]any); ok {
					ports[i] = portText(m)
				}
			}
		}
	}
}

const eventsRecent = 10

type eventGroup struct {
	row         map[string]any
	actions     map[string]int
	codes       map[string]int
	n           int
	first, last time.Time
}

func compactEvents(doc map[string]any) {
	items, _ := doc["items"].([]any)
	var groups []*eventGroup
	byKey := map[string]*eventGroup{}
	for _, item := range items {
		e, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key := str(e["type"]) + "\x00" + cmp.Or(str(e["name"]), str(e["id"]))
		g := byKey[key]
		if g == nil {
			g = &eventGroup{row: map[string]any{}, actions: map[string]int{}, codes: map[string]int{}}
			for _, k := range []string{"type", "name", "id", "image", "runtime"} {
				if v := str(e[k]); v != "" {
					g.row[k] = v
				}
			}
			byKey[key] = g
			groups = append(groups, g)
		}
		g.n++
		g.actions[str(e["action"])]++
		if code, ok := e["exit_code"]; ok {
			g.codes[fmt.Sprint(code)]++
		}
		if at, err := time.Parse(time.RFC3339Nano, str(e["at"])); err == nil {
			if g.first.IsZero() || at.Before(g.first) {
				g.first = at
			}
			if at.After(g.last) {
				g.last = at
			}
		}
	}
	slices.SortStableFunc(groups, func(a, b *eventGroup) int { return cmp.Compare(b.n, a.n) })
	rows := make([]any, 0, len(groups))
	for _, g := range groups {
		g.row["events"], g.row["actions"] = g.n, g.actions
		if len(g.codes) > 0 {
			g.row["exit_codes"] = g.codes
		}
		if !g.first.IsZero() {
			g.row["first"], g.row["last"] = g.first.UTC().Format(time.RFC3339), g.last.UTC().Format(time.RFC3339)
		}
		rows = append(rows, g.row)
	}
	delete(doc, "items")
	doc["groups"] = rows
	doc["events_total"] = len(items)
	doc["recent"] = items[:min(eventsRecent, len(items))]
	doc["recent_note"] = "newest events as they came; groups count every event in this page"
}

var libraryManifestKeep = []string{"slug", "name", "version", "category", "description", "requirements", "needs"}

func compactLibraryApps(doc map[string]any) {
	items, _ := doc["items"].([]any)
	for i, item := range items {
		a, ok := item.(map[string]any)
		if !ok {
			continue
		}
		row := map[string]any{"catalog": a["catalog"], "installed": a["installed"]}
		if m, ok := a["manifest"].(map[string]any); ok {
			for _, k := range libraryManifestKeep {
				if v, ok := m[k]; ok {
					row[k] = v
				}
			}
		}
		if params, ok := a["params"].([]any); ok && len(params) > 0 {
			row["params"] = paramLines(params)
		}
		items[i] = row
	}
}

func paramLines(params []any) []string {
	out := make([]string, 0, len(params))
	for _, item := range params {
		p, ok := item.(map[string]any)
		if !ok {
			continue
		}
		line := str(p["name"])
		if p["required"] == true {
			line += "*"
		}
		line += ": " + cmp.Or(str(p["type"]), "string")
		if p["secret"] == true {
			line += ", secret"
		}
		if n := fmt.Sprint(p["generate"]); n != "0" && n != "<nil>" {
			line += ", random if empty"
		}
		if enum, ok := p["enum"].([]any); ok && len(enum) > 0 {
			line += fmt.Sprintf(", one of %v", enum)
		}
		if d, ok := p["default"]; ok && d != nil && d != "" {
			line += fmt.Sprintf(" = %v", d)
		}
		if title := str(p["title"]); title != "" {
			line += " (" + title + ")"
		}
		out = append(out, line)
	}
	return out
}

func hasToken(s, tok string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], tok)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(tok)
		if (start == 0 || tokenEdge(s[start-1])) && (end == len(s) || tokenEdge(s[end])) {
			return true
		}
		i = start + 1
	}
}

func tokenEdge(b byte) bool {
	return strings.IndexByte(" \t\n\"'(),;[]<>=", b) >= 0
}

const resolvedKept = 5

func compactAlerts(doc map[string]any) {
	if firing, ok := doc["firing"].([]any); ok {
		doc["firing_count"] = len(firing)
		pending := 0
		for _, item := range firing {
			if m, ok := item.(map[string]any); ok {
				if m["pending"] == true {
					pending++
				}
				delete(m, "status")
				delete(m, "link")
				if m["pending"] == false {
					delete(m, "pending")
				}
				if fmt.Sprint(m["notifications"]) == "0" {
					delete(m, "notifications")
				}
			}
		}
		if pending > 0 {
			doc["pending_count"] = pending
		}
	}
	if resolved, ok := doc["resolved"].([]any); ok {
		slices.SortStableFunc(resolved, func(a, b any) int {
			return strings.Compare(resolvedAt(b), resolvedAt(a))
		})
		kept := resolved[:min(len(resolved), resolvedKept)]
		for i, item := range kept {
			kept[i] = pick(item, "id", "rule_kind", "severity", "title", "started_at", "resolved_at")
		}
		doc["resolved"] = kept
		if n := len(resolved) - len(kept); n > 0 {
			doc["resolved_more"] = fmt.Sprintf("%d older resolved incidents left out", n)
		}
	}
	if rules, ok := doc["rules"].([]any); ok {
		lines := []string{}
		var kinds []string
		count := map[string]int{}
		for _, item := range rules {
			r, ok := item.(map[string]any)
			switch {
			case !ok:
			case plainRule(r):
				k := str(r["kind"])
				if count[k] == 0 {
					kinds = append(kinds, k)
				}
				count[k]++
			default:
				lines = append(lines, ruleLine(r))
			}
		}
		doc["rules"] = lines
		if len(kinds) > 0 {
			n := 0
			for i, k := range kinds {
				n += count[k]
				if count[k] > 1 {
					kinds[i] = fmt.Sprintf("%s x%d", k, count[k])
				}
			}
			doc["plain_rules"] = fmt.Sprintf("%d: %s", n, strings.Join(kinds, ", "))
		}
		doc["rules_format"] = "rules: each rule that differs from the default, as id kind severity: expression; then what differs: off, firing count, name, " +
			"channels (no channels: panel only = nothing is sent). plain_rules: kinds of the other rules (enabled, default channels, not firing). " +
			"Ids, severity and expression of every rule: detail=full"
	}
}

func plainRule(r map[string]any) bool {
	ch, _ := r["channels"].([]any)
	n := fmt.Sprint(r["firing"])
	return r["enabled"] != false && (n == "0" || n == "<nil>") && str(r["name"]) == "" && len(ch) == 0 && r["channels_only"] != true
}

func ruleLine(r map[string]any) string {
	line := fmt.Sprintf("%s %s %s: %s", str(r["id"]), str(r["kind"]), str(r["severity"]), str(r["expression"]))
	if r["enabled"] == false {
		line += "; off"
	}
	if n := fmt.Sprint(r["firing"]); n != "0" && n != "<nil>" {
		line += "; firing " + n
	}
	if name := str(r["name"]); name != "" {
		line += fmt.Sprintf("; name %q", name)
	}
	if ch, _ := r["channels"].([]any); len(ch) > 0 {
		names := make([]string, 0, len(ch))
		for _, c := range ch {
			names = append(names, fmt.Sprint(c))
		}
		line += "; channels " + strings.Join(names, ",")
		if r["channels_only"] == true {
			line += " only"
		}
	} else if r["channels_only"] == true {
		line += "; no channels: panel only"
	}
	return line
}

func resolvedAt(v any) string {
	m, _ := v.(map[string]any)
	return cmp.Or(str(m["resolved_at"]), str(m["started_at"]))
}

func pick(v any, keys ...string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if x, ok := m[k]; ok {
			out[k] = x
		}
	}
	return out
}

const optionsInline = 6

func compactChannelServices(doc map[string]any) {
	services, ok := doc["services"].([]any)
	if !ok {
		return
	}
	lines := make([]string, 0, len(services))
	for _, item := range services {
		s, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fields, _ := s["fields"].([]any)
		parts := make([]string, 0, len(fields))
		for _, f := range fields {
			fm, ok := f.(map[string]any)
			if !ok {
				continue
			}
			part := str(fm["key"])
			if fm["required"] == true {
				part += "*"
			}
			var notes []string
			if fm["secret"] == true {
				notes = append(notes, "secret")
			}
			if t := str(fm["type"]); t != "" && t != "string" {
				notes = append(notes, t)
			}
			if opts, _ := fm["options"].([]any); len(opts) > 0 && len(opts) <= optionsInline {
				names := make([]string, 0, len(opts))
				for _, o := range opts {
					names = append(names, str(o))
				}
				notes = append(notes, strings.Join(names, "|"))
			}
			if len(notes) > 0 {
				part += " (" + strings.Join(notes, ", ") + ")"
			}
			parts = append(parts, part)
		}
		lines = append(lines, str(s["scheme"])+": "+strings.Join(parts, ", "))
	}
	doc["services"] = lines
	doc["fields"] = "scheme: field keys for createAlertChannel fields; * required; detail=full adds descriptions and defaults"
}

func portText(m map[string]any) string {
	out := fmt.Sprint(m["private"])
	if pub := fmt.Sprint(m["public"]); m["public"] != nil && pub != "0" {
		out = pub + "->" + out
		if ip := str(m["ip"]); ip != "" {
			out = ip + ":" + out
		}
	}
	if proto := str(m["protocol"]); proto != "" {
		out += "/" + proto
	}
	return out
}

var (
	hostnameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,62}$`)
	versionRe  = regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+-]{0,62}$`)
)

func compactNodes(doc map[string]any) {
	items, ok := doc["items"].([]any)
	if !ok {
		return
	}
	lines := make([]any, 0, len(items))
	for _, item := range items {
		n, ok := item.(map[string]any)
		if !ok {
			lines = append(lines, item)
			continue
		}
		line := str(n["id"]) + " " + str(n["name"])
		host, _ := n["host"].(map[string]any)
		if h := str(host["hostname"]); hostnameRe.MatchString(h) && h != str(n["name"]) {
			line += " (host " + h + ")"
		}
		switch v := str(n["version"]); {
		case v == "":
			line += " version unknown"
		case versionRe.MatchString(v):
			line += " " + v
		default:
			line += fmt.Sprintf(" version %q", v)
		}
		if n["online"] == true {
			line += " online"
		} else {
			line += " offline"
			if seen := str(n["last_seen"]); seen != "" {
				line += ", last seen " + seen
			}
		}
		if c := str(n["compat"]); c != "" && c != "current" {
			line += "; compat " + c
		}
		if e := str(n["error"]); e != "" {
			line += fmt.Sprintf("; error %q", e)
		}
		lines = append(lines, line)
	}
	doc["items"] = lines
	doc["items_format"] = "id name (host <hostname> when it differs) version online|offline; then compat when not current, error. " +
		"node takes the id or the name. Host, runtimes, addresses: detail=full"
}
