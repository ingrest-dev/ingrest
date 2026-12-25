package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"
	ProtocolDecisions = "decisions"

	DefaultClaude    = "claude-opus-5-5"
	DefaultDecisions = "typesafe/jev-1.14"

	KindChat     = "chat"
	KindDecision = "decision"
	TaskDefault  = "default"

	settingKey     = "ai"
	maxConnections = 20
	openRouter     = upstream.OpenRouter
	anthropicBase  = upstream.Anthropic
	decisionsURL   = upstream.OpenRouterDecisions
)

var (
	ErrOff        = errors.New("no AI connection is configured")
	ErrNotFound   = errors.New("not found")
	ErrMismatch   = errors.New("the connection does not support this task")
	protocolNames = []string{ProtocolOpenAI, ProtocolAnthropic, ProtocolDecisions}
	defaultURLs   = map[string]string{ProtocolOpenAI: openRouter, ProtocolAnthropic: anthropicBase, ProtocolDecisions: decisionsURL}
)

func invalid(field, msg string) error { return &fielderr.Error{Field: field, Msg: msg} }

type Sealer interface {
	Seal(plaintext []byte, context string) ([]byte, error)
	Open(ciphertext []byte, context string) ([]byte, error)
}

type AIConnection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol" enum:"openai,anthropic,decisions" doc:"Wire protocol. openai: any OpenAI-compatible chat API (POST {base_url}/chat/completions), OpenRouter by default; anthropic: Anthropic Messages API (POST {base_url}/v1/messages); decisions: a decision API (OpenRouter Decisions, TypeSafe System One), base_url is the full endpoint URL"`
	Kind     string `json:"kind" enum:"chat,decision" readOnly:"true" doc:"decision for the decisions protocol, chat otherwise"`
	BaseURL  string `json:"base_url,omitempty" doc:"Empty uses the default: https://openrouter.ai/api/v1 (openai), https://api.anthropic.com (anthropic), https://openrouter.ai/api/alpha/decisions (decisions)"`
	Model    string `json:"model,omitempty" doc:"Default model; empty uses claude-opus-5-5 (anthropic) or typesafe/jev-1.14 (decisions)"`
	KeySet   bool   `json:"key_set" readOnly:"true"`
}

type AIConnectionInput struct {
	Name     string `json:"name" minLength:"1" maxLength:"60"`
	Protocol string `json:"protocol" enum:"openai,anthropic,decisions"`
	BaseURL  string `json:"base_url,omitempty" maxLength:"300" doc:"Base URL of a chat API or the full endpoint URL of a decision API; the default of the protocol is stored as empty"`
	Model    string `json:"model,omitempty" maxLength:"200"`
	APIKey   string `json:"api_key,omitempty" maxLength:"500" doc:"Empty keeps the stored key"`
	ClearKey bool   `json:"clear_key,omitempty" doc:"Remove the stored key"`
}

type AIEffective struct {
	Connection     string `json:"connection,omitempty"`
	ConnectionName string `json:"connection_name,omitempty"`
	Protocol       string `json:"protocol,omitempty"`
	Model          string `json:"model,omitempty" doc:"Empty means the protocol default"`
	Ready          bool   `json:"ready"`
	Error          string `json:"error,omitempty" doc:"Why the task cannot run"`
}

type AITask struct {
	Key        string      `json:"key"`
	Kinds      []string    `json:"kinds" doc:"Connection kinds the task supports: chat, decision"`
	Connection string      `json:"connection,omitempty" doc:"Connection id; empty follows the default task"`
	Model      string      `json:"model,omitempty" doc:"Model for this task; empty uses the model of the connection"`
	Effective  AIEffective `json:"effective"`
}

type AITaskInput struct {
	Connection string `json:"connection,omitempty" maxLength:"36" doc:"Connection id; empty follows the default task (for the default task: no connection)"`
	Model      string `json:"model,omitempty" maxLength:"200"`
}

type AISettings struct {
	Connections []AIConnection `json:"connections"`
	Tasks       []AITask       `json:"tasks" doc:"The default task first, then the tasks of panel features"`
}

type AIInput struct {
	Protocol string
	BaseURL  string
	Model    string
	APIKey   string
}

type AITest struct {
	OK         bool    `json:"ok"`
	Model      string  `json:"model,omitempty"`
	Error      string  `json:"error,omitempty"`
	DurationMS float64 `json:"duration_ms"`
}

type Config struct {
	Protocol, BaseURL, Model, Key string
}

func (c Config) Decision() bool { return c.Protocol == ProtocolDecisions }

