package api

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

const (
	Prefix         = "/api/v1"
	CSRFHeader     = "X-CSRF-Token"
	DefaultMaxBody = 1 << 20
)

type Op struct {
	ID           string
	Method       string
	Path         string
	Summary      string
	Description  string
	Tag          string
	Scope        string
	ReadOnly     bool
	Destructive  bool
	External     bool
	Idempotent   bool
	Sudo         bool
	SudoIf       string
	SessionOnly  bool
	Public       bool
	NoMCP        bool
	NoAudit      bool
	Status       int
	MaxBody      int64
	ProxyTimeout time.Duration
	Produces     []string
	PlanBind     string
}

func (o *Op) MCP() bool { return !o.NoMCP && !o.Public && !o.SessionOnly }

func (o *Op) Permit(p *auth.Principal) error {
	if o.Scope != "" && !p.Allows(o.Scope) {
		return Forbidden("scope", "token lacks scope "+o.Scope)
	}
	if o.Sudo && p.IsSession() && !p.InSudo(time.Now()) {
		return Forbidden("sudo_required", "confirm with a second factor to continue")
	}
	if o.Sudo && !p.IsSession() && !p.Allows(auth.ScopeSudo) {
		return Forbidden("scope", "token lacks scope "+auth.ScopeSudo)
	}
	if o.Destructive && p.Source == auth.SourceToken && !p.Allows(auth.ScopeSudo) {
		return Forbidden("scope", "destructive operations over REST are not covered by plan approval and need scope "+auth.ScopeSudo)
	}
	return nil
}

type NotRunError struct{ Reason string }

func (e *NotRunError) Error() string { return e.Reason }

type Call struct {
	Method string
	Target string
	Body   []byte
	Node   string
	Key    string
}

type Change struct {
	Op     string `json:"op"`
	Tag    string `json:"tag"`
	Target string `json:"target,omitempty"`
	Scope  string `json:"-"`
}

type Registry struct {
	API      huma.API
	audit    *audit.Recorder
	ops      []*Op
	onChange func(Change)
	refused  *refusals
}

func (r *Registry) OnChange(fn func(Change)) { r.onChange = fn }

func NewRegistry(humaAPI huma.API, rec *audit.Recorder) *Registry {
	return &Registry{API: humaAPI, audit: rec, refused: newRefusals()}
}

func (r *Registry) Ops() []*Op { return r.ops }

func (r *Registry) ProxyTimeout(method, path string) time.Duration {
	path = strings.TrimPrefix(path, Prefix)
	for _, op := range r.ops {
		if op.ProxyTimeout > 0 && op.Method == method && samePath(op.Path, path) {
			return op.ProxyTimeout
		}
	}
	return 0
}

func samePath(pattern, path string) bool {
	want := strings.Split(pattern, "/")
	got := strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i, w := range want {
		if !strings.HasPrefix(w, "{") && w != got[i] {
			return false
		}
	}
	return true
}

func (r *Registry) Scopes() []string {
	seen := map[string]bool{}
	var out []string
	for _, op := range r.ops {
		if op.Scope != "" && !seen[op.Scope] {
			seen[op.Scope] = true
			out = append(out, op.Scope)
		}
	}
	return out
}

