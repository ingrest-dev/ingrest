package mcpserver

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	callsKeep    = 30 * 24 * time.Hour
	callWriteMax = 2 * time.Second
	maxCallName  = 128
)

var callsMaxRows int64 = 50_000

type callRecord struct {
	tool     string
	node     string
	status   int
	failed   bool
	reqBytes int
	res      *mcp.CallToolResult
	start    time.Time
}

func replyBytes(res *mcp.CallToolResult) int {
	if res == nil {
		return 0
	}
	n := 0
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			n += len(t.Text)
		}
	}
	return n
}

func (s *Server) recordCall(ctx context.Context, p *auth.Principal, r callRecord) {
	if s.deps.Store == nil || p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callWriteMax)
	defer cancel()
	failed := r.failed || r.res == nil || r.res.IsError
	if r.node == store.LocalNode {
		r.node = ""
	}
	err := s.deps.Store.Q.InsertMCPCall(ctx, db.InsertMCPCallParams{
		ID: uuid.Must(uuid.NewV7()).String(), CreatedAt: time.Now().UTC(), Actor: p.Actor, Tool: textx.Cut(r.tool, maxCallName), Node: textx.Cut(r.node, maxCallName),
		Status: int64(r.status), Failed: boolInt(failed), RequestBytes: int64(r.reqBytes), ResponseBytes: int64(replyBytes(r.res)),
		DurationMs: time.Since(r.start).Milliseconds(),
	})
	if err != nil {
		slog.Warn("mcp call journal", "tool", r.tool, "err", err)
	}
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Server) PruneCalls(ctx context.Context) error {
	if s.deps.Store == nil {
		return nil
	}
	q := s.deps.Store.Q
	if _, err := q.PruneMCPCalls(ctx, time.Now().UTC().Add(-callsKeep)); err != nil {
		return err
	}
	oldest, err := q.MCPCallAtRank(ctx, callsMaxRows-1)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = q.PruneMCPCallsBefore(ctx, oldest)
	return err
}

type MCPCall struct {
	ID            string    `json:"id"`
	CreatedAt     time.Time `json:"created_at"`
	Actor         string    `json:"actor"`
	Tool          string    `json:"tool" doc:"Tool the agent ran; ingrest_search for searches"`
	Node          string    `json:"node,omitempty" doc:"Node the call went to; empty for this server"`
	NodeName      string    `json:"node_name,omitempty"`
	Status        int       `json:"status,omitempty" doc:"HTTP status of the operation; absent when no operation ran"`
	Failed        bool      `json:"failed" doc:"The agent got an error reply"`
	RequestBytes  int64     `json:"request_bytes" doc:"Size of the tool arguments"`
	ResponseBytes int64     `json:"response_bytes" doc:"Size of the reply the agent got"`
	DurationMs    int64     `json:"duration_ms"`
}

type mcpCallsIn struct {
	Before string `query:"before" format:"uuid" doc:"Return calls older than this id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Actor  string `query:"actor" maxLength:"128"`
	Tool   string `query:"tool" maxLength:"128"`
}

type mcpCallsOut struct {
	Body struct {
		Items []MCPCall `json:"items"`
	}
}

func (s *Server) registerCalls(r *api.Registry) {
	api.Register(r, api.Op{
		ID: "listMCPCalls", Method: http.MethodGet, Path: "/mcp/calls", Tag: tag, SessionOnly: true, ReadOnly: true,
		Summary:     "List MCP tool calls, newest first",
		Description: "Every tool call over MCP with the sizes of its arguments and of the reply the agent got. Kept for 30 days, at most 50000 calls.",
	}, func(ctx context.Context, in *mcpCallsIn) (*mcpCallsOut, error) {
		items, err := s.listCalls(ctx, *in)
		if err != nil {
			return nil, err
		}
		out := &mcpCallsOut{}
		out.Body.Items = items
		return out, nil
	})
}

func (s *Server) listCalls(ctx context.Context, in mcpCallsIn) ([]MCPCall, error) {
	rows, err := s.deps.Store.Q.ListMCPCalls(ctx, db.ListMCPCallsParams{Before: cmp.Or(in.Before, "~"), Actor: in.Actor, Tool: in.Tool, MaxRows: int64(cmp.Or(in.Limit, 50))})
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	if nodes, err := s.deps.Store.Q.ListNodes(ctx); err == nil {
		for _, n := range nodes {
			names[n.ID] = n.Name
		}
	}
	out := make([]MCPCall, 0, len(rows))
	for _, c := range rows {
		out = append(out, MCPCall{
			ID: c.ID, CreatedAt: c.CreatedAt, Actor: c.Actor, Tool: c.Tool, Node: c.Node, NodeName: names[c.Node],
			Status: int(c.Status), Failed: c.Failed != 0, RequestBytes: c.RequestBytes, ResponseBytes: c.ResponseBytes, DurationMs: c.DurationMs,
		})
	}
	return out, nil
}
