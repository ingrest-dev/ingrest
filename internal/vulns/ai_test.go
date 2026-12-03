package vulns

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/ai"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

type plainBox struct{}

func (plainBox) Seal(p []byte, c string) ([]byte, error) { return append([]byte(c+":"), p...), nil }

func (plainBox) Open(p []byte, c string) ([]byte, error) {
	return []byte(strings.TrimPrefix(string(p), c+":")), nil
}

type aiServer struct {
	answer  string
	runs    float64
	attack  [3]float64
	path    string
	model   string
	state   map[string]any
	qs      int
	allowed []any
	auth    string
	user    string
}

func (a *aiServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/chat/completions":
			a.auth = r.Header.Get("Authorization")
			schema := body["response_format"].(map[string]any)["json_schema"].(map[string]any)["schema"].(map[string]any)
			a.allowed = schema["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]any)
			a.user = body["messages"].([]any)[1].(map[string]any)["content"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": a.answer}, "finish_reason": "stop"}}})
		case "/v1/messages":
			a.auth = r.Header.Get("X-Api-Key")
			schema := body["output_config"].(map[string]any)["format"].(map[string]any)["schema"].(map[string]any)
			a.allowed = schema["properties"].(map[string]any)["action"].(map[string]any)["enum"].([]any)
			if _, ok := body["fallbacks"]; ok {
				t.Error("fallbacks must not be sent to a custom base URL")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_1", "type": "message", "role": "assistant", "model": body["model"], "stop_reason": "end_turn",
				"content": []any{map[string]any{"type": "text", "text": a.answer}}, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
			})
		case "/decisions", "/systemone":
			a.auth, a.path, a.model = r.Header.Get("Authorization"), r.URL.Path, body["model"].(string)
			a.state = body["state"].(map[string]any)
			qs := body["questions"].(map[string]any)
			a.qs = len(qs)
			answers := map[string]any{}
			for k := range qs {
				if strings.HasPrefix(k, "runs_") {
					answers[k] = map[string]any{"type": "noul", "noul": a.runs}
				} else {
					answers[k] = map[string]any{"type": "score", "probabilities": map[string]any{"0": a.attack[0], "1": a.attack[1], "2": a.attack[2]}}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": a.model + "-20261014", "answers": answers})
		default:
			http.NotFound(w, r)
		}
	})
}

func useAI(t *testing.T, s *Service, client *http.Client, in ai.AIInput, share bool) {
	t.Helper()
	if s.d.AI == nil {
		s.d.AI = ai.NewService(ai.Deps{Store: s.d.Store, Box: plainBox{}})
	}
	s.d.AI.SetHTTP(client)
	set, err := s.d.AI.Settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	if len(set.Connections) > 0 {
		id = set.Connections[0].ID
	}
	if _, err := s.d.AI.SaveConnection(t.Context(), id, ai.AIConnectionInput{Name: "test", Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model, APIKey: in.APIKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveAdvisor(t.Context(), VulnAdvisorInput{Enabled: true, ShareNames: share}); err != nil {
		t.Fatal(err)
	}
}

func TestAdvisorNeedsProvider(t *testing.T) {
	s := newTestService(t)
	s.d.AI = ai.NewService(ai.Deps{Store: s.d.Store, Box: plainBox{}})
	ctx := t.Context()
	if _, err := s.SaveAdvisor(ctx, VulnAdvisorInput{Enabled: true}); err == nil {
		t.Fatal("enabling without a provider key must fail")
	}
	if err := s.d.AI.Import(ctx, ai.AIInput{Protocol: ai.ProtocolOpenAI, Model: "m", APIKey: "sk-1"}); err != nil {
		t.Fatal(err)
	}
	v, err := s.SaveAdvisor(ctx, VulnAdvisorInput{Enabled: true})
	if err != nil || !v.Enabled || !v.Ready || v.Protocol != ai.ProtocolOpenAI {
		t.Fatalf("advisor %+v %v", v, err)
	}
}

func TestAIDowngradesQuarantine(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, fs := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}})
	srv := &aiServer{answer: `{"action":"notify","confidence":0.9,"reasoning":"Needs local access.","conditions":"local shell"}`}
	ts := httptest.NewServer(srv.handler(t))
	defer ts.Close()
	ctx := t.Context()
	useAI(t, s, ts.Client(), ai.AIInput{Protocol: ai.ProtocolOpenAI, BaseURL: ts.URL, Model: "test/model", APIKey: "sk-1"}, false)
	set := quarantinePolicy()
	set.Policies[0].AI = AIDowngrade
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-9999", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 || got[0].State != StateOpen || got[0].Kind != ActionQuarantine || got[0].AI == nil || !got[0].AI.Applied || got[0].AI.Model != "test/model" {
		t.Fatalf("downgraded quarantine expected: %+v", got)
	}
	if srv.auth != "Bearer sk-1" || len(srv.allowed) != 2 || strings.Contains(srv.user, "shop") || !strings.Contains(srv.user, "CVE-2026-9999") {
		t.Fatalf("request auth=%q allowed=%v user=%s", srv.auth, srv.allowed, srv.user)
	}
	now = now.Add(time.Hour)
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fs.calls) != 0 || len(liveResponses(t, s)) != 1 {
		t.Fatalf("a downgraded response stays a notification: %v", fs.calls)
	}
	srv.answer = `{"action":"quarantine","confidence":0.95,"reasoning":"Exploited in the wild.","conditions":"none"}`
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-9999", now), critical("CVE-2026-9998", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got = liveResponses(t, s)
	if len(got) != 1 || got[0].State != StatePending || got[0].AI.Applied || got[0].AI.Action != ActionQuarantine {
		t.Fatalf("a new advisory re-arms the quarantine: %+v", got)
	}
}

