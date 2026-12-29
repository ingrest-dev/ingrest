package mcpserver

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	planTTL     = 5 * time.Minute
	approvalTTL = 30 * time.Minute
	approvedTTL = 10 * time.Minute
	planKeep    = 30 * 24 * time.Hour
	maxPlans    = 50
	planContext = "mcp.plan"
	StatusPend  = "pending"
	statusPlan  = "planned"
	statusOK    = "approved"
	statusNo    = "rejected"
	statusDone  = "executed"
	maxPreview  = 16 << 10
	maxTarget   = 8 << 10
	planBudget  = 64 << 20
)

var targetKeys = []string{"name", "domain", "title", "username", "image", "slug", "path", "key"}

const maxAuditText = 512

var (
	secretLineRe = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_.-]*)\s*[=:]`)
	assignRe     = regexp.MustCompile(`^[+\-\s]*(?:export\s+)?([A-Za-z_][A-Za-z0-9_.-]*)(\s*[=:]\s*)(?:(?i:bearer|basic)\s+)?`)
	urlSecretRe  = regexp.MustCompile("(?i)\\b([a-z][a-z0-9+.-]*://(?:[^/@\\s:]*:)?)([^/@\\s:;&|<>()$`'\"\\\\]+)@")
)

func pairName(m map[string]any) string {
	for _, k := range []string{"key", "name"} {
		if s, ok := m[k].(string); ok {
			return s
		}
	}
	return ""
}

type MCPApproval struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind" enum:"call,access" doc:"call: one destructive call; access: the agent asks for an access window, which only opening a window can grant"`
	Node      string          `json:"node,omitempty" doc:"Name of the server the call runs on; empty for this one"`
	Reason    string          `json:"reason,omitempty" doc:"Why the agent asks for access, in its own words"`
	Minutes   int             `json:"minutes,omitempty" doc:"Length of the access window the agent asks for"`
	Tool      string          `json:"tool"`
	Summary   string          `json:"summary"`
	Actor     string          `json:"actor"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Arguments json.RawMessage `json:"arguments" doc:"Call arguments with secret values masked"`
	Target    string          `json:"target,omitempty" doc:"Name of the object the call acts on"`
	Preview   string          `json:"preview,omitempty" doc:"Dry run output taken when the plan was made"`
	Readable  bool            `json:"readable" doc:"False when the stored arguments cannot be decrypted; such a plan cannot be approved"`
	Status    string          `json:"status" enum:"pending,approved,rejected,executed,expired"`
	CreatedAt time.Time       `json:"created_at"`
	ExpiresAt time.Time       `json:"expires_at"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
	DecidedBy string          `json:"decided_by,omitempty"`
	Result    int             `json:"result,omitempty" doc:"HTTP status of the executed call"`
}

func argsHash(args string) string { return textx.SHA256Hex([]byte(args)) }

func redactText(x string) string {
	if strings.Contains(x, "\n") || len(x) > maxAuditText {
		return fmt.Sprintf("***%d bytes", len(x))
	}
	if m := secretLineRe.FindStringSubmatch(x); m != nil && audit.SecretKey(m[1]) {
		return m[1] + "=***"
	}
	return audit.MaskURL(x)
}

func maskLines(x string) string {
	lines := strings.Split(x, "\n")
	for i, l := range lines {
		if m := assignRe.FindStringSubmatchIndex(l); m != nil && audit.SecretKey(l[m[2]:m[3]]) {
			end := m[1] + valueEnd(l[m[1]:], l[m[4]:m[5]] == "=")
			if end > m[1] {
				lines[i] = l[:m[5]] + hidden(l[m[5]:end]) + l[end:]
			}
		}
	}
	return urlSecretRe.ReplaceAllStringFunc(strings.Join(lines, "\n"), func(u string) string {
		m := urlSecretRe.FindStringSubmatch(u)
		return m[1] + hidden(m[2]) + "@"
	})
}

func valueEnd(s string, words bool) int {
	quote, open := byte(0), 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '`' || c == '$' && strings.HasPrefix(s[i:], "$("):
			if quote != 0 && i == open+1 {
				return open
			}
			return i
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote, open = c, i
		case strings.IndexByte(";&|<>()", c) >= 0, words && (c == ' ' || c == '\t'):
			return i
		}
	}
	return len(s)
}

