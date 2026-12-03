package ai

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

type plainBox struct{}

func (plainBox) Seal(p []byte, c string) ([]byte, error) { return append([]byte(c+":"), p...), nil }

func (plainBox) Open(p []byte, c string) ([]byte, error) {
	if !strings.HasPrefix(string(p), c+":") {
		return nil, http.ErrNotSupported
	}
	return []byte(strings.TrimPrefix(string(p), c+":")), nil
}

func newTestService(t *testing.T) *Service {
	t.Helper()
	st := storetest.Open(t)
	return NewService(Deps{Store: st, Box: plainBox{}})
}

func TestConnectionsKeepSecret(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	if _, err := s.SaveConnection(ctx, "", AIConnectionInput{Name: "x", Protocol: ProtocolOpenAI}); err == nil {
		t.Fatal("an OpenAI-compatible API needs a model")
	}
	c, err := s.SaveConnection(ctx, "", AIConnectionInput{Name: "Router", Protocol: ProtocolOpenAI, Model: "m", APIKey: "sk-1"})
	if err != nil || !c.KeySet || c.Kind != KindChat || !s.Ready(ctx, TaskDefault) {
		t.Fatalf("save %+v %v", c, err)
	}
	if c, err = s.SaveConnection(ctx, c.ID, AIConnectionInput{Name: "Router", Protocol: ProtocolOpenAI, Model: "m2"}); err != nil || !c.KeySet {
		t.Fatalf("an empty key keeps the stored one: %+v %v", c, err)
	}
	set, _ := s.Settings(ctx)
	raw, _ := json.Marshal(set)
	if strings.Contains(string(raw), "sk-1") {
		t.Fatal("the key must not be returned")
	}
	if c, err = s.SaveConnection(ctx, c.ID, AIConnectionInput{Name: "Router", Protocol: ProtocolAnthropic}); err != nil || c.KeySet || s.Ready(ctx, TaskDefault) {
		t.Fatalf("changing the protocol drops the key: %+v %v", c, err)
	}
	if err := s.Import(ctx, AIInput{Protocol: ProtocolOpenAI, Model: "x", APIKey: "sk-2"}); err != nil {
		t.Fatal(err)
	}
	if set, _ = s.Settings(ctx); len(set.Connections) != 1 || set.Connections[0].Protocol != ProtocolAnthropic {
		t.Fatal("import never adds to saved connections")
	}
	if _, err := s.SaveConnection(ctx, "01a16ee6-cd9a-7699-a4c9-49b81f6af843", AIConnectionInput{Name: "x", Protocol: ProtocolAnthropic}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown connection: %v", err)
	}
}