func TestAIAnthropicAndLowConfidence(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, _ := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}})
	srv := &aiServer{answer: `{"action":"notify","confidence":0.5,"reasoning":"Unsure.","conditions":""}`}
	ts := httptest.NewServer(srv.handler(t))
	defer ts.Close()
	ctx := t.Context()
	useAI(t, s, ts.Client(), ai.AIInput{Protocol: ai.ProtocolAnthropic, BaseURL: ts.URL, APIKey: "sk-ant"}, true)
	set := quarantinePolicy()
	set.Policies[0].AI = AIDowngrade
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-9999", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 || got[0].State != StatePending || got[0].AI == nil || got[0].AI.Applied || got[0].AI.Model != ai.DefaultClaude || got[0].AI.Error != "" {
		t.Fatalf("low confidence keeps the policy action: %+v %+v", got, got[0].AI)
	}
	if srv.auth != "sk-ant" {
		t.Fatalf("auth %q", srv.auth)
	}
	srv.answer = "not json"
	v, err := s.TestAdvisor(ctx)
	if err != nil || v.Error == "" {
		t.Fatalf("a broken answer is reported: %+v %v", v, err)
	}
}

func TestAIDecisionProviders(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, _ := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}})
	srv := &aiServer{runs: 0.1, attack: [3]float64{0.2, 0.1, 0.7}}
	ts := httptest.NewServer(srv.handler(t))
	defer ts.Close()
	ctx := t.Context()
	useAI(t, s, ts.Client(), ai.AIInput{Protocol: ai.ProtocolDecisions, BaseURL: ts.URL + "/decisions", APIKey: "sk-or-1"}, false)
	set := quarantinePolicy()
	set.Policies[0].AI = AIDowngrade
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-9999", now), critical("CVE-2026-9998", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 || got[0].State != StateOpen || got[0].AI == nil || !got[0].AI.Applied || len(got[0].AI.Signals) != 2 {
		t.Fatalf("decision model downgrade expected: %+v", got)
	}
	av := got[0].AI
	if av.Model != ai.DefaultDecisions+"-20261014" || av.Action != ActionNotify || av.Confidence < 0.92 || av.Signals[0].Risk > 0.08 {
		t.Fatalf("verdict %+v", av)
	}
	if srv.auth != "Bearer sk-or-1" || srv.path != "/decisions" || srv.model != ai.DefaultDecisions || srv.qs != 4 || srv.state["name"] != nil || srv.state["reachable_from_internet"] != true {
		t.Fatalf("request path=%s model=%s questions=%d state=%v", srv.path, srv.model, srv.qs, srv.state)
	}
	srv.runs = 0.9
	v, err := s.Control(ctx, got[0].ID, "advise", 0, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if v.State != StateOpen || v.AI == nil || v.AI.Action != ActionQuarantine || v.AI.Applied {
		t.Fatalf("advise refreshes the verdict only: %+v", v)
	}
	if _, err := s.Control(ctx, "missing", "advise", 0, "admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("advise on a missing response: %v", err)
	}
	srv.runs = 0.1
	if s.consultBudget(ctx) != maxDecisions {
		t.Fatal("decision models get a larger budget")
	}

	useAI(t, s, ts.Client(), ai.AIInput{Protocol: ai.ProtocolDecisions, BaseURL: ts.URL + "/systemone", Model: "jev-latest", APIKey: "ts-1"}, false)
	srv.runs = 0.95
	tv, err := s.TestAdvisor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tv.Error != "" || tv.Action != ActionQuarantine || tv.Confidence < 0.7 || srv.path != "/systemone" || srv.model != "jev-latest" {
		t.Fatalf("typesafe verdict %+v path=%s model=%s", tv, srv.path, srv.model)
	}
}

