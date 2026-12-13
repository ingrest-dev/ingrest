package mcpserver

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	briefDescMax = 200
	briefArgsMax = 8
)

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

func argSummary(schema map[string]any) string {
	props, req := schemaProps(schema)
	var out []string
	for _, n := range orderedNames(props, req) {
		if hiddenArgs[n] {
			continue
		}
		if req[n] {
			n += "*"
		}
		out = append(out, n)
	}
	if len(out) > briefArgsMax {
		out = append(out[:briefArgsMax], fmt.Sprintf("+%d more", len(out)-briefArgsMax))
	}
	return strings.Join(out, ", ")
}

type brief struct {
	defs  map[string]any
	queue []string
	seen  map[string]bool
	b     strings.Builder
}

func briefSchema(schema map[string]any) string {
	defs, _ := schema["$defs"].(map[string]any)
	w := &brief{defs: defs, seen: map[string]bool{}}
	w.fields(schema, "")
	for len(w.queue) > 0 {
		name := w.queue[0]
		w.queue = w.queue[1:]
		def, _ := w.defs[name].(map[string]any)
		fmt.Fprintf(&w.b, "%s:\n", name)
		w.fields(def, "  ")
	}
	return strings.TrimRight(w.b.String(), "\n")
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
	if !w.seen[name] {
		w.seen[name] = true
		w.queue = append(w.queue, name)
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
		if strings.Contains(t, "|") || strings.Contains(t, " ") {
			t = "(" + t + ")"
		}
		return t + "[]"
	case "object":
		if inner, ok := p["properties"].(map[string]any); ok && len(inner) > 0 {
			var b strings.Builder
			sub := &brief{defs: w.defs, seen: w.seen}
			sub.fields(p, "")
			b.WriteString("{")
			b.WriteString(strings.Join(strings.Split(strings.TrimRight(sub.b.String(), "\n"), "\n"), "; "))
			b.WriteString("}")
			w.queue = append(w.queue, sub.queue...)
			return b.String()
		}
		if ap, ok := p["additionalProperties"].(map[string]any); ok {
			return "map of " + w.typeOf(ap)
		}
		return "object"
	}
	return "any"
}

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