func kindOf(protocol string) string {
	if protocol == ProtocolDecisions {
		return KindDecision
	}
	return KindChat
}

type Deps struct {
	Store    *store.Store
	Box      Sealer
	HTTP     *http.Client
	OnChange func(op, target string)
	Now      func() time.Time
}

type Service struct {
	d     Deps
	mu    sync.Mutex
	tasks map[string][]string
}

func NewService(d Deps) *Service {
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{d: d, tasks: map[string][]string{TaskDefault: {KindChat, KindDecision}}}
}

func (s *Service) SetHTTP(c *http.Client) { s.d.HTTP = c }

func (s *Service) RegisterTask(key string, kinds ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[key] = kinds
}

type storedConn struct {
	AIConnection
	Provider string `json:"provider,omitempty"`
	Key      []byte `json:"key,omitempty"`
}

func (c *storedConn) upgrade() {
	if c.Protocol != "" || c.Provider == "" {
		c.Provider = ""
		return
	}
	switch c.Provider {
	case "decisions":
		c.Protocol = ProtocolDecisions
		if c.BaseURL != "" {
			c.BaseURL += "/decisions"
		}
	case "typesafe":
		c.Protocol = ProtocolDecisions
		if c.BaseURL == "" {
			c.BaseURL = upstream.Typesafe
		}
		c.BaseURL += "/systemone"
		if c.Model == "" {
			c.Model = "jev-latest"
		}
	default:
		c.Protocol = c.Provider
	}
	if c.BaseURL == defaultURLs[c.Protocol] {
		c.BaseURL = ""
	}
	c.Provider = ""
}

type assignment struct {
	Connection string `json:"connection,omitempty"`
	Model      string `json:"model,omitempty"`
}

type state struct {
	Connections []storedConn          `json:"connections"`
	Tasks       map[string]assignment `json:"tasks"`
}

func sealCtx(id string) string { return "ai.key:" + id }

func (s *Service) load(ctx context.Context) (state, error) {
	st := state{Connections: []storedConn{}, Tasks: map[string]assignment{}}
	if _, err := store.LoadJSON(ctx, s.d.Store.Q, settingKey, &st); err != nil {
		return st, err
	}
	if st.Connections == nil {
		st.Connections = []storedConn{}
	}
	if st.Tasks == nil {
		st.Tasks = map[string]assignment{}
	}
	for i := range st.Connections {
		c := &st.Connections[i]
		c.upgrade()
		c.Kind, c.KeySet = kindOf(c.Protocol), len(c.Key) > 0
	}
	return st, nil
}

func protocolLabel(p string) string {
	switch p {
	case ProtocolDecisions:
		return "Decision API"
	case ProtocolAnthropic:
		return "Anthropic"
	}
	return "OpenAI-compatible"
}

func (s *Service) write(ctx context.Context, st state) error {
	return store.SaveJSON(ctx, s.d.Store.Q, settingKey, st)
}

func (s *Service) changed(op, target string) {
	if s.d.OnChange != nil {
		s.d.OnChange(op, target)
	}
}

func (s *Service) Settings(ctx context.Context) (AISettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return AISettings{}, err
	}
	out := AISettings{Connections: make([]AIConnection, 0, len(st.Connections)), Tasks: []AITask{}}
	for _, c := range st.Connections {
		out.Connections = append(out.Connections, c.AIConnection)
	}
	for _, key := range s.taskKeys() {
		a := st.Tasks[key]
		out.Tasks = append(out.Tasks, AITask{Key: key, Kinds: slices.Clone(s.tasks[key]), Connection: a.Connection, Model: a.Model, Effective: s.effective(st, key)})
	}
	return out, nil
}

