package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

var DefaultSockets = []string{"/var/run/docker.sock", "/run/docker.sock"}

const (
	probeTimeout   = 3 * time.Second
	aliveTTL       = 10 * time.Second
	layoutTTL      = 30 * time.Second
	resolveTimeout = 5 * time.Second
	hungLimit      = 3
)

var errHung = errors.New("the runtime accepts connections but does not answer")

type Probe struct {
	Socket string
	Error  string
}

type Discovery struct {
	sockets []string
	extra   func(ctx context.Context) []string
	mu      sync.Mutex
	conns   map[string]Runtime
	alive   map[string]time.Time
	fails   map[string]int
	down    map[string]time.Time
	base    context.Context
	stop    context.CancelFunc

	probeLimit time.Duration

	layoutMu sync.Mutex
	resolve  func(ctx context.Context) Layout
	onChange func()
	layout   Layout
	layoutAt time.Time
}

func NewDiscovery(sockets []string) *Discovery {
	base, stop := context.WithCancel(context.Background())
	return &Discovery{sockets: sockets, conns: map[string]Runtime{}, alive: map[string]time.Time{}, fails: map[string]int{}, down: map[string]time.Time{}, base: base, stop: stop}
}

func (d *Discovery) SetUserSockets(f func(ctx context.Context) []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.extra = f
}

func (d *Discovery) SetResolver(resolve func(ctx context.Context) Layout, onChange func()) {
	d.layoutMu.Lock()
	defer d.layoutMu.Unlock()
	d.resolve, d.onChange = resolve, onChange
	d.layoutAt = time.Time{}
}

func (d *Discovery) Refresh() {
	d.layoutMu.Lock()
	defer d.layoutMu.Unlock()
	d.layoutAt = time.Time{}
}

func (d *Discovery) Layout(ctx context.Context) Layout {
	d.layoutMu.Lock()
	defer d.layoutMu.Unlock()
	if d.resolve == nil {
		return Layout{Source: SourceDefault, Sockets: d.sockets}
	}
	if !d.layoutAt.IsZero() && time.Since(d.layoutAt) < layoutTTL {
		return d.layout
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resolveTimeout)
	defer cancel()
	next := d.resolve(rctx)
	if (next.PID == 0 || next.Unknown) && next.Source == SourceDefault && d.layout.Source == SourceDetected {
		next.Sockets, next.Source = d.layout.Sockets, d.layout.Source
	}
	changed := d.layout.Sockets != nil && !slices.Equal(d.layout.Sockets, next.Sockets)
	restarted := d.layout.PID != 0 && next.PID != 0 && d.layout.PID != next.PID
	d.layout, d.layoutAt = next, time.Now()
	activeSockets.Store(&next.Sockets)
	switch {
	case changed:
		d.forget(next.Sockets)
		if d.onChange != nil {
			go d.onChange()
		}
	case restarted:
		d.forget(nil)
	}
	return next
}

func (d *Discovery) forget(keep []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for s := range d.conns {
		if SocketOwner(s) == 0 && !slices.Contains(keep, s) {
			d.drop(s)
		}
	}
}

func (d *Discovery) Runtimes(ctx context.Context) ([]Runtime, []Probe) {
	return d.probe(ctx, d.Layout(ctx).Sockets)
}

func (d *Discovery) All(ctx context.Context) ([]Runtime, []Probe) {
	d.mu.Lock()
	extra := d.extra
	d.mu.Unlock()
	sockets := d.Layout(ctx).Sockets
	if extra != nil {
		sockets = append(slices.Clone(sockets), extra(ctx)...)
	}
	out, failed := d.probe(ctx, sockets)
	d.forgetUsers(sockets)
	return out, failed
}

func (d *Discovery) forgetUsers(keep []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for s := range d.conns {
		if SocketOwner(s) != 0 && !slices.Contains(keep, s) {
			d.drop(s)
		}
	}
}

func (d *Discovery) ByName(ctx context.Context, name string) (Runtime, error) {
	list, _ := d.All(ctx)
	for _, rt := range list {
		if rt.Name() == name {
			return rt, nil
		}
	}
	return nil, ErrNoRuntime
}

type target struct {
	socket string
	real   string
}

