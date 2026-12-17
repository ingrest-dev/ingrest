package app

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/mcpserver"
)

type recallScore struct {
	n, top1, top3, top6 int
	rr                  float64
	misses              []string
}

func (r recallScore) String() string {
	pct := func(k int) float64 { return 100 * float64(k) / float64(max(r.n, 1)) }
	return fmt.Sprintf("n=%d top1=%.1f%% top3=%.1f%% top6=%.1f%% mrr=%.3f", r.n, pct(r.top1), pct(r.top3), pct(r.top6), r.rr/float64(max(r.n, 1)))
}

func TestMCPSearchRecall(t *testing.T) {
	raw, err := os.ReadFile("testdata/search_queries.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Q     string   `json:"q"`
		Want  []string `json:"want"`
		Split string   `json:"split"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	a, _ := newTestApp(t)
	p := &auth.Principal{Source: auth.SourceToken, Actor: "recall", Scopes: []string{"*", "sudo", auth.ScopeMCPDestructive}}
	server := a.MCP.ForPrincipal(t.Context(), p, mcpserver.Conn{Profile: mcpserver.ProfileCompact})
	ct, st := mcp.NewInMemoryTransports()
	if _, err := server.Connect(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "recall", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	scores := map[string]*recallScore{"train": {}, "test": {}}
	for _, c := range cases {
		res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"query": c.Q, "limit": 50}})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Matches []string `json:"matches"`
		}
		_ = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out)
		if len(known) == 0 {
			all, _ := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"limit": 50}})
			var page struct {
				Total int `json:"total"`
			}
			_ = json.Unmarshal([]byte(all.Content[0].(*mcp.TextContent).Text), &page)
			for off := 0; off < page.Total; off += 50 {
				r, _ := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "ingrest_search", Arguments: map[string]any{"limit": 50, "offset": off}})
				var pg struct {
					Matches []string `json:"matches"`
				}
				_ = json.Unmarshal([]byte(r.Content[0].(*mcp.TextContent).Text), &pg)
				for _, m := range pg.Matches {
					known[strings.SplitN(m, " ", 2)[0]] = true
				}
			}
		}
		for _, w := range c.Want {
			if !known[w] {
				t.Fatalf("%q wants unknown tool %s", c.Q, w)
			}
		}
		rank := 0
		for i, m := range out.Matches {
			if slices.Contains(c.Want, strings.SplitN(m, " ", 2)[0]) {
				rank = i + 1
				break
			}
		}
		sc := scores[c.Split]
		sc.n++
		if rank > 0 {
			sc.rr += 1 / float64(rank)
		}
		switch {
		case rank == 1:
			sc.top1++
			fallthrough
		case rank > 0 && rank <= 3:
			sc.top3++
			fallthrough
		case rank > 0 && rank <= 6:
			sc.top6++
		default:
			sc.misses = append(sc.misses, fmt.Sprintf("%s (rank %d, want %s)", c.Q, rank, strings.Join(c.Want, "|")))
		}
	}
	for _, name := range mcpserver.KeywordTools() {
		if !known[name] {
			t.Errorf("keywords for unknown tool %s", name)
		}
	}
	for _, split := range []string{"train", "test"} {
		sc := scores[split]
		t.Logf("%s: %s", split, sc)
		if 100*sc.top6 < 93*sc.n || 100*sc.top1 < 72*sc.n {
			t.Errorf("%s recall fell: %s, want top6 >= 93%% and top1 >= 72%%", split, sc)
		}
		if os.Getenv("RECALL_MISSES") != "" {
			for _, m := range sc.misses {
				t.Logf("  miss %s", m)
			}
		}
	}
}
