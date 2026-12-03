package resolver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type Status struct {
	Running     bool             `json:"running"`
	Build       string           `json:"build"`
	Passthrough bool             `json:"passthrough"`
	Since       time.Time        `json:"since"`
	Listen      []string         `json:"listen"`
	Upstreams   []UpstreamStatus `json:"upstreams"`
	CacheSize   int              `json:"cache_size"`
	Totals      ResolverTotals   `json:"totals"`
}

var Build = sync.OnceValue(func() string { return FileBuild("/proc/self/exe") })

func FileBuild(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(fi.Size(), 10) + "-" + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}

func (s *Server) Status() Status {
	out := Status{Running: true, Build: Build(), Since: s.started, Upstreams: []UpstreamStatus{}, Listen: []string{}}
	if st := s.st.Load(); st != nil {
		out.Passthrough = st.cfg.Passthrough
		out.Listen = st.cfg.Listen
		out.Upstreams = st.fwd.status()
		if st.cache != nil {
			out.CacheSize = st.cache.len()
		}
	}
	out.Totals = s.rec.snapshot()
	return out
}

func (s *Server) control(path, cfgPath string) (*http.Server, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(s.Status())
	})
	mux.HandleFunc("POST /drain", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(s.rec.drain(s.now()))
	})
	mux.HandleFunc("POST /drain/{seq}/ack", func(w http.ResponseWriter, r *http.Request) {
		seq, err := strconv.ParseUint(r.PathValue("seq"), 10, 64)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.rec.ack(seq)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /raw", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(s.rec.rawLog())
	})
	mux.HandleFunc("POST /clear", func(w http.ResponseWriter, _ *http.Request) {
		s.rec.clear(s.now())
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /sets/restore", func(w http.ResponseWriter, r *http.Request) {
		if err := s.restoreSets(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, _ *http.Request) {
		c, err := LoadConfig(cfgPath)
		if err == nil {
			err = s.Apply(c)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return srv, nil
}

func addRoute(ctx context.Context, subnet string) error {
	return exec.CommandContext(ctx, "ip", "route", "replace", "local", subnet, "dev", "lo").Run()
}

func Serve(ctx context.Context, cfgPath, ctlPath string) error {
	c, err := LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := addRoute(ctx, c.Subnet); err != nil {
		return errors.New("add local route for " + c.Subnet + ": " + err.Error())
	}
	s := New()
	defer s.Close()
	if err := s.Apply(c.dropBadUpstreams()); err != nil {
		return err
	}
	srv, err := s.control(ctlPath, cfgPath)
	if err != nil {
		return err
	}
	defer func() { _ = srv.Close() }()
	<-ctx.Done()
	return nil
}

type Client struct {
	c http.Client
}

func NewClient(socket string) *Client {
	return &Client{c: http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}}
}

func (c *Client) call(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://ingrest-dns"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		var b [512]byte
		n, _ := resp.Body.Read(b[:])
		return errors.New(string(b[:n]))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) Status(ctx context.Context) (*Status, error) {
	var s Status
	return &s, c.call(ctx, http.MethodGet, "/status", &s)
}

func (c *Client) Drain(ctx context.Context) (*Drain, error) {
	var d Drain
	return &d, c.call(ctx, http.MethodPost, "/drain", &d)
}

func (c *Client) Ack(ctx context.Context, seq uint64) error {
	return c.call(ctx, http.MethodPost, "/drain/"+strconv.FormatUint(seq, 10)+"/ack", nil)
}

func (c *Client) Raw(ctx context.Context) ([]RawQuery, error) {
	var out []RawQuery
	err := c.call(ctx, http.MethodGet, "/raw", &out)
	return out, err
}

func (c *Client) Clear(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/clear", nil)
}

func (c *Client) RestoreSets(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/sets/restore", nil)
}

func (c *Client) Reload(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/reload", nil)
}