func (d *Discovery) targets(sockets []string) []target {
	seen := map[string]bool{}
	var out []target
	for _, s := range sockets {
		real, err := filepath.EvalSymlinks(s)
		if err != nil {
			d.dropLocked(s)
			continue
		}
		if SocketOwner(real) != SocketOwner(s) {
			d.dropLocked(s)
			continue
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		if fi, err := os.Stat(real); err != nil || fi.Mode()&os.ModeSocket == 0 {
			d.dropLocked(s)
			continue
		}
		out = append(out, target{s, real})
	}
	return out
}

func (d *Discovery) probe(ctx context.Context, sockets []string) ([]Runtime, []Probe) {
	list := d.targets(sockets)
	found := make([]Runtime, len(list))
	probes := make([]*Probe, len(list))
	var wg sync.WaitGroup
	for i, t := range list {
		wg.Go(func() { found[i], probes[i] = d.check(ctx, t) })
	}
	wg.Wait()
	var out []Runtime
	var failed []Probe
	for i := range list {
		if found[i] != nil {
			out = append(out, found[i])
		}
		if probes[i] != nil {
			failed = append(failed, *probes[i])
		}
	}
	return out, failed
}

func (d *Discovery) check(ctx context.Context, t target) (Runtime, *Probe) {
	d.mu.Lock()
	rt, ok := d.conns[t.socket]
	fresh := ok && time.Since(d.alive[t.socket]) < aliveTTL
	d.mu.Unlock()
	if fresh {
		return rt, nil
	}
	if ok {
		if d.keep(ctx, rt, t) {
			return rt, nil
		}
		slog.Info("container runtime stopped", "runtime", rt.Name(), "socket", t.socket)
		d.dropLocked(t.socket)
	}
	if d.isDown(t.socket) {
		return nil, &Probe{Socket: t.socket, Error: errHung.Error()}
	}
	switch ping(ctx, t.real, d.timeout()) {
	case pingClosed:
		return nil, nil
	case pingHung:
		d.markDown(t)
		return nil, &Probe{Socket: t.socket, Error: errHung.Error()}
	}
	pctx, cancel := context.WithTimeout(ctx, d.timeout())
	defer cancel()
	next, err := Connect(pctx, t.socket)
	if err != nil {
		return nil, &Probe{Socket: t.socket, Error: err.Error()}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur, ok := d.conns[t.socket]; ok {
		_ = next.Close()
		return cur, nil
	}
	slog.Info("container runtime found", "runtime", next.Name(), "socket", t.socket)
	d.conns[t.socket] = next
	d.alive[t.socket] = time.Now()
	delete(d.fails, t.socket)
	delete(d.down, t.socket)
	return next, nil
}

func (d *Discovery) keep(ctx context.Context, rt Runtime, t target) bool {
	if rt.User() != socketUser(t.socket) {
		return false
	}
	state := ping(ctx, t.real, d.timeout())
	d.mu.Lock()
	defer d.mu.Unlock()
	switch state {
	case pingClosed:
		return false
	case pingHung:
		d.fails[t.socket]++
		if d.fails[t.socket] < hungLimit {
			return true
		}
		delete(d.fails, t.socket)
		d.markDownLocked(t)
		return false
	case pingOK:
		d.alive[t.socket] = time.Now()
		delete(d.fails, t.socket)
	}
	return true
}

func (d *Discovery) isDown(socket string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Before(d.down[socket])
}

func (d *Discovery) markDown(t target) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.markDownLocked(t)
}

func (d *Discovery) markDownLocked(t target) {
	if time.Now().Before(d.down[t.socket]) {
		return
	}
	until := time.Now().Add(aliveTTL)
	d.down[t.socket] = until
	go d.awaitAnswer(t, until)
}

func (d *Discovery) awaitAnswer(t target, until time.Time) {
	if ping(d.base, t.real, time.Until(until)) == pingHung {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down[t.socket].Equal(until) {
		delete(d.down, t.socket)
	}
}

func (d *Discovery) timeout() time.Duration {
	if d.probeLimit > 0 {
		return d.probeLimit
	}
	return probeTimeout
}

type pingState int

const (
	pingOK pingState = iota
	pingClosed
	pingHung
	pingUnknown
)

func ping(ctx context.Context, socket string, limit time.Duration) pingState {
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: time.Second}
		return d.DialContext(ctx, "unix", socket)
	}}}
	defer c.CloseIdleConnections()
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, "http://engine/_ping", nil)
	if err != nil {
		return pingUnknown
	}
	res, err := c.Do(req)
	if err != nil {
		var ne net.Error
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			return pingClosed
		case ctx.Err() != nil:
			return pingUnknown
		case errors.As(err, &ne) && ne.Timeout():
			return pingHung
		}
		return pingUnknown
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return pingOK
}

func (d *Discovery) Runtime(ctx context.Context, kind Kind) (Runtime, error) {
	list, _ := d.Runtimes(ctx)
	for _, rt := range list {
		if kind == "" || rt.Kind() == kind {
			return rt, nil
		}
	}
	return nil, ErrNoRuntime
}

type Lister interface {
	Runtimes(ctx context.Context) ([]Runtime, []Probe)
}

func Pick(ctx context.Context, src Lister, kind string) (Runtime, error) {
	list, _ := src.Runtimes(ctx)
	for _, rt := range list {
		if kind == "" || string(rt.Kind()) == kind {
			return rt, nil
		}
	}
	if kind == "" {
		return nil, ErrNoRuntime
	}
	return nil, fmt.Errorf("%w: %s", ErrRuntimeMissing, kind)
}

func Kinds(ctx context.Context, src Lister) []string {
	if list, _ := src.Runtimes(ctx); len(list) > 0 {
		return []string{string(Docker)}
	}
	return []string{}
}

func (d *Discovery) dropLocked(socket string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.drop(socket)
}

func (d *Discovery) drop(socket string) {
	if rt, ok := d.conns[socket]; ok {
		rt.Close()
		delete(d.conns, socket)
		delete(d.alive, socket)
		delete(d.fails, socket)
	}
}

func (d *Discovery) Close() {
	d.stop()
	d.mu.Lock()
	defer d.mu.Unlock()
	for s := range d.conns {
		d.drop(s)
	}
}
