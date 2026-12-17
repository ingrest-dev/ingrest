package mcpserver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	idDocs = "01a2818e-0000-7000-8000-000000000001"
	idAPI  = "01a2818e-0000-7000-8000-000000000002"
	idAPI2 = "01a2818e-0000-7000-8000-000000000003"
	idEdge = "01a2818e-0000-7000-8000-000000000004"
)

func TestNamesAsIDs(t *testing.T) {
	nameLists["listThings"] = nameList{resolve: true, also: []string{"spec", "domains"}}
	t.Cleanup(func() { delete(nameLists, "listThings") })
	s, exec, _ := newTestServer(t)
	p := destroyer()
	if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: idEdge, Name: "edge2", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	items, _ := json.Marshal(map[string]any{"items": []any{
		map[string]any{"id": idDocs, "name": "docs", "spec": map[string]any{"domains": []any{"docs.example.com"}}},
		map[string]any{"id": idAPI, "name": "api"},
		map[string]any{"id": idAPI2, "name": "api2", "spec": map[string]any{"domains": []any{"api"}}},
		map[string]any{"id": "sys-1", "name": "system"},
	}})
	exec.reply = string(items)
	for _, c := range []struct {
		args  map[string]any
		calls []string
		err   string
	}{
		{map[string]any{"id": "docs"}, []string{"GET /things", "GET /things/" + idDocs}, ""},
		{map[string]any{"id": "docs.example.com"}, []string{"GET /things", "GET /things/" + idDocs}, ""},
		{map[string]any{"id": idAPI}, []string{"GET /things/" + idAPI}, ""},
		{map[string]any{"id": "sys-1"}, []string{"GET /things", "GET /things/sys-1"}, ""},
		{map[string]any{"id": "nope"}, []string{"GET /things"}, `id "nope" is no id or name; names: docs, api, api2, system; listThings shows them`},
		{map[string]any{"id": "api"}, []string{"GET /things"}, `id "api" matches 2: api (` + idAPI + `), api2 (` + idAPI2 + `); pass the id`},
		{map[string]any{"id": idDocs, "node": "local"}, []string{"GET /things/" + idDocs}, ""},
		{map[string]any{"id": idDocs, "node": "edge2"}, []string{"GET /things/" + idDocs}, ""},
		{map[string]any{"id": idDocs, "node": "edge3"}, nil, `node "edge3" is no id or name; names: edge2, local; nodes_list shows them`},
	} {
		exec.calls, exec.nodes = nil, nil
		out, isErr := call(t, s, p, "getThing", c.args)
		if !slices.Equal(exec.calls, c.calls) || isErr != (c.err != "") || c.err != "" && out != c.err {
			t.Fatalf("%v: %v %v %s", c.args, exec.calls, isErr, out)
		}
		if c.args["node"] == "edge2" && exec.nodes[0] != idEdge {
			t.Fatalf("node name sent as its id: %v", exec.nodes)
		}
	}
	exec.calls = nil
	out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "docs"})
	var plan map[string]any
	if isErr || json.Unmarshal([]byte(out), &plan) != nil || plan["plan_id"] == nil {
		t.Fatalf("plan by name: %s", out)
	}
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"plan_id": plan["plan_id"]}); isErr {
		t.Fatalf("apply: %s", out)
	}
	if w := exec.writes(); len(w) != 1 || w[0] != "POST /things/"+idDocs+"/wipe" {
		t.Fatalf("plan holds the id: %v", w)
	}
	exec.calls = nil
	if out, isErr := call(t, s, p, "wipeThing", map[string]any{"id": "docs"}); isErr || !strings.Contains(out, "plan_id") {
		t.Fatalf("second plan: %s", out)
	}
	var tl *tool
	for _, x := range s.allTools() {
		if x.def.Name == "getThing" {
			tl = x
		}
	}
	desc, _ := tl.props["id"].(map[string]any)["description"].(string)
	if !strings.HasSuffix(desc, nameHint+". From listThings") || !strings.Contains(argSummary(tl.schema), "id* (id or name from listThings)") {
		t.Fatalf("id described as id or name: %q %s", desc, argSummary(tl.schema))
	}
}