func (s *Service) taskKeys() []string {
	keys := make([]string, 0, len(s.tasks))
	for k := range s.tasks {
		if k != TaskDefault {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return append([]string{TaskDefault}, keys...)
}

func (st state) conn(id string) *storedConn {
	for i := range st.Connections {
		if st.Connections[i].ID == id {
			return &st.Connections[i]
		}
	}
	return nil
}

func (s *Service) resolve(st state, task string) (*storedConn, string, error) {
	a := st.Tasks[task]
	if task != TaskDefault && a.Connection == "" {
		a = st.Tasks[TaskDefault]
	}
	var c *storedConn
	switch {
	case a.Connection != "":
		c = st.conn(a.Connection)
	case len(st.Connections) == 1:
		c = &st.Connections[0]
	}
	if c == nil {
		return nil, "", ErrOff
	}
	if kinds, ok := s.tasks[task]; ok && !slices.Contains(kinds, kindOf(c.Protocol)) {
		return c, "", ErrMismatch
	}
	model := a.Model
	if model == "" {
		model = c.Model
	}
	return c, model, nil
}

func (s *Service) effective(st state, task string) AIEffective {
	c, model, err := s.resolve(st, task)
	var e AIEffective
	if c != nil {
		e = AIEffective{Connection: c.ID, ConnectionName: c.Name, Protocol: c.Protocol, Model: model}
	}
	switch {
	case err != nil:
		e.Error = err.Error()
	case len(c.Key) == 0 || s.d.Box == nil:
		e.Error = "the connection has no API key"
	default:
		e.Ready = true
	}
	return e
}

func (s *Service) Effective(ctx context.Context, task string) AIEffective {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return AIEffective{Error: err.Error()}
	}
	return s.effective(st, task)
}

func (s *Service) Ready(ctx context.Context, task string) bool {
	return s.Effective(ctx, task).Ready
}

func (s *Service) Config(ctx context.Context, task string) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return Config{}, err
	}
	c, model, err := s.resolve(st, task)
	if err != nil {
		return Config{}, err
	}
	return s.config(c, model)
}

func (s *Service) config(c *storedConn, model string) (Config, error) {
	if len(c.Key) == 0 || s.d.Box == nil {
		return Config{Protocol: c.Protocol}, ErrOff
	}
	key, err := s.d.Box.Open(c.Key, sealCtx(c.ID))
	if err != nil {
		return Config{Protocol: c.Protocol}, errors.New("the API key cannot be decrypted")
	}
	return Config{Protocol: c.Protocol, BaseURL: c.BaseURL, Model: model, Key: string(key)}, nil
}

func (in *AIConnectionInput) normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL, in.Model, in.APIKey = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"), strings.TrimSpace(in.Model), strings.TrimSpace(in.APIKey)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 60 {
		return invalid("name", "1 to 60 characters")
	}
	if !slices.Contains(protocolNames, in.Protocol) {
		return invalid("protocol", "openai, anthropic or decisions")
	}
	if in.BaseURL == defaultURLs[in.Protocol] {
		in.BaseURL = ""
	}
	if in.BaseURL != "" {
		u, err := url.Parse(in.BaseURL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || len(in.BaseURL) > 300 {
			return invalid("base_url", "an http or https URL")
		}
	}
	if in.Protocol == ProtocolOpenAI && in.Model == "" {
		return invalid("model", "required for an OpenAI-compatible API")
	}
	if len(in.Model) > 200 {
		return invalid("model", "too long")
	}
	if len(in.APIKey) > 500 {
		return invalid("api_key", "too long")
	}
	return nil
}

