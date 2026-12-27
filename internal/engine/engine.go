package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"
)

type Kind string

const (
	Docker Kind = "docker"
)

type Info struct {
	Kind              Kind
	User              string
	Socket            string
	Version           string
	APIVersion        string
	OS                string
	Arch              string
	Containers        int
	ContainersRunning int
	Images            int
	RootDir           string
	ContainerdImages  bool
}

type SwarmMember interface {
	InSwarm(ctx context.Context) (bool, error)
}

type LiveRestorer interface {
	LiveRestore(ctx context.Context) (bool, error)
}

type Runtime interface {
	Kind() Kind
	Name() string
	User() string
	Socket() string
	Info(ctx context.Context) (Info, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	BuildImage(ctx context.Context, tag string, dockerfile []byte, labels map[string]string, out io.Writer) error
	PullImage(ctx context.Context, ref string, out io.Writer) (string, error)
	Container(ctx context.Context, name string) (*ContainerState, error)
	CreateContainer(ctx context.Context, spec ContainerSpec) (string, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string) error
	RenameContainer(ctx context.Context, id, name string) error
	SignalContainer(ctx context.Context, id, signal string) error
	RunOnce(ctx context.Context, spec ContainerSpec) (int, []byte, error)
	Close() error
}

const (
	infoTTL  = time.Minute
	readWait = 6 * time.Second
)

type engineRuntime struct {
	kind   Kind
	user   string
	socket string
	cli    *client.Client

	mu     sync.Mutex
	info   Info
	infoAt time.Time
	once   map[string]bool
}

func Connect(ctx context.Context, socket string) (Runtime, error) {
	pool := &http.Transport{MaxIdleConns: 32, MaxIdleConnsPerHost: 32, IdleConnTimeout: 30 * time.Second}
	cli, err := client.New(client.WithHTTPClient(&http.Client{Transport: pool, CheckRedirect: client.CheckRedirect}), client.WithHost("unix://"+socket), client.WithDialContext(DialSocket(socket)), client.WithScheme("http"), client.WithUserAgent("ingrest"))
	if err != nil {
		return nil, err
	}
	if _, err := cli.Ping(ctx, client.PingOptions{NegotiateAPIVersion: true}); err != nil {
		cli.Close()
		return nil, fmt.Errorf("ping %s: %w", socket, err)
	}
	v, err := cli.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		cli.Close()
		return nil, fmt.Errorf("version %s: %w", socket, err)
	}
	if !isDocker(v) {
		cli.Close()
		return nil, fmt.Errorf("%s is not a Docker socket", socket)
	}
	return &engineRuntime{kind: Docker, user: socketUser(socket), socket: socket, cli: cli}, nil
}

var userSocketRe = regexp.MustCompile(`^/run/user/(\d+)/`)

func UserSocket(uid int) string { return fmt.Sprintf("/run/user/%d/docker.sock", uid) }

func socketUser(socket string) string {
	m := userSocketRe.FindStringSubmatch(socket)
	if m == nil {
		return ""
	}
	if u, err := user.LookupId(m[1]); err == nil {
		return u.Username
	}
	return m[1]
}

func IsSocket(path string) bool {
	if slices.Contains(DefaultSockets, path) {
		return true
	}
	if s := activeSockets.Load(); s != nil && slices.Contains(*s, path) {
		return true
	}
	uid := SocketOwner(path)
	return uid > 0 && path == UserSocket(uid)
}

func SocketOwner(socket string) int {
	m := userSocketRe.FindStringSubmatch(socket)
	if m == nil {
		return 0
	}
	uid, err := strconv.Atoi(m[1])
	if err != nil || uid <= 0 {
		return -1
	}
	return uid
}

func DialSocket(socket string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return dialAs(socket, SocketOwner(socket))
}

func dialAs(socket string, want int) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", socket)
		if err != nil {
			return nil, err
		}
		uid, err := peerUID(conn)
		if err == nil && uid != want && (want != 0 || uid != os.Geteuid()) {
			err = fmt.Errorf("%s is served by uid %d, expected %d", socket, uid, want)
		}
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
}

func peerUID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return -1, errors.New("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if cerr != nil {
		return -1, cerr
	}
	return int(cred.Uid), nil
}

func RuntimeName(kind Kind, user string) string {
	if user == "" {
		return string(kind)
	}
	return string(kind) + "@" + user
}

func UserOf(name string) string {
	_, u, _ := strings.Cut(name, "@")
	return u
}

func isDocker(v client.ServerVersionResult) bool {
	return slices.ContainsFunc(v.Components, func(c system.ComponentVersion) bool { return c.Name == "Engine" })
}

type APIProvider interface {
	API() *client.Client
}

func (r *engineRuntime) API() *client.Client { return r.cli }

func APIOf(rt Runtime) (*client.Client, error) {
	p, ok := rt.(APIProvider)
	if !ok {
		return nil, fmt.Errorf("runtime %s does not expose its API", rt.Name())
	}
	return p.API(), nil
}

func (r *engineRuntime) Kind() Kind     { return r.kind }
func (r *engineRuntime) User() string   { return r.user }
func (r *engineRuntime) Name() string   { return RuntimeName(r.kind, r.user) }
func (r *engineRuntime) Socket() string { return r.socket }
func (r *engineRuntime) Close() error   { return r.cli.Close() }

func (r *engineRuntime) Info(ctx context.Context) (Info, error) {
	r.mu.Lock()
	cached, at := r.info, r.infoAt
	r.mu.Unlock()
	if !at.IsZero() && time.Since(at) < infoTTL {
		return cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	info, err := r.fullInfo(ctx)
	if err != nil {
		return Info{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.info, r.infoAt = info, time.Now()
	return info, nil
}

func (r *engineRuntime) InSwarm(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	sys, err := r.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return false, err
	}
	state := sys.Info.Swarm.LocalNodeState
	return state != "" && state != swarm.LocalNodeStateInactive, nil
}

func (r *engineRuntime) LiveRestore(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, readWait)
	defer cancel()
	sys, err := r.cli.Info(ctx, client.InfoOptions{})
	return sys.Info.LiveRestoreEnabled, err
}

func (r *engineRuntime) fullInfo(ctx context.Context) (Info, error) {
	v, err := r.cli.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return Info{}, err
	}
	sys, err := r.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return Info{}, err
	}
	return Info{
		Kind:              r.kind,
		User:              r.user,
		Socket:            r.socket,
		Version:           v.Version,
		APIVersion:        r.cli.ClientVersion(),
		OS:                v.Os,
		Arch:              v.Arch,
		Containers:        sys.Info.Containers,
		ContainersRunning: sys.Info.ContainersRunning,
		Images:            sys.Info.Images,
		RootDir:           sys.Info.DockerRootDir,
		ContainerdImages:  slices.ContainsFunc(sys.Info.DriverStatus, func(kv [2]string) bool { return kv[0] == "driver-type" && strings.Contains(kv[1], "containerd") }),
	}, nil
}

var (
	ErrNoRuntime      = errors.New("no container runtime available")
	ErrRuntimeMissing = errors.New("runtime is not available")
)

const cleanupWait = time.Minute

func Detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
}

func ForceRemove(ctx context.Context, cli *client.Client, id string, volumes bool) {
	ctx, cancel := Detached(ctx)
	defer cancel()
	_, _ = cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: volumes})
}
