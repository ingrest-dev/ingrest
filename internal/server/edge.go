package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func (s *Server) SetEdgeSocket(path string, gid int) { s.edge, s.edgeGID = path, gid }

func (s *Server) SetPublicEdgeSocket(path string) { s.pubEdge = path }

func (s *Server) SetAllow(set *httpx.PrefixSet) { s.allow.Store(set) }

func (s *Server) Restricted() bool { return s.allow.Load() != nil }

func edgeClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, err := netip.ParseAddr(r.Header.Get("X-Real-IP"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.RemoteAddr = netip.AddrPortFrom(ip.Unmap(), 0).String()
		r.Header.Del("X-Real-IP")
		r.Header.Del("X-Forwarded-For")
		next.ServeHTTP(w, r.WithContext(httpx.WithSoftDeny(r.Context())))
	})
}

type edgeKey struct{}

func viaEdge(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(WithEdge(r.Context())))
	})
}

func WithEdge(ctx context.Context) context.Context {
	return context.WithValue(ctx, edgeKey{}, true)
}

func ViaEdge(ctx context.Context) bool {
	on, _ := ctx.Value(edgeKey{}).(bool)
	return on
}

func (s *Server) serveEdge(ctx context.Context, sock string, h http.Handler) (func(), error) {
	if parent := filepath.Dir(filepath.Dir(sock)); !exists(parent) {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return nil, err
		}
		if err := os.Chmod(parent, 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o750); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(sock), 0o750); err != nil {
		return nil, err
	}
	if err := os.Lchown(filepath.Dir(sock), 0, s.edgeGID); err != nil && os.Geteuid() == 0 {
		return nil, err
	}
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chown(sock, 0, s.edgeGID); err != nil && os.Geteuid() == 0 {
		ln.Close()
		return nil, err
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	srv := httpServer(ctx, edgeClient(h))
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("panel edge socket", "socket", sock, "err", err)
		}
	}()
	return func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}, nil
}

func exists(path string) bool {
	_, err := os.Stat(path) //nolint:gosec
	return err == nil
}