func (s *Service) SaveConnection(ctx context.Context, id string, in AIConnectionInput) (AIConnection, error) {
	if err := in.normalize(); err != nil {
		return AIConnection{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return AIConnection{}, err
	}
	var c *storedConn
	if id == "" {
		if len(st.Connections) >= maxConnections {
			return AIConnection{}, invalid("name", "at most 20 connections")
		}
		st.Connections = append(st.Connections, storedConn{AIConnection: AIConnection{ID: uuid.Must(uuid.NewV7()).String()}})
		c = &st.Connections[len(st.Connections)-1]
	} else if c = st.conn(id); c == nil {
		return AIConnection{}, ErrNotFound
	}
	if in.ClearKey || in.Protocol != c.Protocol || in.BaseURL != c.BaseURL {
		c.Key = nil
	}
	if in.APIKey != "" {
		if s.d.Box == nil {
			return AIConnection{}, errors.New("secret storage is not available")
		}
		if c.Key, err = s.d.Box.Seal([]byte(in.APIKey), sealCtx(c.ID)); err != nil {
			return AIConnection{}, err
		}
	}
	c.Name, c.Protocol, c.BaseURL, c.Model = in.Name, in.Protocol, in.BaseURL, in.Model
	c.Kind, c.KeySet = kindOf(c.Protocol), len(c.Key) > 0
	out := c.AIConnection
	if id == "" && len(st.Connections) == 1 && st.Tasks[TaskDefault].Connection == "" {
		st.Tasks[TaskDefault] = assignment{Connection: out.ID, Model: st.Tasks[TaskDefault].Model}
	}
	if err := s.write(ctx, st); err != nil {
		return AIConnection{}, err
	}
	s.changed("saveAIConnection", out.Name)
	return out, nil
}

func (s *Service) DeleteConnection(ctx context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	c := st.conn(id)
	if c == nil {
		return "", ErrNotFound
	}
	name := c.Name
	st.Connections = slices.DeleteFunc(st.Connections, func(x storedConn) bool { return x.ID == id })
	for k, a := range st.Tasks {
		if a.Connection == id {
			delete(st.Tasks, k)
		}
	}
	if err := s.write(ctx, st); err != nil {
		return "", err
	}
	s.changed("deleteAIConnection", name)
	return name, nil
}

func (s *Service) SaveTask(ctx context.Context, key string, in AITaskInput) (AITask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kinds, ok := s.tasks[key]
	if !ok {
		return AITask{}, ErrNotFound
	}
	st, err := s.load(ctx)
	if err != nil {
		return AITask{}, err
	}
	in.Connection, in.Model = strings.TrimSpace(in.Connection), strings.TrimSpace(in.Model)
	if in.Connection != "" {
		c := st.conn(in.Connection)
		if c == nil {
			return AITask{}, invalid("connection", "no such connection")
		}
		if !slices.Contains(kinds, kindOf(c.Protocol)) {
			return AITask{}, invalid("connection", "this task cannot use a "+kindOf(c.Protocol)+" connection")
		}
	} else if key != TaskDefault {
		in.Model = ""
	}
	if len(in.Model) > 200 {
		return AITask{}, invalid("model", "too long")
	}
	if in.Connection == "" && in.Model == "" {
		delete(st.Tasks, key)
	} else {
		st.Tasks[key] = assignment(in)
	}
	if err := s.write(ctx, st); err != nil {
		return AITask{}, err
	}
	s.changed("updateAITask", key)
	return AITask{Key: key, Kinds: slices.Clone(kinds), Connection: in.Connection, Model: in.Model, Effective: s.effective(st, key)}, nil
}

func (s *Service) Import(ctx context.Context, in AIInput) error {
	s.mu.Lock()
	st, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil || len(st.Connections) > 0 {
		return err
	}
	c, err := s.SaveConnection(ctx, "", AIConnectionInput{Name: protocolLabel(in.Protocol), Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model, APIKey: in.APIKey})
	if err != nil {
		return err
	}
	_, err = s.SaveTask(ctx, TaskDefault, AITaskInput{Connection: c.ID})
	return err
}

func (s *Service) TestConnection(ctx context.Context, id string) (*AITest, error) {
	s.mu.Lock()
	st, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	c := st.conn(id)
	if c == nil {
		return nil, ErrNotFound
	}
	cfg, err := s.config(c, c.Model)
	if errors.Is(err, ErrOff) {
		return nil, invalid("api_key", "save an API key first")
	}
	if err != nil {
		return nil, err
	}
	return s.probe(ctx, cfg), nil
}

func (s *Service) TestTask(ctx context.Context, key string) (*AITest, error) {
	s.mu.Lock()
	_, ok := s.tasks[key]
	s.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	cfg, err := s.Config(ctx, key)
	if errors.Is(err, ErrOff) || errors.Is(err, ErrMismatch) {
		return nil, invalid("connection", err.Error())
	}
	if err != nil {
		return nil, err
	}
	return s.probe(ctx, cfg), nil
}

func (s *Service) probe(ctx context.Context, cfg Config) *AITest {
	start := s.d.Now()
	out := &AITest{}
	var err error
	if cfg.Decision() {
		ctx, cancel := context.WithTimeout(ctx, DecideTimeout)
		defer cancel()
		var ans map[string]Answer
		out.Model, ans, err = s.Decide(ctx, cfg, map[string]any{"sky": "a clear day at noon"}, map[string]Question{
			"q": {Type: "noul", Instructions: "The sky described in the state is blue."},
		})
		if err == nil && ans["q"].Noul == nil {
			err = errors.New("no answer")
		}
	} else {
		ctx, cancel := context.WithTimeout(ctx, ChatTimeout)
		defer cancel()
		schema := map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"ok": map[string]any{"type": "boolean"}},
			"required":             []string{"ok"},
			"additionalProperties": false,
		}
		var text string
		text, out.Model, err = s.Chat(ctx, cfg, "Answer with JSON only.", `Reply with {"ok": true}.`, schema)
		if err == nil {
			var v struct {
				OK bool `json:"ok"`
			}
			if json.Unmarshal([]byte(TrimJSON(text)), &v) != nil || !v.OK {
				err = errors.New("the answer is not valid JSON")
			}
		}
	}
	out.DurationMS = float64(s.d.Now().Sub(start).Milliseconds())
	if err != nil {
		out.Error = textx.Clip(err.Error(), 300)
		return out
	}
	out.OK = true
	return out
}

func TrimJSON(text string) string {
	text = strings.TrimSpace(text)
	text = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(text, "```json"), "```"), "```")
	return strings.TrimSpace(text)
}
