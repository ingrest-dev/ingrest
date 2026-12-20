package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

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
	for _, name := range []string{"edge2", "odd name", "box"} {
		if err := s.deps.Store.Q.InsertNode(t.Context(), db.InsertNodeParams{ID: "id-" + strings.ReplaceAll(name, " ", "-"), Name: name, CreatedAt: time.Now()}); err != nil {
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