func hidden(value string) string {
	n := utf8.RuneCountInString(value)
	if n == 0 {
		return value
	}
	return fmt.Sprintf("***[%d hidden]", n)
}

func redact(v any) any { return mask(v, redactText, audit.SQL) }

func maskAll(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = maskAll(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = maskAll(item)
		}
		return out
	case string:
		if x == "" {
			return x
		}
		return "***"
	}
	return v
}

func mask(v any, text, sql func(string) string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		marked, _ := x["secret"].(bool)
		secretPair := marked || audit.SecretKey(pairName(x))
		for k, item := range x {
			s, ok := item.(string)
			if ok && s != "" && (audit.SecretKey(k) || secretPair && k == "value") {
				out[k] = "***"
				continue
			}
			if !ok && audit.SecretKey(k) {
				out[k] = maskAll(item)
				continue
			}
			if ok && k == "sql" && sql != nil {
				out[k] = sql(s)
				continue
			}
			out[k] = mask(item, text, sql)
		}
		return out
	case string:
		return text(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = mask(item, text, sql)
		}
		return out
	}
	return v
}

func (s *Server) changed(op, target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange(op, target)
	}
}

func (s *Server) plan(ctx context.Context, t *tool, p *auth.Principal, args map[string]any, canonical string, g gate) *mcp.CallToolResult {
	target, body, err := buildRequest(t, args)
	if err != nil {
		return errorResult(err.Error())
	}
	if len(target) > maxTarget {
		return errorResult("no plan was made: an id or a query argument is too long")
	}
	if limit := cmp.Or(t.op.MaxBody, api.DefaultMaxBody); limit > 0 && int64(len(body)) > limit {
		return errorResult(fmt.Sprintf("no plan was made: the arguments take %d bytes, this tool accepts %d", len(body), limit))
	}
	if err := t.op.Permit(p); err != nil {
		return errorResult(err.Error())
	}
	var preview []byte
	if !t.dryRun {
		if out := t.invalidBody(body); out != nil {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(out)}}}
		}
	}
	if t.dryRun {
		dry := maps.Clone(args)
		dry[dryRunArg] = true
		target, body, err := buildRequest(t, dry)
		if err != nil {
			return errorResult(err.Error())
		}
		status, out, err := s.exec.Execute(audit.WithExtra(ctx, map[string]any{"tool": t.def.Name}), p, api.Call{Method: t.op.Method, Target: target, Body: body, Node: argNode(args)})
		if err != nil {
			return errorResult("the preview failed: " + err.Error())
		}
		out = withoutSent(status, out)
		if status == http.StatusUnprocessableEntity {
			out = t.invalidHint(out)
		}
		switch {
		case status == http.StatusBadRequest && olderNode(out):
			preview = []byte("no preview: the node is older than the controller and has no dry run here; update the node to see one")
		case status >= 400:
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(bytes.TrimSpace(out))}}}
		default:
			preview = bytes.TrimSpace(out)
		}
	}
	if bound, ok := t.bindPlan(args, preview); ok {
		canonical = bound
	}
	view := t.previewView(preview, args)
	if view != nil && g.closed() && needsSudo(t) {
		view = "shown to the person who approves this plan: it can hold data that needs sudo"
	}
	return s.newPlan(ctx, t, p, canonical, s.targetName(ctx, t, p, args), preview, view)
}

func (t *tool) bindPlan(args map[string]any, preview []byte) (string, bool) {
	if t.op.PlanBind == "" {
		return "", false
	}
	v, _ := decodeJSON(preview)
	doc, _ := v.(map[string]any)
	id, _ := doc[t.op.PlanBind].(string)
	if id == "" {
		return "", false
	}
	bound := maps.Clone(args)
	delete(bound, detailArg)
	bound[t.op.PlanBind] = id
	raw, _ := json.Marshal(bound)
	return string(raw), true
}

func cutPreview(preview []byte) []byte {
	if len(preview) <= maxPreview {
		return preview
	}
	return append(bytes.Clone(preview[:maxPreview]), []byte("\n[preview cut]")...)
}

var keepIdentity = []string{"id", "name", "updated_at"}

