package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func golden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(want)) != string(got) {
		t.Fatalf("%s changed:\n%s", name, got)
	}
}

func TestToolSchemasStable(t *testing.T) {
	s, _, _ := newTestServer(t)
	out := map[string]any{}
	for _, tl := range s.allTools() {
		entry := map[string]any{"schema": tl.def.InputSchema}
		if tl.nodeDef != nil {
			entry["node"] = tl.nodeDef.InputSchema
		}
		out[tl.def.Name] = entry
	}
	for _, remotes := range []bool{false, true} {
		v := s.compactView(fullPrincipal(), s.Settings(t.Context()), Conn{Profile: ProfileCompact}, remotes)
		for _, m := range v.metaTools() {
			out["meta:"+m.def.Name] = m.def.InputSchema
		}
	}
	golden(t, "tool_schemas.json", out)
	for _, tl := range s.allTools() {
		if tl.nodeDef != nil {
			if _, ok := tl.def.InputSchema.(map[string]any)["properties"].(map[string]any)[nodeArg]; ok {
				t.Fatalf("%s: the node argument leaked into the local schema", tl.def.Name)
			}
		}
	}
}

func TestFitShapes(t *testing.T) {
	s, _, _ := newTestServer(t)
	var tl *tool
	for _, x := range s.allTools() {
		if x.def.Name == "listThings" {
			tl = x
		}
	}
	strs := func(n, size int, c string) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = strings.Repeat(c, size)
		}
		return out
	}
	shapes := []struct {
		name string
		doc  func() map[string]any
	}{
		{"items", func() map[string]any { return map[string]any{"items": strs(40, 30, "i"), "total": 40} }},
		{"largest array", func() map[string]any {
			return map[string]any{"a": strs(5, 30, "a"), "b": strs(40, 30, "b"), "note": "keep"}
		}},
		{"tied arrays", func() map[string]any { return map[string]any{"b": strs(30, 30, "b"), "a": strs(30, 30, "a")} }},
		{"longest string", func() map[string]any {
			return map[string]any{"msg": strings.Repeat("m", 3000), "short": "x", "mid": strings.Repeat("d", 200)}
		}},
		{"string beside a small array", func() map[string]any {
			return map[string]any{"content": strings.Repeat("c", 3000), "list": strs(2, 5, "l")}
		}},
		{"nothing fits", func() map[string]any {
			return map[string]any{"a": strings.Repeat("a", 900), "b": strings.Repeat("b", 900), "c": strs(3, 300, "c")}
		}},
		{"unicode", func() map[string]any { return map[string]any{"text": strings.Repeat("я\n\"", 900)} }},
	}
	out := map[string]any{}
	for _, sh := range shapes {
		for _, limit := range []int{400, 700, 1200, 2500} {
			for _, offset := range []int{0, 7} {
				doc := sh.doc()
				size := len(mustJSON(doc))
				ok := fit(tl, doc, offset, size, limit)
				key := sh.name + "/" + itoa(limit) + "/" + itoa(offset)
				if ok {
					out[key] = string(mustJSON(doc))
				} else {
					out[key] = false
				}
			}
		}
	}
	golden(t, "fit_shapes.json", out)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
