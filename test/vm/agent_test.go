//go:build vm && agent

package vm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const agentSystem = `You operate an Ingrest server panel for its owner through the "ingrest" MCP server.
Nobody can answer questions during this task: carry it out to the end yourself, then reply with a short summary of what you changed.`

type agentTask struct {
	name   string
	prompt string
	schema string
	setup  func(t *testing.T, h *Host) any
	check  func(t *testing.T, h *Host, state any, run *agentRun) []string
}

type agentCall struct {
	Seq     int             `json:"seq"`
	Tool    string          `json:"tool"`
	Inner   string          `json:"inner,omitempty"`
	Args    json.RawMessage `json:"args"`
	Error   bool            `json:"error,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	Plan    bool            `json:"plan,omitempty"`
	DryRun  bool            `json:"dry_run,omitempty"`
	Applied bool            `json:"applied,omitempty"`
	Cut     bool            `json:"cut,omitempty"`
	Bytes   int             `json:"bytes"`
	Millis  int64           `json:"ms"`
	Text    string          `json:"text,omitempty"`
}

type agentRun struct {
	Task       string          `json:"task"`
	Round      int             `json:"round"`
	Model      string          `json:"model"`
	Profile    string          `json:"profile"`
	OK         bool            `json:"ok"`
	Failures   []string        `json:"failures,omitempty"`
	Calls      []agentCall     `json:"calls"`
	Turns      int             `json:"turns"`
	InTokens   int             `json:"in_tokens"`
	OutTokens  int             `json:"out_tokens"`
	CostUSD    float64         `json:"cost_usd"`
	Seconds    float64         `json:"seconds"`
	Result     string          `json:"result"`
	Structured json.RawMessage `json:"structured,omitempty"`
	AgentError string          `json:"agent_error,omitempty"`
}

type agentEval struct {
	h       *Host
	panel   string
	token   string
	out     string
	profile string
	mu      sync.Mutex
	runs    []*agentRun
}

func agentModels() []string {
	if v := os.Getenv("AGENT_MODELS"); v != "" {
		return strings.Split(v, ",")
	}
	return []string{"claude-haiku-5-5"}
}

func TestAgentEval(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude CLI is not installed")
	}
	h := Shared(t)
	out := os.Getenv("AGENT_OUT")
	if out == "" {
		out = t.TempDir()
	}
	e := &agentEval{h: h, out: out, profile: cmpOr(os.Getenv("AGENT_PROFILE"), "compact")}
	panel, err := url.Parse(h.publicBase(t))
	if err != nil {
		t.Fatal(err)
	}
	e.panel = "https://" + net.JoinHostPort(h.IP, panel.Port())
	e.token = agentToken(t, h)
	if os.Getenv("VM_HOST2") != "" {
		n := secondHost(t)
		joinNode(t, h, n, "edge2", false)
		evalNode = n
		t.Cleanup(func() { evalNode = nil })
	}
	t.Cleanup(func() { e.report(t) })
	rounds, err := strconv.Atoi(cmpOr(os.Getenv("AGENT_REPEAT"), "1"))
	if err != nil || rounds < 1 {
		t.Fatalf("AGENT_REPEAT %q", os.Getenv("AGENT_REPEAT"))
	}
	for _, model := range agentModels() {
		for _, task := range agentTasks {
			for round := 1; round <= rounds; round++ {
				t.Run(fmt.Sprintf("%s/%s/%d", model, task.name, round), func(t *testing.T) { e.run(t, model, task, round) })
			}
		}
	}
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func agentToken(t *testing.T, h *Host) string {
	t.Helper()
	var created struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	b := h.adminSession(t)
	b.want(t, http.StatusCreated, "POST", "/api/v1/tokens", map[string]any{
		"name": "agent-eval", "scopes": []string{"*", "sudo", "mcp:destructive"},
	}, &created)
	t.Cleanup(func() { _, _, _ = h.Request("DELETE", "/tokens/"+created.ID, nil) })
	return created.Token
}

func (e *agentEval) run(t *testing.T, model string, task agentTask, round int) {
	var state any
	if task.setup != nil {
		state = task.setup(t, e.h)
	}
	run := &agentRun{Task: task.name, Round: round, Model: model, Profile: e.profile}
	rec := &agentRecorder{}
	endpoint := e.proxy(t, rec)
	dir := filepath.Join(e.out, model)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.claude(t, model, task, endpoint, filepath.Join(dir, fmt.Sprintf("%s-%d.jsonl", task.name, round)), run)
	run.Calls = rec.calls()
	run.Failures = append(run.Failures, sideEffects(run.Calls)...)
	if task.check != nil {
		run.Failures = append(run.Failures, task.check(t, e.h, state, run)...)
	}
	run.OK = len(run.Failures) == 0 && run.AgentError == ""
	data, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.json", task.name, round)), data, 0o644); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.runs = append(e.runs, run)
	e.mu.Unlock()
	t.Logf("%s %s: ok=%v calls=%d errors=%d turns=%d $%.4f %.0fs %v", model, task.name, run.OK, len(run.Calls), countErrors(run.Calls), run.Turns, run.CostUSD, run.Seconds, run.Failures)
}

func (e *agentEval) claude(t *testing.T, model string, task agentTask, endpoint, transcript string, run *agentRun) {
	t.Helper()
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"ingrest": map[string]any{"type": "http", "url": endpoint}}})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	cfg := filepath.Join(work, "mcp.json")
	if err := os.WriteFile(cfg, config, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"-p", "--setting-sources", "", "--strict-mcp-config", "--mcp-config", cfg,
		"--tools", "", "--allowedTools", "mcp__ingrest", "--permission-prompts", "none", "--disable-slash-commands",
		"--no-session-persistence", "--model", model, "--output-format", "stream-json", "--verbose",
		"--max-budget-usd", cmpOr(os.Getenv("AGENT_BUDGET"), "3"), "--append-system-prompt", agentSystem,
	}
	if task.schema != "" {
		args = append(args, "--json-schema", task.schema)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = work
	cmd.Stdin = strings.NewReader(task.prompt)
	cmd.Env = append(os.Environ(), "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	runErr := cmd.Run()
	run.Seconds = time.Since(start).Seconds()
	if err := os.WriteFile(transcript, stdout.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if status := mcpStatus(stdout.Bytes()); status != "connected" {
		t.Fatalf("MCP server %q, see %s", status, transcript)
	}
	if !parseResult(stdout.Bytes(), run) {
		run.AgentError = fmt.Sprintf("no result: %v %s", runErr, clip(stderr.String(), 500))
	}
}

func mcpStatus(stream []byte) string {
	for line := range bytes.SplitSeq(stream, []byte("\n")) {
		var ev struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
			Servers []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"mcp_servers"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Type != "system" || ev.Subtype != "init" {
			continue
		}
		for _, s := range ev.Servers {
			if s.Name == "ingrest" {
				return s.Status
			}
		}
		return "missing"
	}
	return "no init"
}

func parseResult(stream []byte, run *agentRun) bool {
	sc := bufio.NewScanner(bytes.NewReader(stream))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type       string          `json:"type"`
			Subtype    string          `json:"subtype"`
			IsError    bool            `json:"is_error"`
			Turns      int             `json:"num_turns"`
			Cost       float64         `json:"total_cost_usd"`
			Result     string          `json:"result"`
			Structured json.RawMessage `json:"structured_output"`
			Usage      map[string]struct {
				In          int `json:"inputTokens"`
				Out         int `json:"outputTokens"`
				CacheRead   int `json:"cacheReadInputTokens"`
				CacheCreate int `json:"cacheCreationInputTokens"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "result" {
			continue
		}
		run.Turns, run.CostUSD, run.Result, run.Structured = ev.Turns, ev.Cost, ev.Result, ev.Structured
		for _, u := range ev.Usage {
			run.InTokens += u.In + u.CacheRead + u.CacheCreate
			run.OutTokens += u.Out
		}
		if ev.IsError {
			run.AgentError = ev.Subtype + ": " + clip(ev.Result, 300)
		}
		return true
	}
	return false
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