func (t *tool) previewView(preview []byte, args map[string]any) any {
	if preview == nil {
		return nil
	}
	v, ok := decodeJSON(preview)
	if !ok {
		return string(cutPreview(preview))
	}
	doc, isObj := v.(map[string]any)
	if d, _ := args[detailArg].(string); !isObj || d == detailFull {
		return cutJSON(v, preview)
	}
	req := requestFields(args)
	var cut []string
	for k, val := range doc {
		if obj, ok := val.(map[string]any); ok && obj["id"] != nil {
			doc[k] = otherFields(obj, req, true, t.op.Method == http.MethodPut)
			cut = append(cut, k)
		}
	}
	if len(cut) == 0 {
		return cutJSON(v, preview)
	}
	slices.Sort(cut)
	how := "call again with detail=full"
	if t.getTool != "" {
		how = t.getTool + " shows the rest, or call again with detail=full"
	}
	doc["left_out"] = strings.Join(cut, ", ") + ": only fields that differ from this call are shown; " + how
	return cutJSON(doc, preview)
}

func cutJSON(v any, preview []byte) any {
	raw, err := marshal(v)
	if err != nil || len(raw) > maxPreview {
		return string(cutPreview(preview))
	}
	return json.RawMessage(raw)
}

func requestFields(args map[string]any) map[string]any {
	req := map[string]any{}
	if body, ok := args[bodyArg].(map[string]any); ok {
		maps.Copy(req, body)
	}
	for k, v := range args {
		if !metaArgNames[k] {
			req[k] = v
		}
	}
	return req
}

func otherFields(obj, req map[string]any, identity, replace bool) map[string]any {
	out := map[string]any{}
	if identity {
		for _, k := range keepIdentity {
			if v, ok := obj[k]; ok {
				out[k] = v
			}
		}
	}
	if replace && !identity {
		for k, v := range obj {
			if _, sent := req[k]; !sent && !emptyValue(v) {
				out[k] = v
			}
		}
	}
	for k, want := range req {
		got, ok := obj[k]
		if !ok || reflect.DeepEqual(got, want) {
			continue
		}
		gm, isMap := got.(map[string]any)
		wm, isMap2 := want.(map[string]any)
		if !isMap || !isMap2 {
			out[k] = got
			continue
		}
		if sub := otherFields(gm, wm, false, replace); len(sub) > 0 {
			out[k] = sub
		}
	}
	return out
}

func olderNode(body []byte) bool {
	var e struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	return json.Unmarshal(body, &e) == nil && e.Code == "unknown_parameter" && strings.Contains(e.Detail, `"`+dryRunArg+`"`)
}

