package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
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
	reader := &auth.Principal{Source: auth.SourceToken, Actor: "token:r", TokenID: "r", Scopes: []string{"things:read"}}
	exec.calls, exec.nodes = nil, nil
	if out, isErr := call(t, s, reader, "getThing", map[string]any{"id": idDocs, "node": "edge2"}); isErr || strings.Contains(out, "edge2,") || exec.nodes[0] != "edge2" {
		t.Fatalf("a caller without nodes:read gets no node names: %s %v", out, exec.nodes)
	}
	if out, _ := call(t, s, reader, "getThing", map[string]any{"id": idDocs, "node": "edge3"}); strings.Contains(out, "names:") {
		t.Fatalf("node names leaked: %s", out)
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

type listExec struct{ list string }

func (e listExec) Execute(_ context.Context, _ *auth.Principal, c api.Call) (int, []byte, error) {
	if c.Target == "/things" {
		return http.StatusOK, []byte(e.list), nil
	}
	return http.StatusNotFound, []byte(`{"status":404,"detail":"not found"}`), nil
}

func TestNotFoundNameHint(t *testing.T) {
	nameLists["listThings"] = nameList{}
	t.Cleanup(func() { delete(nameLists, "listThings") })
	s, _, _ := newTestServer(t)
	p := fullPrincipal()
	s.exec = listExec{`{"items":[{"id":"3f2a9c0e1b7d4a5e9f","name":"greet-web-1"},{"id":"b71e04aa","name":"greet-worker-1"},{"id":"c1","name":"db"}]}`}
	for _, c := range []struct{ id, want string }{
		{"greet", `"hint":"id \"greet\" is not there; names that contain it: greet-web-1 (3f2a9c0e1b7d…), greet-worker-1 (b71e04aa); listThings shows them"`},
		{"zzz", `"hint":"id \"zzz\" is not there; names: greet-web-1, greet-worker-1, db; listThings shows them"`},
		{idDocs, `{"status":404,"detail":"not found"}`},
	} {
		out, isErr := call(t, s, p, "getThing", map[string]any{"id": c.id})
		if !isErr || !strings.Contains(out, c.want) {
			t.Fatalf("%s: %s", c.id, out)
		}
	}
}

type refusingExec struct {
	status int
	err    error
	calls  *[]string
}

func (e refusingExec) Execute(_ context.Context, _ *auth.Principal, c api.Call) (int, []byte, error) {
	*e.calls = append(*e.calls, c.Method+" "+c.Target)
	if c.Target == "/things" {
		if e.status == http.StatusOK {
			return http.StatusOK, []byte(`{"items":[{"id":"` + idDocs + `","name":"docs"}]}`), nil
		}
		return e.status, []byte(`{"status":` + strconv.Itoa(e.status) + `}`), e.err
	}
	return http.StatusOK, []byte(`{"id":"` + strings.TrimPrefix(c.Target, "/things/") + `"}`), nil
}

func TestNameListRefused(t *testing.T) {
	nameLists["listThings"] = nameList{resolve: true}
	t.Cleanup(func() { delete(nameLists, "listThings") })
	s, _, _ := newTestServer(t)
	p := destroyer()
	for _, c := range []struct {
		name   string
		status int
		err    error
		id     string
		want   string
		calls  []string
	}{
		{"list forbidden", http.StatusForbidden, nil, "docs", `id "docs": names come from listThings, which this caller cannot read; pass the id`, []string{"GET /things"}},
		{"list broken", http.StatusInternalServerError, nil, "docs", `id "docs": names come from listThings, which failed (status 500); pass the id`, []string{"GET /things"}},
		{"node down", 0, errors.New("node edge2 is offline"), "docs", `id "docs": names come from listThings, which failed (node edge2 is offline); pass the id`, []string{"GET /things"}},
		{"forbidden list, uuid id", http.StatusForbidden, nil, idDocs, `"id":"` + idDocs + `"`, []string{"GET /things/" + idDocs}},
		{"list readable again", http.StatusOK, nil, "docs", `"id":"` + idDocs + `"`, []string{"GET /things", "GET /things/" + idDocs}},
	} {
		var calls []string
		s.exec = refusingExec{status: c.status, err: c.err, calls: &calls}
		out, isErr := call(t, s, p, "getThing", map[string]any{"id": c.id})
		if isErr != strings.Contains(c.want, "pass the id") || !strings.Contains(out, c.want) || !slices.Equal(calls, c.calls) {
			t.Fatalf("%s: %v %s %v", c.name, isErr, out, calls)
		}
	}
}