func TestAIKeepsKEV(t *testing.T) {
	pol := &VulnPolicy{AI: AIDowngrade, AIConfidence: 0.8}
	verdict := func() *VulnAIVerdict { return &VulnAIVerdict{Action: ActionNotify, Confidence: 0.99} }
	plain := &candidate{kind: ActionQuarantine, policy: pol, advs: map[string]*VulnAdvisory{"CVE-1": {ID: "CVE-1"}}}
	v := VulnResponse{State: StatePending}
	applyVerdict(plain, &v, verdict())
	if v.State != StateOpen || !v.AI.Applied {
		t.Fatalf("plain advisory downgraded: %+v", v)
	}
	kev := &candidate{kind: ActionQuarantine, policy: pol, advs: map[string]*VulnAdvisory{"CVE-1": {ID: "CVE-1"}, "CVE-2": {ID: "CVE-2", Intel: VulnIntel{KEV: true}}}}
	v = VulnResponse{State: StatePending}
	applyVerdict(kev, &v, verdict())
	if v.State != StatePending || v.AI.Applied || v.Note != noteKEVKept {
		t.Fatalf("KEV advisory must keep the action: %+v", v)
	}
}

func TestAdviseOnAResponseGoneDuringTheConsult(t *testing.T) {
	now := time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)
	s, _ := newRespondService(t, &now, []sites.Site{{ID: "s1", Name: "shop"}})
	srv := &aiServer{runs: 0.1, attack: [3]float64{0.2, 0.1, 0.7}}
	drop := ""
	h := srv.handler(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if drop != "" {
			if _, err := s.d.Store.DB.ExecContext(r.Context(), "DELETE FROM vuln_responses WHERE id = ?", drop); err != nil {
				t.Error(err)
			}
		}
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
	ctx := t.Context()
	useAI(t, s, ts.Client(), ai.AIInput{Protocol: ai.ProtocolDecisions, BaseURL: ts.URL + "/decisions", APIKey: "sk-or-1"}, false)
	set := quarantinePolicy()
	set.Policies[0].AI = AIDowngrade
	if _, err := s.SaveResponse(ctx, set); err != nil {
		t.Fatal(err)
	}
	tg := target{key: "ctr:docker:web", kind: KindContainer, name: "web", sites: []VulnSiteRef{{ID: "s1", Name: "shop"}}, exposed: true}
	if _, err := s.merge(ctx, tg, lockReport(critical("CVE-2026-9999", now))); err != nil {
		t.Fatal(err)
	}
	if err := s.Respond(ctx); err != nil {
		t.Fatal(err)
	}
	got := liveResponses(t, s)
	if len(got) != 1 {
		t.Fatalf("responses %+v", got)
	}
	drop = got[0].ID
	if _, err := s.Control(ctx, got[0].ID, "advise", 0, "admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("advise on a response removed meanwhile: %v", err)
	}
}