func (s *Server) targetName(ctx context.Context, t *tool, p *auth.Principal, args map[string]any) string {
	if t.parent == "" {
		return ""
	}
	path := t.parent
	for _, a := range t.params {
		if a.in == "path" {
			path = strings.ReplaceAll(path, "{"+a.name+"}", url.PathEscape(fmt.Sprint(args[a.name])))
		}
	}
	status, out, err := s.exec.Execute(audit.WithExtra(ctx, map[string]any{"tool": t.def.Name}), p, api.Call{Method: http.MethodGet, Target: path, Node: argNode(args)})
	if err != nil || status >= 400 {
		return ""
	}
	var row map[string]any
	if json.Unmarshal(out, &row) != nil {
		return ""
	}
	for _, k := range targetKeys {
		if v, ok := row[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func (s *Server) newPlan(ctx context.Context, t *tool, p *auth.Principal, args, target string, preview []byte, view any) *mcp.CallToolResult {
	s.planMu.Lock()
	defer s.planMu.Unlock()
	set, err := s.load(ctx)
	if err != nil {
		return errorResult("cannot create a plan: " + err.Error())
	}
	g := s.gate(ctx, set, p)
	now := store.Now()
	owner := principalKey(p)
	n, err := s.deps.Store.Q.CountActiveMCPPlans(ctx, db.CountActiveMCPPlansParams{Owner: owner, ExpiresAt: now})
	if err != nil {
		return errorResult("cannot create a plan: " + err.Error())
	}
	if n >= maxPlans {
		return errorResult("too many pending plans, try again later")
	}
	kept, err := s.deps.Store.Q.MCPPlanBytes(ctx, db.MCPPlanBytesParams{Owner: owner, CreatedAt: now.Add(-24 * time.Hour)})
	if err != nil {
		return errorResult("cannot create a plan: " + err.Error())
	}
	if kept+int64(len(args)) > planBudget {
		return errorResult(fmt.Sprintf("no plan was made: the plans of this connection took %d MB in the last 24 hours, the most it may keep; try again later or send less text", planBudget>>20))
	}
	waiting, err := s.deps.Store.Q.CountPendingMCPPlans(ctx, db.CountPendingMCPPlansParams{Owner: owner, ExpiresAt: now})
	if err != nil {
		return errorResult("cannot create a plan: " + err.Error())
	}
	id := uuid.Must(uuid.NewV7()).String()
	status, ttl := statusPlan, planTTL
	if g.confirm {
		status, ttl = StatusPend, approvalTTL
	}
	sealed, err := s.deps.Box.Seal([]byte(args), planContext)
	if err != nil {
		return errorResult("cannot create a plan: " + err.Error())
	}
	var sealedPreview []byte
	if preview != nil {
		if sealedPreview, err = s.deps.Box.Seal(cutPreview(preview), planContext); err != nil {
			return errorResult("cannot create a plan: " + err.Error())
		}
	}
	expires := now.Add(ttl)
	err = s.deps.Store.Q.CreateMCPPlan(ctx, db.CreateMCPPlanParams{
		ID: id, Tool: t.def.Name, Summary: t.op.Summary, Owner: owner, Actor: p.Actor, Method: t.op.Method, Path: t.op.Path,
		Args: sealed, ArgsHash: argsHash(args), Status: status, CreatedAt: now, ExpiresAt: expires, Target: target, Preview: sealedPreview,
	})
	if err != nil {
		return errorResult("cannot create a plan: " + err.Error())
	}
	if s.deps.Audit != nil {
		s.deps.Audit.Record(ctx, audit.Entry{
			Source: string(p.Source), Actor: p.Actor, IP: p.IP.String(), Operation: "mcpPlanCreated", Target: id, Status: http.StatusOK,
			Details: map[string]any{"tool": t.def.Name, "target": target, "approval": g.confirm},
		})
	}
	out := map[string]any{
		"plan_id":    id,
		"operation":  t.def.Name,
		"summary":    t.op.Summary,
		"expires_at": expires,
		"next":       "Review the plan, then " + againHint(ctx, t, id) + " to apply it.",
	}
	if target != "" {
		out["target"] = target
	}
	if view != nil {
		out["preview"] = view
	}
	if g.confirm {
		out["approval"] = StatusPend
		wait := "A person must approve this plan in the Ingrest panel (API & MCP, approvals) before it expires."
		if g.window {
			wait = "A person must approve this plan or open an access window for this connection in the Ingrest panel (API & MCP, approvals) before it expires."
		}
		out["next"] = wait + " Wait with mcp_get_plan (timeout_s up to 55), then " + againHint(ctx, t, id) + "."
		s.changed("mcpApprovalRequested", id)
		if s.deps.Notify != nil && (!g.window || waiting == 0) {
			summary := t.op.Summary
			if node := s.planNode(ctx, args); node != "" {
				summary += " (" + node + ")"
			}
			go s.deps.Notify(context.WithoutCancel(ctx), id, summary, p.Actor)
		}
	}
	raw, _ := marshal(out)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

func (s *Server) consumePlan(ctx context.Context, id string, t *tool, p *auth.Principal, args string, confirm bool) (db.McpPlan, error) {
	now := store.Now()
	owner := principalKey(p)
	n, err := s.deps.Store.Q.ConsumeMCPPlan(ctx, db.ConsumeMCPPlanParams{ID: id, Owner: owner, Tool: t.def.Name, ArgsHash: argsHash(args), Confirm: confirm, ExpiresAt: now})
	if err != nil {
		return db.McpPlan{}, err
	}
	row, gerr := s.deps.Store.Q.GetMCPPlan(ctx, id)
	if n == 1 && gerr == nil {
		if row.Status == statusDone && row.DecidedBy != "" {
			s.changed("mcpApprovalExecuted", id)
		}
		return row, nil
	}
	if gerr != nil || row.Owner != owner {
		return row, errors.New("plan_id is unknown; request a new plan")
	}
	switch {
	case row.Tool != t.def.Name || row.ArgsHash != argsHash(args):
		return row, errors.New("arguments changed since the plan was made; request a new plan")
	case row.Status == StatusPend && now.Before(row.ExpiresAt):
		return row, fmt.Errorf("plan is waiting for approval in the panel until %s; call again after it is approved", row.ExpiresAt.Format(time.RFC3339))
	case row.Status == statusNo:
		return row, fmt.Errorf("plan was rejected by %s", row.DecidedBy)
	case row.Status == statusDone:
		return row, errors.New("plan was already applied; request a new plan")
	case row.Status == statusPlan && confirm && now.Before(row.ExpiresAt):
		return row, errors.New("approval in the panel is now required; request a new plan")
	}
	return row, errors.New("plan expired; request a new plan")
}

func retryablePlan(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

func (s *Server) planResult(ctx context.Context, pl *db.McpPlan, status int) {
	ctx = context.WithoutCancel(ctx)
	var err error
	if retryablePlan(status) {
		prior := statusPlan
		if pl.DecidedBy != "" {
			prior = statusOK
		}
		err = s.deps.Store.Q.ReleaseMCPPlan(ctx, db.ReleaseMCPPlanParams{Status: prior, Result: int64(status), ID: pl.ID})
	} else {
		err = s.deps.Store.Q.SetMCPPlanResult(ctx, db.SetMCPPlanResultParams{Result: int64(status), ID: pl.ID})
	}
	if err != nil {
		slog.Warn("mcp plan result", "plan", pl.ID, "err", err)
	}
}

func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	lastPrune := time.Time{}
	for {
		now := store.Now()
		if n, err := s.deps.Store.Q.ExpireMCPPlans(ctx, now); err == nil && n > 0 {
			s.changed("mcpApprovalExpired", "")
		}
		if n, err := s.deps.Store.Q.ExpireMCPWindows(ctx, now); err == nil && n > 0 {
			s.changed("mcpWindowEnded", "")
		}
		if now.Sub(lastPrune) > time.Hour {
			lastPrune = now
			_ = s.deps.Store.Q.PruneMCPPlans(ctx, now.Add(-planKeep))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) approvalView(r db.McpPlan, nodes map[string]string) MCPApproval {
	out := MCPApproval{
		ID: r.ID, Kind: approvalCall, Tool: r.Tool, Summary: r.Summary, Actor: r.Actor, Method: r.Method, Path: r.Path, Status: r.Status,
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, DecidedBy: r.DecidedBy, Result: int(r.Result), Arguments: json.RawMessage("{}"), Target: r.Target,
	}
	if r.DecidedAt.Valid {
		out.DecidedAt = &r.DecidedAt.Time
	}
	if plain, err := s.deps.Box.Open(r.Args, planContext); err == nil {
		var v any
		if json.Unmarshal(plain, &v) == nil {
			args, _ := v.(map[string]any)
			if r.Tool == accessTool {
				out.Kind, out.Method, out.Path = approvalAccess, "", ""
				out.Reason, _ = args["reason"].(string)
				minutes, _ := args["minutes"].(float64)
				out.Minutes = int(minutes)
				out.Readable = true
				if out.Status == statusDone {
					out.Status = statusOK
				}
				return out
			}
			if node := argNode(args); node != "" {
				out.Node = cmp.Or(nodes[node], node)
			}
			if b, err := json.Marshal(mask(v, maskLines, nil)); err == nil {
				out.Arguments, out.Readable = b, true
			}
		}
	}
	if len(r.Preview) > 0 {
		if plain, err := s.deps.Box.Open(r.Preview, planContext); err == nil {
			out.Preview = maskLines(string(plain))
		}
	}
	return out
}

func (s *Server) Approvals(ctx context.Context, status string, limit int) ([]MCPApproval, error) {
	rows, err := s.deps.Store.Q.ListMCPPlans(ctx, db.ListMCPPlansParams{Status: status, Lim: int64(limit)})
	if err != nil {
		return nil, err
	}
	nodes := s.nodeLabels(ctx)
	out := make([]MCPApproval, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.approvalView(r, nodes))
	}
	return out, nil
}

func (s *Server) Decide(ctx context.Context, id string, approve bool, actor string) (*MCPApproval, error) {
	now := store.Now()
	status, expires := statusNo, now
	if approve {
		status, expires = statusOK, now.Add(approvedTTL)
		row, err := s.deps.Store.Q.GetMCPPlan(ctx, id)
		if err == nil && row.Tool == accessTool {
			return nil, api.Conflict("access_request", "this request asks for an access window; open one or reject it")
		}
		if err == nil && !s.approvalView(row, nil).Readable {
			return nil, api.Conflict("approval_unreadable", "the stored arguments cannot be read; ask the agent for a new plan")
		}
	}
	n, err := s.deps.Store.Q.DecideMCPPlan(ctx, db.DecideMCPPlanParams{
		Status: status, DecidedAt: sql.NullTime{Time: now, Valid: true}, DecidedBy: actor, ExpiresAt: expires, ID: id, ExpiresAt_2: now,
	})
	if err != nil {
		return nil, err
	}
	row, err := s.deps.Store.Q.GetMCPPlan(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && row.Status == statusPlan {
		return nil, api.NotFound()
	}
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, api.Conflict("approval_decided", "this request is no longer pending")
	}
	s.changed("mcpApprovalDecided", id)
	v := s.approvalView(row, s.nodeLabels(ctx))
	return &v, nil
}

func againHint(ctx context.Context, t *tool, id string) string {
	if connFrom(ctx).compact() {
		return fmt.Sprintf(`call %s%s with tool=%q and arguments {"plan_id":%q}`, metaPrefix, KindDestroy, t.def.Name, id)
	}
	return fmt.Sprintf(`call %s again with arguments {"plan_id":%q}`, t.def.Name, id)
}

func (s *Server) planArgs(ctx context.Context, id string, t *tool, p *auth.Principal) (map[string]any, error) {
	row, err := s.deps.Store.Q.GetMCPPlan(ctx, id)
	if err != nil || row.Owner != principalKey(p) || row.Tool != t.def.Name {
		return nil, errors.New("plan_id is unknown; request a new plan")
	}
	plain, err := s.deps.Box.Open(row.Args, planContext)
	if err != nil {
		return nil, errors.New("plan_id cannot be read; request a new plan")
	}
	args, ok := parseArgs(plain)
	if !ok {
		return nil, errors.New("plan_id cannot be read; request a new plan")
	}
	return args, nil
}

const samePreview = "same_as_preview"

func (s *Server) appliedReply(pl *db.McpPlan, out []byte) []byte {
	if len(pl.Preview) == 0 {
		return out
	}
	preview, err := s.deps.Box.Open(pl.Preview, planContext)
	if err != nil {
		return out
	}
	return sincePreview(preview, out)
}

func sincePreview(preview, out []byte) []byte {
	before, ok := decodeJSON(preview)
	if !ok {
		return out
	}
	after, ok := decodeJSON(out)
	if !ok {
		return out
	}
	b, isObj := before.(map[string]any)
	a, isObj2 := after.(map[string]any)
	if !isObj || !isObj2 || a[samePreview] != nil {
		return out
	}
	rest, dropped := newFields(b, a)
	if !dropped {
		return out
	}
	rest[samePreview] = "fields equal to the plan preview are left out"
	raw, err := marshal(rest)
	if err != nil {
		return out
	}
	return raw
}

func newFields(before, after map[string]any) (map[string]any, bool) {
	out := make(map[string]any, len(after))
	dropped := false
	for k, v := range after {
		old, seen := before[k]
		if !seen || k == "id" || k == "name" {
			out[k] = v
			continue
		}
		if reflect.DeepEqual(old, v) {
			dropped = true
			continue
		}
		om, isMap := old.(map[string]any)
		nm, isMap2 := v.(map[string]any)
		if !isMap || !isMap2 {
			out[k] = v
			continue
		}
		sub, d := newFields(om, nm)
		out[k], dropped = sub, dropped || d
	}
	return out, dropped
}

func emptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case bool:
		return !x
	case json.Number:
		return x == "0"
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}
