package mcpserver

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

const (
	briefDescMax = 200
	briefArgsMax = 8
)

var fromList = regexp.MustCompile(`(?:^|\. )From ([a-z][A-Za-z0-9_]+)$`)

var hiddenArgs = map[string]bool{planIDArg: true, keyArg: true, nodeArg: true}

var hiddenDetail = map[string]bool{planIDArg: true}

func schemaProps(schema map[string]any) (map[string]any, map[string]bool) {
	props, _ := schema["properties"].(map[string]any)
	req := map[string]bool{}
	switch r := schema["required"].(type) {
	case []string:
		for _, n := range r {
			req[n] = true
		}
	case []any:
		for _, n := range r {
			req[fmt.Sprint(n)] = true
		}
	}
	return props, req
}

func orderedNames(props map[string]any, req map[string]bool) []string {
	names := slices.Sorted(maps.Keys(props))
	slices.SortStableFunc(names, func(a, b string) int {
		switch {
		case req[a] == req[b]:
			return 0
		case req[a]:
			return -1
		}
		return 1
	})
	return names
}

func listRefs(schema map[string]any) []string {
	props, req := schemaProps(schema)
	var out []string
	for _, n := range orderedNames(props, req) {
		p, _ := props[n].(map[string]any)
		d, _ := p["description"].(string)
		if m := fromList.FindStringSubmatch(d); m != nil && !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

func argSummary(schema map[string]any) string {
	props, req := schemaProps(schema)
	var out []string
	for _, n := range orderedNames(props, req) {
		if hiddenArgs[n] {
			continue
		}
		p, _ := props[n].(map[string]any)
		if req[n] {
			n += "*"
		}
		if d, _ := p["description"].(string); d != "" {
			if m := fromList.FindStringSubmatch(d); m != nil && strings.Contains(d, nameHint+". From ") {
				n += " (id or name from " + m[1] + ")"
			} else if m != nil {
				n += " (from " + m[1] + ")"
			}
		}
		out = append(out, n)
	}
	if len(out) > briefArgsMax {
		out = append(out[:briefArgsMax], fmt.Sprintf("+%d more", len(out)-briefArgsMax))
	}
	return strings.Join(out, ", ")
}

const (
	briefDepth    = 1
	briefNamesMax = 24
)

type queued struct {
	name  string
	depth int
}

type brief struct {
	defs  map[string]any
	queue []queued
	seen  map[string]bool
	depth int
	cut   bool
	b     strings.Builder
}

func briefSchema(schema map[string]any) (string, bool) {
	w := newBrief(schema)
	w.fields(schema, "")
	w.drain()
	return strings.TrimRight(w.b.String(), "\n"), w.cut
}

func briefTypes(schema map[string]any, names []string) (string, []string) {
	w := newBrief(schema)
	var unknown []string
	for _, asked := range names {
		n := w.resolve(schema, asked)
		if n == "" {
			unknown = append(unknown, asked)
			continue
		}
		if !w.seen[n] {
			w.seen[n] = true
			w.queue = append(w.queue, queued{n, briefDepth})
		}
	}
	w.drain()
	return strings.TrimRight(w.b.String(), "\n"), unknown
}

func (w *brief) resolve(schema map[string]any, asked string) string {
	names := w.typeNames()
	for _, n := range names {
		if strings.EqualFold(n, asked) {
			return n
		}
	}
	if n := w.fieldType(schema, asked); n != "" {
		return n
	}
	for _, d := range names {
		def, _ := w.defs[d].(map[string]any)
		if n := w.fieldType(def, asked); n != "" {
			return n
		}
	}
	var hits []string
	low := strings.ToLower(asked)
	for _, n := range names {
		if l := strings.ToLower(n); strings.HasSuffix(low, l) || strings.HasSuffix(l, low) {
			hits = append(hits, n)
		}
	}
	if len(hits) == 1 {
		return hits[0]
	}
	return ""
}

func (w *brief) fieldType(schema map[string]any, field string) string {
	props, _ := schemaProps(schema)
	for name, p := range props {
		pm, _ := p.(map[string]any)
		if !strings.EqualFold(name, field) || pm == nil {
			continue
		}
		if items, ok := pm["items"].(map[string]any); ok {
			pm = items
		}
		ref, _ := pm["$ref"].(string)
		n := strings.TrimPrefix(ref, "#/$defs/")
		if def, ok := w.defs[n].(map[string]any); ok && w.inline(def) == "" {
			return n
		}
	}
	return ""
}

func newBrief(schema map[string]any) *brief {
	defs, _ := schema["$defs"].(map[string]any)
	return &brief{defs: defs, seen: map[string]bool{}}
}

func (w *brief) typeNames() []string {
	var out []string
	for n, d := range w.defs {
		if def, _ := d.(map[string]any); w.inline(def) == "" {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (w *brief) drain() {
	for len(w.queue) > 0 {
		q := w.queue[0]
		w.queue = w.queue[1:]
		def, _ := w.defs[q.name].(map[string]any)
		fmt.Fprintf(&w.b, "%s:\n", q.name)
		w.depth = q.depth
		w.fields(def, "  ")
	}
}

func (w *brief) fields(schema map[string]any, indent string) {
	props, req := schemaProps(schema)
	for _, n := range orderedNames(props, req) {
		if hiddenDetail[n] && indent == "" {
			continue
		}
		p, _ := props[n].(map[string]any)
		mark := ""
		if req[n] {
			mark = "*"
		}
		line := fmt.Sprintf("%s%s%s: %s", indent, n, mark, w.typeOf(p))
		if d := briefDesc(p); d != "" {
			line += " - " + d
		}
		w.b.WriteString(line)
		w.b.WriteByte('\n')
	}
}

func fieldNames(def map[string]any) string {
	props, req := schemaProps(def)
	names := orderedNames(props, req)
	out := make([]string, 0, min(len(names), briefNamesMax)+1)
	for _, n := range names[:min(len(names), briefNamesMax)] {
		if req[n] {
			n += "*"
		}
		out = append(out, n)
	}
	if len(names) > briefNamesMax {
		out = append(out, fmt.Sprintf("+%d", len(names)-briefNamesMax))
	}
	return "{" + strings.Join(out, ", ") + "}"
}

func briefDesc(p map[string]any) string {
	d, _ := p["description"].(string)
	d = cut(strings.Join(strings.Fields(d), " "), briefDescMax)
	if ex, ok := p["examples"].([]any); ok && len(ex) > 0 {
		d = strings.TrimSpace(d + " e.g. " + jsonText(ex[0]))
	}
	return d
}

func jsonText(v any) string {
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return string(mustJSON(v))
}

func (w *brief) ref(p map[string]any) string {
	ref, _ := p["$ref"].(string)
	name := strings.TrimPrefix(ref, "#/$defs/")
	if name == "" {
		return ""
	}
	def, _ := w.defs[name].(map[string]any)
	if t := w.inline(def); t != "" {
		return t
	}
	if w.depth >= briefDepth {
		w.cut = true
		return name + fieldNames(def)
	}
	if !w.seen[name] {
		w.seen[name] = true
		w.queue = append(w.queue, queued{name, w.depth + 1})
	}
	return name
}

func (w *brief) inline(def map[string]any) string {
	if def == nil {
		return ""
	}
	if _, ok := def["properties"]; ok {
		return ""
	}
	if def["type"] == "object" && def["additionalProperties"] == nil {
		return ""
	}
	return w.typeOf(def)
}

func (w *brief) typeOf(p map[string]any) string {
	if p == nil {
		return "any"
	}
	if t := w.ref(p); t != "" {
		return t
	}
	if enum, ok := p["enum"].([]any); ok && len(enum) > 0 {
		parts := make([]string, 0, len(enum))
		for _, e := range enum {
			parts = append(parts, jsonText(e))
		}
		return strings.Join(parts, "|")
	}
	typ := p["type"]
	if list, ok := typ.([]any); ok {
		for _, x := range list {
			if x != "null" {
				typ = x
				break
			}
		}
	}
	switch typ {
	case "string":
		if f, _ := p["format"].(string); f != "" && f != "int64" {
			return f
		}
		if pat, _ := p["pattern"].(string); pat != "" && len(pat) <= maxBriefPattern {
			return "string /" + pat + "/"
		}
		return "string"
	case "integer":
		return "int" + bounds(p)
	case "number":
		return "number" + bounds(p)
	case "boolean":
		return "bool"
	case "array":
		items, _ := p["items"].(map[string]any)
		t := w.typeOf(items)
		if !strings.HasSuffix(t, "}") && (strings.Contains(t, "|") || strings.Contains(t, " ")) {
			t = "(" + t + ")"
		}
		return t + "[]"
	case "object":
		if inner, ok := p["properties"].(map[string]any); ok && len(inner) > 0 {
			var b strings.Builder
			sub := &brief{defs: w.defs, seen: w.seen, depth: w.depth}
			sub.fields(p, "")
			b.WriteString("{")
			b.WriteString(strings.Join(strings.Split(strings.TrimRight(sub.b.String(), "\n"), "\n"), "; "))
			b.WriteString("}")
			w.queue = append(w.queue, sub.queue...)
			w.cut = w.cut || sub.cut
			return b.String()
		}
		if ap, ok := p["additionalProperties"].(map[string]any); ok {
			return "map of " + w.typeOf(ap)
		}
		return "object"
	}
	return "any"
}

const maxBriefPattern = 64

func bounds(p map[string]any) string {
	lo, hasLo := p["minimum"]
	hi, hasHi := p["maximum"]
	switch {
	case hasLo && hasHi:
		return fmt.Sprintf(" %v..%v", lo, hi)
	case hasLo && fmt.Sprint(lo) != "0":
		return fmt.Sprintf(" >=%v", lo)
	case hasHi:
		return fmt.Sprintf(" <=%v", hi)
	}
	return ""
}

var locStep = regexp.MustCompile(`([^.\[\]]+)|\[(\d+)\]`)

func typeAt(schema map[string]any, loc string) string {
	w := newBrief(schema)
	cur, name := schema, ""
	for _, m := range locStep.FindAllStringSubmatch(loc, -1) {
		if m[2] != "" {
			cur, _ = cur["items"].(map[string]any)
		} else {
			props, _ := schemaProps(cur)
			cur, _ = props[m[1]].(map[string]any)
		}
		if cur == nil {
			return ""
		}
		name = ""
		if ref, _ := cur["$ref"].(string); ref != "" {
			name = strings.TrimPrefix(ref, "#/$defs/")
			cur, _ = w.defs[name].(map[string]any)
		}
	}
	if name == "" || w.inline(cur) != "" {
		return ""
	}
	w.depth = briefDepth
	props, req := schemaProps(cur)
	var out []string
	for _, n := range orderedNames(props, req)[:min(len(props), briefNamesMax)] {
		p, _ := props[n].(map[string]any)
		typ := w.typeOf(p)
		if req[n] {
			n += "*"
		}
		if req[n[:len(n)-1]] || strings.Contains(typ, "{") {
			n += ": " + typ
		}
		out = append(out, n)
	}
	return name + "{" + strings.Join(out, ", ") + "}"
}