func (r *Registry) operation(op *Op) huma.Operation {
	if op.ReadOnly {
		op.Idempotent = true
	}
	if !op.Public && !op.SessionOnly && op.Scope == "" {
		panic("api: operation " + op.ID + " needs a scope")
	}
	hop := huma.Operation{
		OperationID:   op.ID,
		Method:        op.Method,
		Path:          op.Path,
		Summary:       op.Summary,
		Description:   op.Description,
		Tags:          []string{op.Tag},
		DefaultStatus: op.Status,
		MaxBodyBytes:  op.MaxBody,
		Middlewares:   huma.Middlewares{r.guard(op)},
		Extensions: map[string]any{
			"x-ingrest-scope":       op.Scope,
			"x-ingrest-read-only":   op.ReadOnly,
			"x-ingrest-destructive": op.Destructive,
			"x-ingrest-external":    op.External,
			"x-ingrest-idempotent":  op.Idempotent,
			"x-ingrest-sudo":        op.Sudo,
			"x-ingrest-session":     op.SessionOnly,
		},
	}
	if hop.MaxBodyBytes == 0 {
		hop.MaxBodyBytes = DefaultMaxBody
	}
	if len(op.Produces) > 0 {
		content := map[string]*huma.MediaType{}
		for _, ct := range op.Produces {
			schema := &huma.Schema{Type: huma.TypeString, Format: "binary"}
			if strings.HasPrefix(ct, "text/") {
				schema = &huma.Schema{Type: huma.TypeString}
			}
			content[ct] = &huma.MediaType{Schema: schema}
		}
		hop.Responses = map[string]*huma.Response{strconv.Itoa(cmp.Or(op.Status, http.StatusOK)): {Content: content}}
	}
	if !op.Public {
		hop.Security = []map[string][]string{{"bearer": {}}, {"session": {}}}
		if op.SessionOnly {
			hop.Security = []map[string][]string{{"session": {}}}
		}
	}
	r.ops = append(r.ops, op)
	return hop
}

func Register[I, O any](r *Registry, op Op, handler func(context.Context, *I) (*O, error)) {
	if _, stream := any((*O)(nil)).(*huma.StreamResponse); stream && len(op.Produces) == 0 {
		panic("api: streamed operation " + op.ID + " needs Produces")
	}
	checkInput(op.ID, reflect.TypeFor[I]())
	hop := r.operation(&op)
	huma.Register(r.API, hop, func(ctx context.Context, in *I) (*O, error) {
		out, err := handler(ctx, in)
		if err != nil {
			err = AuthError(err)
			var se huma.StatusError
			if !errors.As(err, &se) {
				slog.ErrorContext(ctx, "operation failed", "op", op.ID, "err", err)
				return nil, internalError(err)
			}
		}
		return out, err
	})
}

func RegisterSSE[I any](r *Registry, op Op, eventTypes map[string]any, handler func(context.Context, *I, sse.Sender)) {
	op.ReadOnly, op.NoMCP, op.NoAudit = true, true, true
	checkInput(op.ID, reflect.TypeFor[I]())
	sse.Register(r.API, r.operation(&op), eventTypes, handler)
}

func checkInput(op string, t reflect.Type) {
	if t.Kind() != reflect.Struct {
		return
	}
	for f := range t.Fields() {
		if !f.Anonymous {
			continue
		}
		if !f.IsExported() {
			panic("api: operation " + op + " embeds " + f.Type.String() + ", its parameters would be ignored: export the type")
		}
		checkInput(op, f.Type)
	}
}

func (r *Registry) guard(op *Op) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		p := auth.PrincipalFrom(ctx.Context())
		if err := authorize(ctx, op, p); err != nil {
			writeErr(r.API, ctx, err)
			return
		}
		mutating := !op.ReadOnly && !op.NoAudit
		logged := mutating || !op.NoAudit && audit.Extra(ctx.Context()) != nil
		if logged || !op.NoAudit {
			ctx = huma.WithContext(ctx, audit.WithCollector(ctx.Context()))
		}
		next(ctx)
		if op.Public && p == nil && ctx.Status() >= http.StatusBadRequest && !r.recordsRefusal(ctx) {
			return
		}
		if logged || !op.NoAudit && audit.Forced(ctx.Context()) {
			target := r.record(ctx, op, p)
			if mutating && r.onChange != nil && ctx.Status() < http.StatusBadRequest {
				r.onChange(Change{Op: op.ID, Tag: op.Tag, Target: target, Scope: op.Scope})
			}
		}
	}
}

