package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/server"
)

const (
	mcpMaxLine  = 64 << 20
	mcpParallel = 8
	mcpMetaVer  = "io.modelcontextprotocol/protocolVersion"
)

func init() {
	register("mcp", "serve MCP over stdio, forwarding calls to the running panel", runMCP)
}

func socketClient(path string) *http.Client {
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", path)
		},
	}}
}

func socketCall(ctx context.Context, path, method, target string, body []byte) (int, []byte, error) {
	var rd io.Reader = http.NoBody
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://ingrest"+api.Prefix+target, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := socketClient(path).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, err
}

type mcpBridge struct {
	client      *http.Client
	destructive bool
	query       string
	mu          sync.Mutex
	version     string
}

type mcpMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name string         `json:"name"`
		URI  string         `json:"uri"`
		Meta map[string]any `json:"_meta"`
	} `json:"params"`
}

func (b *mcpBridge) post(ctx context.Context, line []byte) (*http.Response, error) {
	target := "http://ingrest/mcp"
	if b.query != "" {
		target += "?" + b.query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(line))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if b.destructive {
		req.Header.Set(server.HeaderDestructive, "1")
	}
	var msg mcpMessage
	if json.Unmarshal(line, &msg) == nil {
		req.Header.Set("Mcp-Method", msg.Method)
		if name := msg.Params.Name + msg.Params.URI; name != "" {
			req.Header.Set("Mcp-Name", name)
		}
	}
	version, _ := msg.Params.Meta[mcpMetaVer].(string)
	if version == "" {
		b.mu.Lock()
		version = b.version
		b.mu.Unlock()
	}
	if version != "" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	return b.client.Do(req)
}

func (b *mcpBridge) remember(reply []byte) {
	var r struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &r) == nil && r.Result.ProtocolVersion != "" {
		b.mu.Lock()
		b.version = r.Result.ProtocolVersion
		b.mu.Unlock()
	}
}

func mcpRefused(id json.RawMessage, msg string) []byte {
	if len(id) == 0 || string(id) == "null" {
		return nil
	}
	out, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": -32603, "message": msg},
	})
	return out
}

func problemText(body []byte) string {
	var p struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &p) == nil && p.Detail != "" {
		return p.Detail
	}
	return strings.TrimSpace(string(body))
}

func (b *mcpBridge) forward(ctx context.Context, line []byte) []byte {
	var msg mcpMessage
	_ = json.Unmarshal(line, &msg)
	resp, err := b.post(ctx, line)
	if err != nil {
		return mcpRefused(msg.ID, "the panel cannot be reached: "+err.Error())
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return mcpRefused(msg.ID, "the panel reply was cut: "+err.Error())
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return mcpRefused(msg.ID, fmt.Sprintf("panel answered %d: %s", resp.StatusCode, problemText(body)))
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	var out bytes.Buffer
	if err := json.Compact(&out, body); err != nil {
		return mcpRefused(msg.ID, "the panel reply is not JSON")
	}
	b.remember(out.Bytes())
	return out.Bytes()
}

func (b *mcpBridge) check(ctx context.Context) error {
	resp, err := b.post(ctx, []byte(`{"jsonrpc":"2.0","id":0,"method":"ping"}`))
	if err != nil {
		return fmt.Errorf("the panel is not running: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= http.StatusBadRequest {
		return errors.New(problemText(body))
	}
	return nil
}

func (b *mcpBridge) run(ctx context.Context, in io.Reader, out io.Writer) error {
	if err := b.check(ctx); err != nil {
		return err
	}
	var (
		wg   sync.WaitGroup
		wmu  sync.Mutex
		sem  = make(chan struct{}, mcpParallel)
		read = bufio.NewScanner(in)
	)
	read.Buffer(make([]byte, 0, 64<<10), mcpMaxLine)
	defer wg.Wait()
	for read.Scan() {
		line := bytes.Clone(bytes.TrimSpace(read.Bytes()))
		if len(line) == 0 {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			reply := b.forward(ctx, line)
			if reply == nil {
				return
			}
			wmu.Lock()
			defer wmu.Unlock()
			_, _ = out.Write(append(reply, '\n'))
		}()
	}
	return read.Err()
}

func runMCP(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	destructive := fs.Bool("destructive", false, "allow destructive tools (still two-phase)")
	profile := fs.String("profile", "", "compact (four tools) or full (one tool per operation); default: the panel setting")
	toolsets := fs.String("toolsets", "", "comma-separated domains to serve, for example sites,containers")
	if err := fs.Parse(args); err != nil {
		return err
	}
	query, err := bridgeQuery(*profile, *toolsets)
	if err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	b := &mcpBridge{client: socketClient(server.SocketPath(cfg.Paths.Run)), destructive: *destructive, query: query}
	return b.run(ctx, os.Stdin, os.Stdout)
}

func bridgeQuery(profile, toolsets string) (string, error) {
	q := url.Values{}
	switch profile {
	case "":
	case "compact", "full":
		q.Set("profile", profile)
	default:
		return "", errors.New("--profile must be compact or full")
	}
	if toolsets != "" {
		q.Set("toolsets", toolsets)
	}
	return q.Encode(), nil
}
