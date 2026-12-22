package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

func session(t *testing.T, s *Server, p *auth.Principal, c Conn) *mcp.ClientSession {
	t.Helper()
	cs, ss := mcp.NewInMemoryTransports()
	if _, err := s.ForPrincipal(t.Context(), p, c).Connect(t.Context(), ss, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(t.Context(), cs, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func names(t *testing.T, sess *mcp.ClientSession) []string {
	t.Helper()
	list, err := sess.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range list.Tools {
		out = append(out, x.Name)
	}
	slices.Sort(out)
	return out
}

func callTool(t *testing.T, sess *mcp.ClientSession, name string, args any) (string, bool) {
	t.Helper()
	res, err := sess.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func meta(t *testing.T, sess *mcp.ClientSession, kind, tool string, args map[string]any) (string, bool) {
	t.Helper()
	return callTool(t, sess, metaPrefix+kind, map[string]any{"tool": tool, "arguments": args})
}

func addOther(s *Server) {
	api.Register(s.reg, api.Op{ID: "getOther", Method: http.MethodGet, Path: "/others/{id}", Tag: "U", Scope: "others:read", ReadOnly: true, Summary: "Get another"}, func(context.Context, *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
}

var (
	compact = Conn{Profile: ProfileCompact}
	full    = Conn{Profile: ProfileFull}
)

func destroyer() *auth.Principal {
	return &auth.Principal{Source: auth.SourceToken, Actor: "token:bot", TokenID: "t1", Scopes: []string{"*", auth.ScopeMCPDestructive}}
}

func TestProfileDefault(t *testing.T) {
	s, _, _ := newTestServer(t)
	if got := s.Settings(t.Context()).Profile; got != ProfileCompact {
		t.Fatalf("empty settings: %q", got)
	}
	if got := failClosed().Profile; got != ProfileCompact {
		t.Fatalf("fail closed: %q", got)
	}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	old := settingsTTL
	settingsTTL = 0
	t.Cleanup(func() { settingsTTL = old })
	if got := s.Settings(t.Context()).Profile; got != ProfileCompact {
		t.Fatalf("stored without profile: %q", got)
	}
	want := []string{"ingrest_destroy", "ingrest_read", "ingrest_search", "ingrest_write"}
	if got := names(t, session(t, s, destroyer(), Conn{})); !slices.Equal(got, want) {
		t.Fatalf("default tools %v", got)
	}
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true, Profile: ProfileFull}); err != nil {
		t.Fatal(err)
	}
	if got := names(t, session(t, s, destroyer(), Conn{})); !slices.Contains(got, "getThing") || slices.Contains(got, "ingrest_read") {
		t.Fatalf("full setting %v", got)
	}
	if got := names(t, session(t, s, destroyer(), compact)); !slices.Equal(got, want) {
		t.Fatalf("query overrides the setting: %v", got)
	}
}

func TestCompactDispatchParity(t *testing.T) {
	cases := []struct {
		name string
		kind string
		args map[string]any
	}{
		{"getThing", KindRead, map[string]any{"id": "a"}},
		{"listThings", KindRead, map[string]any{"limit": 1}},
		{"makeThing", KindWrite, map[string]any{"idempotency_key": "k1"}},
		{"wipeThing", KindDestroy, map[string]any{"id": "a", "dry_run": true, "body": map[string]any{"password": "x", "size": 9007199254740993}}},
		{"mcp_whoami", KindRead, map[string]any{}},
	}
	for _, c := range cases {
		a, ea, _ := newTestServer(t)
		b, eb, _ := newTestServer(t)
		ta, aErr := callTool(t, session(t, a, destroyer(), full), c.name, c.args)
		tb, bErr := meta(t, session(t, b, destroyer(), compact), c.kind, c.name, c.args)
		if aErr != bErr || !slices.Equal(ea.calls, eb.calls) || !slices.Equal(ea.keys, eb.keys) || !slices.Equal(ea.bodies, eb.bodies) || !slices.Equal(ea.nodes, eb.nodes) {
			t.Fatalf("%s: full %v %v %v / compact %v %v %v", c.name, aErr, ea.calls, ea.bodies, bErr, eb.calls, eb.bodies)
		}
		for i := range ea.extra {
			if ea.extra[i]["tool"] != c.name || eb.extra[i]["tool"] != c.name {
				t.Fatalf("%s: audit tool %v / %v", c.name, ea.extra[i], eb.extra[i])
			}
		}
		if c.name != "mcp_whoami" && c.kind != KindDestroy && ta != tb {
			t.Fatalf("%s: output %s / %s", c.name, ta, tb)
		}
	}
}

func TestCompactPlanFlow(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := destroyer()
	sess := session(t, s, p, compact)
	args := map[string]any{"id": "a", "body": map[string]any{"password": "x", "size": 9007199254740993}}
	text, isErr := meta(t, sess, KindDestroy, "wipeThing", args)
	if isErr || !strings.Contains(text, "plan_id") || !strings.Contains(text, "ingrest_destroy") {
		t.Fatalf("plan: %v %s", isErr, text)
	}
	var plan struct {
		ID string `json:"plan_id"`
	}
	if err := json.Unmarshal([]byte(text), &plan); err != nil {
		t.Fatal(err)
	}
	args["plan_id"] = plan.ID
	if out, isErr := callTool(t, sess, metaPrefix+KindDestroy, map[string]any{"tool": "wipeThing", "arguments": json.RawMessage(`{"id":"a","body":{"password":"x","size":9007199254740993},"plan_id":"` + plan.ID + `"}`)}); isErr {
		t.Fatalf("apply: %s", out)
	}
	if len(exec.writes()) != 1 {
		t.Fatalf("writes %v", exec.writes())
	}
	if out, isErr := meta(t, sess, KindDestroy, "wipeThing", args); !isErr {
		t.Fatalf("replay applied: %s", out)
	}
	out, _ := meta(t, sess, KindRead, "mcp_get_plan", map[string]any{"plan_id": plan.ID})
	if !strings.Contains(out, statusDone) {
		t.Fatalf("plan state %s", out)
	}
	delete(args, "plan_id")
	text, _ = meta(t, sess, KindDestroy, "wipeThing", args)
	_ = json.Unmarshal([]byte(text), &plan)
	args["plan_id"] = plan.ID
	if out, isErr := callTool(t, session(t, s, p, full), "wipeThing", args); isErr {
		t.Fatalf("a compact plan applies in full: %s", out)
	}
	if len(exec.writes()) != 2 {
		t.Fatalf("writes %v", exec.writes())
	}
}

func TestCompactKindRefused(t *testing.T) {
	s, exec, _ := newTestServer(t)
	sess := session(t, s, destroyer(), compact)
	for _, c := range []struct {
		kind, tool, want string
		args             map[string]any
	}{
		{KindRead, "wipeThing", "ingrest_destroy", map[string]any{"id": "a"}},
		{KindRead, "makeThing", "ingrest_write", map[string]any{"id": "a"}},
		{KindWrite, "wipeThing", "ingrest_destroy", map[string]any{"plan_id": "p"}},
		{KindWrite, "wipeThing", "ingrest_destroy", map[string]any{"id": "a", "plan_id": "p"}},
		{KindRead, "nope", "unknown tool", map[string]any{"id": "a"}},
	} {
		out, isErr := meta(t, sess, c.kind, c.tool, c.args)
		if !isErr || !strings.Contains(out, c.want) {
			t.Fatalf("%s via %s: %v %s", c.tool, c.kind, isErr, out)
		}
	}
	if len(exec.calls) != 0 {
		t.Fatalf("refused calls ran: %v", exec.calls)
	}
	if out, isErr := callTool(t, sess, "ingrest_read", map[string]any{"tool": "getThing", "args": map[string]any{}}); !isErr || !strings.Contains(out, "unknown argument") {
		t.Fatalf("outer unknown argument: %s", out)
	}
	if out, isErr := callTool(t, sess, "ingrest_read", map[string]any{"tool": "getThing", "arguments": `{"id":"s"}`}); isErr {
		t.Fatalf("arguments as a JSON string: %s", out)
	}
	if len(exec.calls) != 1 || exec.calls[0] != "GET /things/s" {
		t.Fatalf("calls %v", exec.calls)
	}
}

func TestCompactStrongerKindRuns(t *testing.T) {
	s, exec, _ := newTestServer(t)
	sess := session(t, s, destroyer(), compact)
	if out, isErr := meta(t, sess, KindWrite, "getThing", map[string]any{"id": "a"}); isErr {
		t.Fatalf("read via write: %s", out)
	}
	if out, isErr := meta(t, sess, KindDestroy, "getThing", map[string]any{"id": "b"}); isErr {
		t.Fatalf("read via destroy: %s", out)
	}
	if out, isErr := meta(t, sess, KindDestroy, "makeThing", map[string]any{}); isErr {
		t.Fatalf("write via destroy: %s", out)
	}
	writes := len(exec.writes())
	out, isErr := meta(t, sess, KindWrite, "wipeThing", map[string]any{"id": "d"})
	var plan map[string]any
	if isErr || json.Unmarshal([]byte(out), &plan) != nil || plan["plan_id"] == nil || !strings.Contains(out, metaPrefix+KindDestroy) {
		t.Fatalf("destroy via write makes the plan: %v %s", isErr, out)
	}
	if len(exec.writes()) != writes {
		t.Fatalf("destroy via write applied: %v", exec.writes())
	}
	if out, isErr := meta(t, sess, KindWrite, "wipeThing", map[string]any{"plan_id": plan["plan_id"]}); !isErr || !strings.Contains(out, metaPrefix+KindDestroy) {
		t.Fatalf("plan applied via write: %s", out)
	}
	if out, isErr := meta(t, sess, KindDestroy, "wipeThing", map[string]any{"plan_id": plan["plan_id"]}); isErr {
		t.Fatalf("plan from write applies via destroy: %s", out)
	}
	if len(exec.writes()) != writes+1 {
		t.Fatalf("writes %v", exec.writes())
	}
}

func TestSearch(t *testing.T) {
	s, _, _ := newTestServer(t)
	plain := &auth.Principal{Source: auth.SourceToken, Actor: "token:a", TokenID: "a", Scopes: []string{"*"}}
	sess := session(t, s, plain, compact)
	search := func(args map[string]any) (map[string]any, string, bool) {
		t.Helper()
		text, isErr := callTool(t, sess, searchTool, args)
		var v map[string]any
		_ = json.Unmarshal([]byte(text), &v)
		return v, text, isErr
	}
	_, first, _ := search(map[string]any{"query": "wipe thing"})
	_, again, _ := search(map[string]any{"query": "wipe thing"})
	if first != again {
		t.Fatal("search is not deterministic")
	}
	v, text, _ := search(map[string]any{"query": "wipe thing"})
	if names := matchNames(v); len(names) == 0 || names[0] != "wipeThing" {
		t.Fatalf("wipe: %s", text)
	}
	if !strings.Contains(text, "id* (from listThings)") {
		t.Fatalf("search line does not name the list tool for id: %s", text)
	}
	v, text, _ = search(map[string]any{"query": "wipe thing", "limit": 1})
	if lists, _ := v["ids_from"].([]any); len(lists) != 1 || !strings.HasPrefix(lists[0].(string), "listThings (read)") {
		t.Fatalf("search adds the list tool its match takes ids from: %s", text)
	}
	v, text, _ = search(map[string]any{"queries": []string{"wipe thing", "get thing", "wipe"}, "limit": 1})
	groups, _ := v["results"].([]any)
	if len(groups) != 3 || v["matches"] != nil {
		t.Fatalf("queries give one group each: %s", text)
	}
	g0, _ := groups[0].(map[string]any)
	g2, _ := groups[2].(map[string]any)
	if g0["query"] != "wipe thing" || !strings.HasPrefix(g0["matches"].([]any)[0].(string), "wipeThing (destroy)") || g2["matches"].([]any)[0] != "wipeThing (above)" {
		t.Fatalf("groups name their query and do not repeat a line: %s", text)
	}
	if lists, _ := v["ids_from"].([]any); len(lists) != 1 || !strings.HasPrefix(lists[0].(string), "listThings (read)") {
		t.Fatalf("groups share ids_from: %s", text)
	}
	if v, text, _ = search(map[string]any{"queries": []string{"wipe thing"}}); v["matches"] == nil || v["results"] != nil {
		t.Fatalf("one query in queries is a plain search: %s", text)
	}
	if v, text, isErr := search(map[string]any{"queries": []string{"a", "b", "c", "d", "e", "f"}}); isErr || len(v["results"].([]any)) != 6 || v["left_out"] != nil {
		t.Fatalf("six queries: %s", text)
	}
	if _, text, isErr := search(map[string]any{"queries": "wipe thing"}); !isErr || !strings.Contains(text, "list of strings") {
		t.Fatalf("queries as a string: %s", text)
	}
	v, text, _ = search(map[string]any{"domain": "t"})
	if v["ids_from"] != nil {
		t.Fatalf("a list tool among the matches is not repeated: %s", text)
	}
	if v["total"] != float64(4) {
		t.Fatalf("domain t for a token without sudo: %s", text)
	}
	if strings.Contains(text, "sudoThing") {
		t.Fatalf("hidden tool in search: %s", text)
	}
	if _, text, isErr := search(map[string]any{"tool": "sudoThing"}); !isErr || !strings.Contains(text, "unknown tool") {
		t.Fatalf("hidden tool detail: %s", text)
	}
	if out, isErr := meta(t, sess, KindRead, "sudoThing", map[string]any{"id": "a"}); !isErr || !strings.Contains(out, "unknown tool") {
		t.Fatalf("hidden tool call: %s", out)
	}
	v, text, _ = search(map[string]any{"tool": "wipeThing"})
	if args, _ := v["args"].(string); v["kind"] != KindDestroy || !strings.Contains(args, "id*: string") || strings.Contains(args, "plan_id") {
		t.Fatalf("detail: %s", text)
	}
	v, text, _ = search(map[string]any{"query": "zzz"})
	if doms, _ := v["domains"].(map[string]any); doms["t"] == nil {
		t.Fatalf("no match lists domains: %s", text)
	}
	_, text, _ = search(map[string]any{"tool": "getThin"})
	if !strings.Contains(text, "similar: getThing") {
		t.Fatalf("suggestion: %s", text)
	}
}

func TestSearchShowsNodeArgument(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.deps.Remotes = func(context.Context) bool { return true }
	sess := session(t, s, destroyer(), compact)
	text, _ := callTool(t, sess, searchTool, map[string]any{"tool": "getThing"})
	if !strings.Contains(text, `\nnode: string`) {
		t.Fatalf("detail misses node: %s", text)
	}
	text, _ = callTool(t, sess, searchTool, map[string]any{"tool": "sudoThing"})
	if strings.Contains(text, `node: string`) {
		t.Fatalf("node-local tool shows node: %s", text)
	}
}

func TestConnQuery(t *testing.T) {
	s, _, _ := newTestServer(t)
	h := s.HTTPHandler()
	post := func(query string, p *auth.Principal) (int, string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://panel.test/mcp"+query, strings.NewReader(body))
		r.Host = "panel.test"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if p != nil {
			r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	for _, c := range []struct {
		query string
		code  int
		want  string
	}{
		{"?profile=bogus", 400, "bad_profile"},
		{"?toolsets=", 400, "bad_toolsets"},
		{"?toolsets=t,nope", 400, "bad_toolsets"},
		{"?profile=full&profile=compact", 400, "bad_profile"},
		{"", 200, "ingrest_search"},
		{"?profile=full", 200, "getThing"},
		{"?toolsets=t&toolsets=mcp", 200, "ingrest_search"},
		{"?toolsets=t,", 200, "ingrest_search"},
		{"?toolsets=,,", 400, "bad_toolsets"},
	} {
		code, body := post(c.query, destroyer())
		if code != c.code || !strings.Contains(body, c.want) {
			t.Fatalf("%s: %d %s", c.query, code, body)
		}
	}
	if code, _ := post("?profile=bogus", nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous with a bad profile: %d", code)
	}
}

func TestToolsets(t *testing.T) {
	s, _, _ := newTestServer(t)
	addOther(s)
	p := destroyer()
	only := Conn{Profile: ProfileCompact, Toolsets: []string{"u"}}
	sess := session(t, s, p, only)
	if out, isErr := meta(t, sess, KindRead, "getThing", map[string]any{"id": "a"}); !isErr || !strings.Contains(out, "toolsets") {
		t.Fatalf("outside toolsets: %s", out)
	}
	if _, isErr := meta(t, sess, KindRead, "getOther", map[string]any{"id": "a"}); isErr {
		t.Fatal("inside toolsets refused")
	}
	if _, isErr := meta(t, sess, KindRead, "mcp_whoami", map[string]any{}); isErr {
		t.Fatal("mcp tools are always on")
	}
	if got := names(t, sess); !slices.Equal(got, []string{"ingrest_read", "ingrest_search"}) {
		t.Fatalf("compact with read-only toolsets: %v", got)
	}
	got := names(t, session(t, s, p, Conn{Profile: ProfileFull, Toolsets: []string{"u"}}))
	if slices.Contains(got, "getThing") || !slices.Contains(got, "getOther") || !slices.Contains(got, "mcp_whoami") {
		t.Fatalf("full with toolsets: %v", got)
	}
	res, err := session(t, s, p, only).ListResourceTemplates(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res.ResourceTemplates {
		if strings.Contains(r.URITemplate, "/things") {
			t.Fatalf("resource outside toolsets: %s", r.URITemplate)
		}
	}
}

func TestProfileSequence(t *testing.T) {
	s, exec, _ := newTestServer(t)
	addOther(s)
	old := settingsTTL
	settingsTTL = 0
	t.Cleanup(func() { settingsTTL = old })
	plain := &auth.Principal{Source: auth.SourceToken, Actor: "token:a", TokenID: "a", Scopes: []string{"*"}}
	reader := &auth.Principal{Source: auth.SourceToken, Actor: "token:r", TokenID: "r", Scopes: []string{"things:read", "others:read"}}
	full := &auth.Principal{Source: auth.SourceToken, Actor: "token:f", TokenID: "f", Scopes: []string{"*", auth.ScopeSudo, auth.ScopeMCPDestructive}}
	steps := []struct {
		name string
		set  MCPSettings
		conn Conn
		p    *auth.Principal
	}{
		{"default", MCPSettings{Enabled: true}, Conn{}, destroyer()},
		{"read only", MCPSettings{Enabled: true, ReadOnly: true}, Conn{}, destroyer()},
		{"back to writes", MCPSettings{Enabled: true}, Conn{}, plain},
		{"reader token", MCPSettings{Enabled: true}, Conn{}, reader},
		{"full setting", MCPSettings{Enabled: true, Profile: ProfileFull}, compact, full},
		{"toolsets u", MCPSettings{Enabled: true, Confirm: true}, Conn{Toolsets: []string{"u"}}, full},
		{"toolsets t", MCPSettings{Enabled: true}, Conn{Toolsets: []string{"t"}}, full},
		{"read only again", MCPSettings{Enabled: true, ReadOnly: true}, Conn{Toolsets: []string{"t"}}, full},
		{"default again", MCPSettings{Enabled: true}, Conn{}, plain},
	}
	for _, st := range steps {
		if _, err := s.SetSettings(t.Context(), st.set); err != nil {
			t.Fatal(err)
		}
		c := st.conn
		c.Profile = ProfileCompact
		fc := st.conn
		fc.Profile = ProfileFull
		fullNames := names(t, session(t, s, st.p, fc))
		sess := session(t, s, st.p, c)
		listed := names(t, sess)
		kinds := map[string]bool{}
		for _, n := range fullNames {
			for _, x := range s.allTools() {
				if x.def.Name == n {
					kinds[kindOf(x)] = true
				}
			}
		}
		for _, k := range []string{KindRead, KindWrite, KindDestroy} {
			if slices.Contains(listed, metaPrefix+k) != kinds[k] {
				t.Fatalf("%s: %s listed %v, full kinds %v", st.name, k, listed, kinds)
			}
		}
		if !slices.Contains(listed, searchTool) || len(listed) > 4 {
			t.Fatalf("%s: compact list %v", st.name, listed)
		}
		text, _ := callTool(t, sess, searchTool, map[string]any{"limit": searchMaxLimit})
		var found map[string]any
		_ = json.Unmarshal([]byte(text), &found)
		reach := matchNames(found)
		slices.Sort(reach)
		if !slices.Equal(reach, fullNames) {
			t.Fatalf("%s: search reach %v, full list %v", st.name, reach, fullNames)
		}
		for _, x := range s.allTools() {
			name := x.def.Name
			before := len(exec.calls)
			args := map[string]any{"id": "a"}
			switch name {
			case "mcp_get_plan":
				args = map[string]any{"plan_id": "none"}
			case "mcp_whoami", "listThings", "makeThing":
				args = map[string]any{}
			case "wipeThing":
				args["dry_run"] = true
			}
			var out string
			isErr := true
			if slices.Contains(listed, metaPrefix+kindOf(x)) {
				out, isErr = meta(t, sess, kindOf(x), name, args)
			} else if _, err := sess.CallTool(t.Context(), &mcp.CallToolParams{Name: metaPrefix + kindOf(x), Arguments: map[string]any{"tool": name}}); err == nil {
				t.Fatalf("%s: unlisted %s%s answered", st.name, metaPrefix, kindOf(x))
			}
			reached := len(exec.calls) > before
			if slices.Contains(fullNames, name) {
				if x.native == nil && !reached && !strings.Contains(out, "plan") && !strings.Contains(out, "read-only") {
					t.Fatalf("%s: listed %s did not run: %s", st.name, name, out)
				}
			} else if reached || !isErr {
				t.Fatalf("%s: unlisted %s ran: %s", st.name, name, out)
			}
		}
		who, _ := meta(t, sess, KindRead, "mcp_whoami", map[string]any{})
		var w struct {
			Profile  string   `json:"profile"`
			Toolsets []string `json:"toolsets"`
			ReadOnly bool     `json:"read_only"`
		}
		_ = json.Unmarshal([]byte(who), &w)
		if w.Profile != ProfileCompact || !slices.Equal(w.Toolsets, c.Toolsets) && len(c.Toolsets)+len(w.Toolsets) > 0 || w.ReadOnly != st.set.ReadOnly {
			t.Fatalf("%s: whoami %s", st.name, who)
		}
	}
}

func TestSearchSuggestionsAreCapped(t *testing.T) {
	s, _, _ := newTestServer(t)
	sess := session(t, s, destroyer(), compact)
	for _, name := range []string{"t_zz", "t zz", "t"} {
		text, isErr := callTool(t, sess, searchTool, map[string]any{"tool": name})
		_, list, ok := strings.Cut(text, "similar: ")
		if !isErr || !ok {
			t.Fatalf("%s: %s", name, text)
		}
		list, _, _ = strings.Cut(list, ";")
		if n := len(strings.Split(list, ", ")); n > 3 {
			t.Fatalf("%s: %d suggestions: %s", name, n, text)
		}
		if out, _ := meta(t, sess, KindRead, name, nil); strings.Count(out, ", ") > 2 {
			t.Fatalf("%s call: %s", name, out)
		}
	}
}

func TestSearchTokensMatchSingularAndPlural(t *testing.T) {
	for _, group := range [][]string{
		{"release", "releases"},
		{"response", "responses"},
		{"process", "processes"},
		{"cert", "certs", "certificate", "certificates"},
		{"container", "containers"},
		{"site", "sites"},
	} {
		want := tokens(group[0])
		for _, w := range group[1:] {
			if got := tokens(w); !slices.Equal(got, want) {
				t.Errorf("%s: %v, %s: %v", group[0], want, w, got)
			}
		}
	}
	if got := tokens("certs"); !slices.Equal(got, []string{stem("certs")}) {
		t.Errorf("certs domain token %v", got)
	}
}

func TestInstructionsPerProfile(t *testing.T) {
	for _, set := range []MCPSettings{{Enabled: true}, {Enabled: true, Confirm: true}, {Enabled: true, ReadOnly: true, Confirm: true}} {
		for _, c := range []Conn{compact, full} {
			text := instructions(set, c, guide{destructive: true})
			approves := strings.Contains(text, "A person approves each destructive plan")
			if approves != (set.Confirm && !set.ReadOnly) {
				t.Errorf("%+v %s: approval line %v: %s", set, c.Profile, approves, text)
			}
			if c.compact() && strings.Contains(text, "four tools") {
				t.Errorf("%+v: compact instructions count tools: %s", set, text)
			}
		}
	}
}

func TestHiddenDestructiveToolsAreExplained(t *testing.T) {
	s, _, _ := newTestServer(t)
	api.Register(s.reg, api.Op{ID: "burnThing", Method: http.MethodDelete, Path: "/things/{id}/burn", Tag: "T", Scope: "things:write", Destructive: true, Summary: "Burn"}, func(context.Context, *struct {
		ID string `path:"id"`
	},
	) (*struct{}, error) {
		return nil, nil
	})
	if _, err := s.SetSettings(t.Context(), MCPSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	plain := &auth.Principal{Source: auth.SourceToken, Actor: "token:p", TokenID: "p", Scopes: []string{"*"}}
	for _, step := range []struct {
		name   string
		p      *auth.Principal
		c      Conn
		hidden bool
		note   bool
	}{
		{"no scope", plain, compact, true, true},
		{"scope", destroyer(), compact, false, false},
		{"no scope again", plain, compact, true, true},
		{"toolsets without the domain", plain, Conn{Profile: ProfileCompact, Toolsets: []string{"mcp"}}, false, true},
	} {
		sess := session(t, s, step.p, step.c)
		text := sess.InitializeResult().Instructions
		if got := strings.Contains(text, "--destructive"); got != step.note {
			t.Fatalf("%s: instructions %v: %s", step.name, got, text)
		}
		out, isErr := callTool(t, sess, searchTool, map[string]any{"query": "burn"})
		if isErr {
			t.Fatalf("%s: search: %s", step.name, out)
		}
		if got := strings.Contains(out, "destructive tools without a dry-run preview are hidden"); got != step.hidden {
			t.Fatalf("%s: search hidden note %v: %s", step.name, got, out)
		}
		if got := strings.Contains(out, `"burnThing (`); got == step.hidden && step.c.Toolsets == nil {
			t.Fatalf("%s: wipe listed %v: %s", step.name, got, out)
		}
	}
	fullSess := session(t, s, plain, full)
	if text := fullSess.InitializeResult().Instructions; !strings.Contains(text, "--destructive") || strings.Contains(text, "take two calls") {
		t.Fatalf("full instructions without the scope: %s", text)
	}
}

func matchNames(v map[string]any) []string {
	list, _ := v["matches"].([]any)
	var out []string
	for _, m := range list {
		line, _ := m.(string)
		name, _, _ := strings.Cut(line, " (")
		out = append(out, name)
	}
	return out
}