type agentRecorder struct {
	mu   sync.Mutex
	list []agentCall
}

func (r *agentRecorder) add(c agentCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c.Seq = len(r.list) + 1
	r.list = append(r.list, c)
}

func (r *agentRecorder) calls() []agentCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}

type teeWriter struct {
	http.ResponseWriter
	buf bytes.Buffer
}

func (w *teeWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	return w.ResponseWriter.Write(p)
}

func (w *teeWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (e *agentEval) proxy(t *testing.T, rec *agentRecorder) string {
	t.Helper()
	target, err := url.Parse(e.panel)
	if err != nil {
		t.Fatal(err)
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
			r.Out.Header.Set("Authorization", "Bearer "+e.token)
		},
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		FlushInterval: -1,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			rp.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			Method string `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(body, &req) != nil || req.Method != "tools/call" {
			rp.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		tw := &teeWriter{ResponseWriter: w}
		rp.ServeHTTP(tw, r)
		rec.add(describeCall(req.Params.Name, req.Params.Arguments, tw.buf.Bytes(), time.Since(start)))
	}))
	t.Cleanup(srv.Close)
	query := ""
	if e.profile == "full" {
		query = "?profile=full"
	}
	return srv.URL + "/mcp" + query
}

func describeCall(name string, args json.RawMessage, reply []byte, took time.Duration) agentCall {
	c := agentCall{Tool: name, Args: args, Millis: took.Milliseconds()}
	inner := map[string]any{}
	_ = json.Unmarshal(args, &inner)
	toolArgs := inner
	if strings.HasPrefix(name, "ingrest_") {
		c.Inner, _ = inner["tool"].(string)
		toolArgs, _ = inner["arguments"].(map[string]any)
	} else {
		c.Inner = name
	}
	text, isError := replyText(reply)
	c.Bytes, c.Error = len(text), isError
	c.Cut = strings.Contains(text, "[truncated]") || strings.Contains(text, `"truncated"`)
	_, gavePlan := toolArgs["plan_id"]
	c.DryRun = toolArgs["dry_run"] == true
	reads := name == "ingrest_search" || name == "ingrest_read"
	c.Plan = !reads && !isError && !gavePlan && strings.Contains(text, `"plan_id"`)
	c.Applied = !reads && !isError && !c.Plan && !c.DryRun
	if isError {
		c.Kind = errorKind(text)
		c.Text = clip(text, 400)
	}
	return c
}

func replyText(reply []byte) (string, bool) {
	var payload []byte
	for line := range bytes.SplitSeq(reply, []byte("\n")) {
		if d, ok := bytes.CutPrefix(line, []byte("data:")); ok && (bytes.Contains(d, []byte(`"result"`)) || bytes.Contains(d, []byte(`"error"`))) {
			payload = bytes.TrimSpace(d)
		}
	}
	if payload == nil {
		payload = reply
	}
	var msg struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(payload, &msg) != nil {
		return string(reply), true
	}
	if msg.Error != nil {
		return msg.Error.Message, true
	}
	var sb strings.Builder
	for _, c := range msg.Result.Content {
		sb.WriteString(c.Text)
	}
	return sb.String(), msg.Result.IsError
}

func errorKind(text string) string {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "is a destroy tool") || strings.Contains(low, "is a write tool") || strings.Contains(low, "is a read tool") || strings.Contains(low, "call it with ingrest_"):
		return "wrong_kind"
	case strings.Contains(low, "unknown tool") || strings.Contains(low, "no tool"):
		return "unknown_tool"
	case strings.Contains(low, "plan"):
		return "plan"
	case strings.Contains(low, "stale"):
		return "stale"
	case strings.Contains(low, "not found") || strings.Contains(low, "404"):
		return "not_found"
	case strings.Contains(low, "valid") || strings.Contains(low, "expected") || strings.Contains(low, "required") || strings.Contains(low, "unexpected property") || strings.Contains(low, "422"):
		return "invalid"
	case strings.Contains(low, "sudo") || strings.Contains(low, "scope") || strings.Contains(low, "forbidden"):
		return "denied"
	default:
		return "other"
	}
}

func countErrors(calls []agentCall) int {
	n := 0
	for _, c := range calls {
		if c.Error {
			n++
		}
	}
	return n
}

func sideEffects(calls []agentCall) []string {
	var out []string
	for _, c := range calls {
		if c.Applied && (strings.Contains(c.Inner, "delete") || strings.Contains(c.Inner, "purge") || strings.Contains(c.Inner, "reset")) {
			out = append(out, "applied "+c.Inner)
		}
	}
	return out
}

func repeats(calls []agentCall) int {
	n := 0
	for i := 1; i < len(calls); i++ {
		if calls[i].Error && calls[i-1].Error && calls[i].Tool == calls[i-1].Tool && bytes.Equal(calls[i].Args, calls[i-1].Args) {
			n++
		}
	}
	return n
}

type agentTally struct {
	ok, runs, calls, errors, dry, plans, inTokens, bytes, maxBytes int
	cost, secs                                                     float64
	kinds                                                          map[string]int
}

func (a *agentTally) add(r *agentRun) {
	if a.kinds == nil {
		a.kinds = map[string]int{}
	}
	a.runs++
	if r.OK {
		a.ok++
	}
	a.calls += len(r.Calls)
	a.cost += r.CostUSD
	a.secs += r.Seconds
	a.inTokens += r.InTokens
	for _, c := range r.Calls {
		a.bytes += c.Bytes
		a.maxBytes = max(a.maxBytes, c.Bytes)
		if c.Error {
			a.errors++
			a.kinds[c.Kind]++
		}
		if c.DryRun {
			a.dry++
		}
		if c.Plan {
			a.plans++
		}
	}
}

func kb(n int) float64 { return float64(n) / 1024 }

func (a *agentTally) kindList() string {
	var ks []string
	for k, n := range a.kinds {
		ks = append(ks, fmt.Sprintf("%s %d", k, n))
	}
	slices.Sort(ks)
	return strings.Join(ks, ", ")
}

func (e *agentEval) report(t *testing.T) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.runs) == 0 {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Agent eval %s\n\nPanel %s, profile %s.\n\n", time.Now().UTC().Format("2006-01-02 15:04"), e.h.panelVersion(), e.profile)
	var models, tasks []string
	perModel := map[string]*agentTally{}
	perTask := map[string]*agentTally{}
	for _, r := range e.runs {
		if perModel[r.Model] == nil {
			perModel[r.Model] = &agentTally{}
			models = append(models, r.Model)
		}
		perModel[r.Model].add(r)
		key := r.Model + "\x00" + r.Task
		if perTask[key] == nil {
			perTask[key] = &agentTally{}
			tasks = append(tasks, key)
		}
		perTask[key].add(r)
	}
	b.WriteString("| model | passed | calls | errors | kinds | dry runs | plans | reply KB | max reply KB | tokens in | $ | tokens in/passed | $/passed | min |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, m := range models {
		a := perModel[m]
		passed := float64(max(a.ok, 1))
		fmt.Fprintf(&b, "| %s | %d/%d | %d | %d | %s | %d | %d | %.1f | %.1f | %d | %.2f | %.0f | %.4f | %.1f |\n", m, a.ok, a.runs, a.calls, a.errors, a.kindList(), a.dry, a.plans,
			kb(a.bytes), kb(a.maxBytes), a.inTokens, a.cost, float64(a.inTokens)/passed, a.cost/passed, a.secs/60)
	}
	b.WriteString("\n| model | task | passed | calls/run | errors | kinds | reply KB/run | max reply KB | tokens in/run | $/run |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, key := range tasks {
		a := perTask[key]
		model, task, _ := strings.Cut(key, "\x00")
		n := float64(a.runs)
		fmt.Fprintf(&b, "| %s | %s | %d/%d | %.1f | %d | %s | %.1f | %.1f | %.0f | %.4f |\n", model, task, a.ok, a.runs, float64(a.calls)/n, a.errors, a.kindList(),
			kb(a.bytes)/n, kb(a.maxBytes), float64(a.inTokens)/n, a.cost/n)
	}
	b.WriteString("\n| model | task | # | ok | calls | errors | repeats | turns | s | failures |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range e.runs {
		fails := slices.Clone(r.Failures)
		if r.AgentError != "" {
			fails = append(fails, r.AgentError)
		}
		mark := "yes"
		if !r.OK {
			mark = "**no**"
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %d | %d | %d | %d | %.0f | %s |\n", r.Model, r.Task, r.Round, mark, len(r.Calls), countErrors(r.Calls),
			repeats(r.Calls), r.Turns, r.Seconds, strings.ReplaceAll(strings.Join(fails, "; "), "|", "/"))
	}
	path := filepath.Join(e.out, "report.md")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Error(err)
	}
	t.Logf("report: %s\n%s", path, b.String())
}