func (r *Registry) recordsRefusal(ctx huma.Context) bool {
	if ctx.Status() == http.StatusTooManyRequests {
		return false
	}
	skipped, ok := r.refused.record(httpx.ClientIP(ctx.Context()), time.Now())
	if skipped > 0 {
		audit.Detail(ctx.Context(), "skipped_refusals", skipped)
	}
	return ok
}

func CSRFValid(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func authorize(ctx huma.Context, op *Op, p *auth.Principal) error {
	if op.Public {
		return nil
	}
	if p == nil {
		return Unauthorized()
	}
	if op.SessionOnly && !p.IsSession() {
		return Forbidden("session_required", "this operation requires an interactive session")
	}
	if p.IsSession() && p.Source == auth.SourceUI && !SafeMethod(ctx.Method()) && !CSRFValid(ctx.Header(CSRFHeader), p.CSRFToken) {
		return Forbidden("csrf", "missing or invalid CSRF token")
	}
	if p.Remote && !SafeMethod(ctx.Method()) {
		if k := undeclaredQuery(ctx); k != "" {
			return BadRequest("unknown_parameter", fmt.Sprintf("this node does not know the query parameter %q of %s: update it to the controller's version", k, op.ID))
		}
	}
	return op.Permit(p)
}

func undeclaredQuery(ctx huma.Context) string {
	hop := ctx.Operation()
	if hop == nil {
		return ""
	}
	u := ctx.URL()
	for k := range u.Query() {
		if k == "node" {
			continue
		}
		if !slices.ContainsFunc(hop.Parameters, func(p *huma.Param) bool { return p.In == "query" && p.Name == k }) {
			return k
		}
	}
	return ""
}

func (r *Registry) record(ctx huma.Context, op *Op, p *auth.Principal) string {
	c := audit.Collected(ctx.Context())
	e := audit.Entry{
		Source:    "anonymous",
		Actor:     "anonymous",
		IP:        httpx.ClientIP(ctx.Context()).String(),
		Operation: op.ID,
		Target:    c.Target,
		Status:    ctx.Status(),
		Details:   c.Details,
	}
	for k, v := range audit.Extra(ctx.Context()) {
		if _, ok := e.Details[k]; !ok {
			if e.Details == nil {
				e.Details = map[string]any{}
			}
			e.Details[k] = v
		}
	}
	switch {
	case p != nil:
		e.Source, e.Actor = string(p.Source), p.Actor
	case c.Actor != "":
		e.Source, e.Actor = c.Source, c.Actor
	}
	if e.Target == "" {
		e.Target = targetFromPath(ctx)
	}
	r.audit.Record(ctx.Context(), e)
	return e.Target
}

func internalError(err error) huma.StatusError {
	msg := err.Error()
	if errors.Is(err, syscall.ENOSPC) || strings.Contains(msg, "disk is full") || strings.Contains(msg, "disk I/O error") {
		return NewError(http.StatusInsufficientStorage, "storage", "the panel cannot write to disk; check free disk space")
	}
	if client.IsErrConnectionFailed(err) || errors.Is(err, engine.ErrNoRuntime) || errors.Is(err, context.DeadlineExceeded) && strings.Contains(msg, "docker") {
		return NewError(http.StatusServiceUnavailable, "docker_down", "Docker is not responding; check the docker service and try again")
	}
	return NewError(http.StatusInternalServerError, "internal", "internal error")
}

func targetFromPath(ctx huma.Context) string {
	for _, seg := range strings.Split(ctx.Operation().Path, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			return ctx.Param(strings.Trim(seg, "{}"))
		}
	}
	return ""
}

func writeErr(humaAPI huma.API, ctx huma.Context, err error) {
	var se huma.StatusError
	if !errors.As(err, &se) {
		se = internalError(err)
	}
	ctx.SetHeader("Content-Type", "application/problem+json")
	ctx.SetStatus(se.GetStatus())
	_ = humaAPI.Marshal(ctx.BodyWriter(), "application/json", se)
}

func SafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}
