package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func addStartTools(s *Server) {
	api.Register(s.reg, api.Op{ID: "getServerReport", Method: http.MethodGet, Path: "/report", Tag: "Report", Scope: "report:read", ReadOnly: true, Summary: "Server report"}, func(context.Context, *struct{}) (*struct{}, error) {
		return nil, nil
	})
	api.Register(s.reg, api.Op{ID: "getPanelDoctor", Method: http.MethodGet, Path: "/panel/doctor", Tag: "Panel", Scope: "panel:read", Sudo: true, ReadOnly: true, Summary: "Doctor"}, func(context.Context, *struct{}) (*struct{}, error) {
		return nil, nil
	})
}

func TestInstructionsGuide(t *testing.T) {
	s, _, _ := newTestServer(t)
	addStartTools(s)
	for _, name := range []string{"edge2", "odd name", "box", "never-enrolled"} {
		fp := "fp-" + name
		if name == "never-enrolled" {
			fp = ""
		}
		if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "id-" + strings.ReplaceAll(name, " ", "-"), Name: name, Fingerprint: fp, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	remotes := true
	s.deps.Remotes = func(context.Context) bool { return remotes }
	token := func(scopes ...string) *auth.Principal {
		return &auth.Principal{Source: auth.SourceToken, Actor: "token:g", TokenID: "g", Scopes: scopes}
	}
	named := `To act on another server pass node with its name: box, edge2, "odd name". nodes_list shows their ids and state.`
	generic := "To act on another server pass node with an id or name from nodes_list."
	for _, step := range []struct {
		name            string
		p               *auth.Principal
		c               Conn
		remotes         bool
		nodes           string
		report, doctor  bool
		withoutAnyNodes bool
	}{
		{"all scopes", token("*"), compact, true, named, true, false, false},
		{"sudo adds doctor", token("*", "sudo"), compact, true, named, true, true, false},
		{"full profile", token("*", "sudo"), full, true, named, true, true, false},
		{"no nodes scope", token("report:read", "panel:read"), compact, true, generic, true, false, false},
		{"no remotes", token("*", "sudo"), compact, false, "", true, true, true},
		{"toolsets without report", token("*", "sudo"), Conn{Profile: ProfileCompact, Toolsets: []string{"panel"}}, true, named, false, true, false},
		{"all scopes again", token("*"), compact, true, named, true, false, false},
	} {
		remotes = step.remotes
		text := session(t, s, step.p, step.c).InitializeResult().Instructions
		if step.nodes != "" && !strings.Contains(text, step.nodes) {
			t.Fatalf("%s: want %q in %s", step.name, step.nodes, text)
		}
		if step.withoutAnyNodes && strings.Contains(text, "another server") {
			t.Fatalf("%s: node sentence without remotes: %s", step.name, text)
		}
		if step.nodes == generic && strings.Contains(text, "edge2") {
			t.Fatalf("%s: node names without nodes:read: %s", step.name, text)
		}
		if got := strings.Contains(text, "tool=a,b,c for several at once"); got != step.c.compact() {
			t.Fatalf("%s: several tools sentence %v: %s", step.name, got, text)
		}
		if got := strings.Contains(text, "report_get shows how a server is doing"); got != step.report {
			t.Fatalf("%s: report sentence %v: %s", step.name, got, text)
		}
		if got := strings.Contains(text, "panel_doctor checks the panel and the host"); got != step.doctor {
			t.Fatalf("%s: doctor sentence %v: %s", step.name, got, text)
		}
	}
}

func TestNodesSentenceCap(t *testing.T) {
	var names []string
	for i := range guideNodesMax + 3 {
		names = append(names, fmt.Sprintf("n%02d", i))
	}
	text := nodesSentence(names)
	if !strings.Contains(text, "n19 and 3 more.") || strings.Contains(text, "n20") {
		t.Fatalf("cap: %s", text)
	}
	if got := nodesSentence(names[:1]); got != "To act on another server pass node with its name: n00. nodes_list shows their ids and state." {
		t.Fatalf("one node: %s", got)
	}
}

func TestSearchDetailsSeveralTools(t *testing.T) {
	s, _, _ := newTestServer(t)
	sess := session(t, s, destroyer(), compact)
	type reply struct {
		Name    string           `json:"name"`
		Tools   []map[string]any `json:"tools"`
		Unknown []string         `json:"unknown"`
	}
	for _, step := range []struct {
		name    string
		args    map[string]any
		isErr   bool
		single  string
		tools   []string
		unknown int
	}{
		{"one tool keeps its shape", map[string]any{"tool": "getThing"}, false, "getThing", nil, 0},
		{"two tools in order", map[string]any{"tool": "listThings, getThing"}, false, "", []string{"listThings", "getThing"}, 0},
		{"repeats collapse to one", map[string]any{"tool": "getThing,getThing"}, false, "getThing", nil, 0},
		{"unknown names are listed", map[string]any{"tool": "getThing,nope"}, false, "", []string{"getThing"}, 1},
		{"all unknown is an error", map[string]any{"tool": "nope,nada"}, true, "", nil, 0},
		{"type needs one tool", map[string]any{"tool": "getThing,listThings", "type": "X"}, true, "", nil, 0},
		{"too many tools", map[string]any{"tool": "a,b,c,d,e,f"}, true, "", nil, 0},
		{"only commas", map[string]any{"tool": " , ,"}, true, "", nil, 0},
		{"two tools again", map[string]any{"tool": "getThing,makeThing"}, false, "", []string{"getThing", "makeThing"}, 0},
	} {
		text, isErr := callTool(t, sess, searchTool, step.args)
		if isErr != step.isErr {
			t.Fatalf("%s: error %v: %s", step.name, isErr, text)
		}
		if isErr {
			continue
		}
		var r reply
		if err := json.Unmarshal([]byte(text), &r); err != nil {
			t.Fatalf("%s: %v: %s", step.name, err, text)
		}
		if r.Name != step.single || len(r.Tools) != len(step.tools) || len(r.Unknown) != step.unknown {
			t.Fatalf("%s: %s", step.name, text)
		}
		for i, want := range step.tools {
			if r.Tools[i]["name"] != want || r.Tools[i]["args"] == nil || r.Tools[i]["kind"] == nil {
				t.Fatalf("%s: tool %d: %s", step.name, i, text)
			}
		}
		if step.unknown > 0 && !strings.Contains(r.Unknown[0], `unknown tool "nope"`) {
			t.Fatalf("%s: %s", step.name, text)
		}
	}
	if text, _ := callTool(t, sess, searchTool, map[string]any{"tool": " , ,"}); !strings.Contains(text, "tool needs a name") {
		t.Fatalf("only commas: %s", text)
	}
	scoped := session(t, s, destroyer(), Conn{Profile: ProfileCompact, Toolsets: []string{"mcp"}})
	text, isErr := callTool(t, scoped, searchTool, map[string]any{"tool": "mcp_whoami,getThing"})
	if isErr || !strings.Contains(text, "not in the toolsets") || !strings.Contains(text, `"name":"mcp_whoami"`) {
		t.Fatalf("toolsets: %v %s", isErr, text)
	}
}

func TestSearchOverviewAndMissedDomains(t *testing.T) {
	s, _, _ := newTestServer(t)
	addStartTools(s)
	type reply struct {
		Domains map[string]int   `json:"domains"`
		Start   []string         `json:"start"`
		Total   int              `json:"total"`
		Matches []string         `json:"matches"`
		Results []map[string]any `json:"results"`
	}
	read := func(sess *mcp.ClientSession, args map[string]any) reply {
		t.Helper()
		text, isErr := callTool(t, sess, searchTool, args)
		if isErr {
			t.Fatalf("%v: %s", args, text)
		}
		var r reply
		if err := json.Unmarshal([]byte(text), &r); err != nil {
			t.Fatalf("%v: %v: %s", args, err, text)
		}
		return r
	}
	names := func(lines []string) []string {
		var out []string
		for _, l := range lines {
			out = append(out, strings.SplitN(l, " ", 2)[0])
		}
		return out
	}
	sudo := &auth.Principal{Source: auth.SourceToken, Actor: "token:s", TokenID: "s", Scopes: []string{"*", "sudo"}}
	plain := &auth.Principal{Source: auth.SourceToken, Actor: "token:p", TokenID: "p", Scopes: []string{"*"}}
	for _, step := range []struct {
		name  string
		p     *auth.Principal
		args  map[string]any
		check func(r reply) string
	}{
		{"no arguments give the overview", sudo, map[string]any{}, func(r reply) string {
			if r.Domains["t"] == 0 || r.Total == 0 || r.Matches != nil || strings.Join(names(r.Start), ",") != "report_get,panel_doctor,mcp_whoami" {
				return "overview"
			}
			return ""
		}},
		{"limit pages through every tool", sudo, map[string]any{"limit": 50}, func(r reply) string {
			if len(r.Matches) == 0 || r.Domains != nil || r.Start != nil {
				return "paged list"
			}
			return ""
		}},
		{"offset alone pages too", sudo, map[string]any{"offset": 1}, func(r reply) string {
			if len(r.Matches) == 0 || r.Domains != nil {
				return "offset list"
			}
			return ""
		}},
		{"a domain lists the domain", sudo, map[string]any{"domain": "t"}, func(r reply) string {
			if len(r.Matches) == 0 || r.Start != nil {
				return "domain list"
			}
			return ""
		}},
		{"queries that all match carry no domains", sudo, map[string]any{"queries": []string{"get thing", "make thing"}}, func(r reply) string {
			if len(r.Results) != 2 || r.Domains != nil {
				return "groups"
			}
			return ""
		}},
		{"a missed query adds the domains once", sudo, map[string]any{"queries": []string{"get thing", "zzqqx"}}, func(r reply) string {
			if len(r.Results) != 2 || r.Domains["t"] == 0 || r.Results[1]["domains"] != nil {
				return "missed group"
			}
			return ""
		}},
		{"without sudo the doctor is not a start", plain, map[string]any{}, func(r reply) string {
			if strings.Join(names(r.Start), ",") != "report_get,mcp_whoami" {
				return "start without sudo"
			}
			return ""
		}},
		{"no arguments again", sudo, map[string]any{}, func(r reply) string {
			if r.Domains["t"] == 0 || len(r.Start) != 3 {
				return "overview again"
			}
			return ""
		}},
	} {
		r := read(session(t, s, step.p, compact), step.args)
		if msg := step.check(r); msg != "" {
			t.Fatalf("%s: %s: %+v", step.name, msg, r)
		}
	}
}
