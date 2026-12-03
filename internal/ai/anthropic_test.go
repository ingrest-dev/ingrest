package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type anthropicCall struct {
	url    string
	header http.Header
	body   map[string]any
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeAnthropic(t *testing.T, replies ...string) (*Service, *[]anthropicCall) {
	t.Helper()
	calls := &[]anthropicCall{}
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		*calls = append(*calls, anthropicCall{url: r.URL.String(), header: r.Header, body: body})
		status, text, _ := strings.Cut(replies[min(len(*calls), len(replies))-1], " ")
		code := http.StatusOK
		if status == "429" {
			code = http.StatusTooManyRequests
		}
		if status == "500" {
			code = http.StatusInternalServerError
		}
		if status == "400" {
			code = http.StatusBadRequest
		}
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(text))}, nil
	})}
	return &Service{d: Deps{HTTP: client}}, calls
}

func TestAnthropicRequest(t *testing.T) {
	s, calls := fakeAnthropic(t, `200 {"stop_reason":"end_turn","content":[{"type":"thinking","text":"no"},{"type":"text","text":"{\"a\""},{"type":"text","text":":1}"}]}`)
	schema := map[string]any{"type": "object"}
	text, err := s.anthropic(t.Context(), "", "claude-x", "key", "sys", "hello", schema)
	if err != nil || text != `{"a":1}` {
		t.Fatalf("%q, %v", text, err)
	}
	c := (*calls)[0]
	if c.url != "https://api.anthropic.com/v1/messages?beta=true" {
		t.Fatal(c.url)
	}
	if c.header.Get("X-Api-Key") != "key" || c.header.Get("Anthropic-Version") != anthropicVersion || c.header.Get("Authorization") != "" {
		t.Fatalf("%v", c.header)
	}
	if c.header.Get("Anthropic-Beta") != anthropicFallback || c.body["fallbacks"] != "default" {
		t.Fatalf("no fallback: %v", c.body)
	}
	raw, _ := json.Marshal(c.body)
	for _, want := range []string{`"model":"claude-x"`, `"max_tokens":16000`, `"effort":"medium"`, `"format":{"schema":{"type":"object"},"type":"json_schema"}`, `"role":"user"`, `"text":"hello"`, `"text":"sys"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
}

func TestAnthropicGateway(t *testing.T) {
	s, calls := fakeAnthropic(t, `200 {"content":[]}`)
	if _, err := s.anthropic(t.Context(), "https://gw.example/anthropic/", "m", "k", "s", "u", nil); err != nil {
		t.Fatal(err)
	}
	c := (*calls)[0]
	if c.url != "https://gw.example/anthropic/v1/messages?beta=true" {
		t.Fatal(c.url)
	}
	if c.header.Get("Anthropic-Beta") != "" || c.body["fallbacks"] != nil {
		t.Fatalf("fallback sent to a gateway: %v", c.body)
	}
}

func TestAnthropicOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		replies []string
		calls   int
		want    string
		err     string
	}{
		{"retries a rate limit once", []string{"429 {}", `200 {"content":[{"type":"text","text":"ok"}]}`}, 2, "ok", ""},
		{"retries a server error once", []string{"500 {}", `200 {"content":[{"type":"text","text":"ok"}]}`}, 2, "ok", ""},
		{"gives up after one retry", []string{"429 {}", "429 {}"}, 2, "", "anthropic API: HTTP 429"},
		{"does not retry a bad request", []string{"400 {}"}, 1, "", "anthropic API: HTTP 400"},
		{"reports a refusal", []string{`200 {"stop_reason":"refusal"}`}, 1, "", "declined"},
		{"reports a cut answer", []string{`200 {"stop_reason":"max_tokens"}`}, 1, "", "cut off"},
		{"rejects broken JSON", []string{"200 nope"}, 1, "", "unexpected response"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, calls := fakeAnthropic(t, c.replies...)
			text, err := s.anthropic(t.Context(), "", "m", "k", "s", "u", nil)
			if len(*calls) != c.calls {
				t.Fatalf("calls %d", len(*calls))
			}
			if c.err == "" && (err != nil || text != c.want) {
				t.Fatalf("%q, %v", text, err)
			}
			if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("error %v", err)
			}
		})
	}
}