func TestTasksResolve(t *testing.T) {
	s := newTestService(t)
	s.RegisterTask("chat.only", KindChat)
	ctx := t.Context()
	if e := s.Effective(ctx, "chat.only"); e.Ready || e.Error == "" {
		t.Fatalf("no connections: %+v", e)
	}
	dec, _ := s.SaveConnection(ctx, "", AIConnectionInput{Name: "Decisions", Protocol: ProtocolDecisions, APIKey: "k1"})
	if e := s.Effective(ctx, TaskDefault); !e.Ready || e.Connection != dec.ID {
		t.Fatalf("a single connection serves the default task: %+v", e)
	}
	if e := s.Effective(ctx, "chat.only"); e.Ready {
		t.Fatalf("a chat task cannot use a decision connection: %+v", e)
	}
	chat, _ := s.SaveConnection(ctx, "", AIConnectionInput{Name: "Claude", Protocol: ProtocolAnthropic, Model: "base", APIKey: "k2"})
	if e := s.Effective(ctx, TaskDefault); !e.Ready || e.Connection != dec.ID {
		t.Fatalf("the first connection stays the default: %+v", e)
	}
	if _, err := s.SaveTask(ctx, "chat.only", AITaskInput{Connection: dec.ID}); err == nil {
		t.Fatal("assigning a decision connection to a chat task must fail")
	}
	if _, err := s.SaveTask(ctx, "missing", AITaskInput{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown task: %v", err)
	}
	task, err := s.SaveTask(ctx, "chat.only", AITaskInput{Connection: chat.ID, Model: "fast"})
	if err != nil || !task.Effective.Ready || task.Effective.Model != "fast" {
		t.Fatalf("task %+v %v", task, err)
	}
	cfg, err := s.Config(ctx, "chat.only")
	if err != nil || cfg.Key != "k2" || cfg.Model != "fast" || cfg.Protocol != ProtocolAnthropic {
		t.Fatalf("config %+v %v", cfg, err)
	}
	if _, err := s.DeleteConnection(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}
	set, _ := s.Settings(ctx)
	if len(set.Tasks) != 2 || set.Tasks[0].Key != TaskDefault || set.Tasks[1].Connection != "" {
		t.Fatalf("deleting a connection clears its tasks: %+v", set.Tasks)
	}
}

func TestProbe(t *testing.T) {
	s := newTestService(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/decisions" {
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "dm-1", "answers": map[string]any{"q": map[string]any{"type": "noul", "noul": 0.9}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{"ok":true}`}, "finish_reason": "stop"}}})
	}))
	defer ts.Close()
	s.SetHTTP(ts.Client())
	ctx := t.Context()
	if _, err := s.TestTask(ctx, TaskDefault); err == nil {
		t.Fatal("a test without a connection must fail")
	}
	c, err := s.SaveConnection(ctx, "", AIConnectionInput{Name: "c", Protocol: ProtocolOpenAI, BaseURL: ts.URL, Model: "m", APIKey: "sk"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.TestConnection(ctx, c.ID); err != nil || !r.OK || r.Model != "m" {
		t.Fatalf("chat probe %+v %v", r, err)
	}
	d, err := s.SaveConnection(ctx, "", AIConnectionInput{Name: "d", Protocol: ProtocolDecisions, BaseURL: ts.URL + "/decisions", APIKey: "sk"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveTask(ctx, TaskDefault, AITaskInput{Connection: d.ID}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.TestTask(ctx, TaskDefault); err != nil || !r.OK || r.Model != "dm-1" {
		t.Fatalf("decision probe %+v %v", r, err)
	}
}

func TestDecisionEndpoint(t *testing.T) {
	s := newTestService(t)
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/v1/systemone" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev", "answers": map[string]any{"q": map[string]any{"type": "noul", "noul": 0.9}}})
	}))
	defer ts.Close()
	s.SetHTTP(ts.Client())
	ctx := t.Context()
	in := AIConnectionInput{Name: "gw", Protocol: ProtocolDecisions, BaseURL: ts.URL + "/v1", Model: "openrouter/typesafe/jev-1.14", APIKey: "sk"}
	c, err := s.SaveConnection(ctx, "", in)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.TestConnection(ctx, c.ID)
	if err != nil || r.OK || !strings.Contains(r.Error, "/systemone on TypeSafe") || paths[0] != "/v1" {
		t.Fatalf("the URL is the endpoint itself: %+v %v %v", r, err, paths)
	}

	in.BaseURL, in.APIKey = ts.URL+"/v1/systemone/", ""
	if c, err = s.SaveConnection(ctx, c.ID, in); err != nil {
		t.Fatal(err)
	}
	if c.KeySet || c.BaseURL != ts.URL+"/v1/systemone" {
		t.Fatalf("a URL change drops the key: %+v", c)
	}
	in.APIKey = "sk"
	if c, err = s.SaveConnection(ctx, c.ID, in); err != nil {
		t.Fatal(err)
	}
	if r, err = s.TestConnection(ctx, c.ID); err != nil || !r.OK || !c.KeySet || c.Kind != KindDecision {
		t.Fatalf("gateway probe %+v %+v %v", c, r, err)
	}
}

func TestDefaultURLsStoreEmpty(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	in := AIConnectionInput{Name: "c", Protocol: ProtocolOpenAI, BaseURL: "https://openrouter.ai/api/v1/", Model: "m", APIKey: "sk"}
	c, err := s.SaveConnection(ctx, "", in)
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		protocol, base, want string
		keep                 bool
	}{
		{ProtocolOpenAI, "", "", true},
		{ProtocolOpenAI, "https://api.openai.com/v1", "https://api.openai.com/v1", false},
		{ProtocolOpenAI, "https://api.openai.com/v1", "https://api.openai.com/v1", true},
		{ProtocolOpenAI, "https://openrouter.ai/api/v1", "", false},
		{ProtocolAnthropic, "https://api.anthropic.com", "", false},
		{ProtocolAnthropic, "", "", true},
		{ProtocolDecisions, "https://openrouter.ai/api/alpha/decisions", "", false},
		{ProtocolDecisions, "", "", true},
		{ProtocolOpenAI, "", "", false},
	}
	for i, st := range steps {
		was := c.KeySet
		in = AIConnectionInput{Name: "c", Protocol: st.protocol, BaseURL: st.base, Model: "m"}
		if c, err = s.SaveConnection(ctx, c.ID, in); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if c.BaseURL != st.want || c.Protocol != st.protocol || c.KeySet != (was && st.keep) {
			t.Fatalf("step %d: %+v", i, c)
		}
		set, _ := s.Settings(ctx)
		if len(set.Connections) != 1 || set.Connections[0] != c {
			t.Fatalf("step %d: stored %+v", i, set.Connections)
		}
		if !c.KeySet {
			in.APIKey = "sk"
			if c, err = s.SaveConnection(ctx, c.ID, in); err != nil || !c.KeySet {
				t.Fatalf("step %d: key %+v %v", i, c, err)
			}
		}
	}
}

func TestLegacyProvidersUpgrade(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	legacy := []struct{ id, provider, base, model, protocol, wantBase, wantModel string }{
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af801", "decisions", "", "", ProtocolDecisions, "", ""},
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af802", "decisions", "https://gw.example.com/api/alpha", "x/y", ProtocolDecisions, "https://gw.example.com/api/alpha/decisions", "x/y"},
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af803", "decisions", "https://openrouter.ai/api/alpha", "", ProtocolDecisions, "", ""},
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af804", "typesafe", "", "", ProtocolDecisions, "https://api.typesafe.ai/v1/systemone", "jev-latest"},
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af805", "typesafe", "https://gw.example.com/v1", "openrouter/typesafe/jev-1.14", ProtocolDecisions, "https://gw.example.com/v1/systemone", "openrouter/typesafe/jev-1.14"},
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af806", "openai", "", "m", ProtocolOpenAI, "", "m"},
		{"01a16ee6-cd9a-7699-a4c9-49b81f6af807", "anthropic", "https://proxy.example.com", "", ProtocolAnthropic, "https://proxy.example.com", ""},
	}
	conns := []map[string]any{}
	for _, l := range legacy {
		key, _ := plainBox{}.Seal([]byte("sk"), sealCtx(l.id))
		conns = append(conns, map[string]any{"id": l.id, "name": l.provider, "provider": l.provider, "base_url": l.base, "model": l.model, "key": key})
	}
	if err := store.SaveJSON(ctx, s.d.Store.Q, settingKey, map[string]any{"connections": conns, "tasks": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	for round := range 2 {
		set, err := s.Settings(ctx)
		if err != nil || len(set.Connections) != len(legacy) {
			t.Fatalf("round %d: %+v %v", round, set, err)
		}
		for i, l := range legacy {
			c := set.Connections[i]
			if c.Protocol != l.protocol || c.BaseURL != l.wantBase || c.Model != l.wantModel || !c.KeySet || c.Kind != kindOf(l.protocol) {
				t.Fatalf("round %d %s: %+v", round, l.provider, c)
			}
			saved, err := s.SaveConnection(ctx, c.ID, AIConnectionInput{Name: c.Name, Protocol: c.Protocol, BaseURL: c.BaseURL, Model: c.Model})
			if err != nil || saved != c {
				t.Fatalf("round %d %s: an unchanged edit keeps the key: %+v %v", round, l.provider, saved, err)
			}
		}
	}
	var raw map[string]any
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, settingKey, &raw); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(raw); strings.Contains(string(b), `"provider"`) {
		t.Fatalf("saved state keeps the legacy field: %s", b)
	}
}
