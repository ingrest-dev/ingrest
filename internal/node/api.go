package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/version"
)

type hostItem struct {
	Hostname       string     `json:"hostname"`
	OS             string     `json:"os"`
	Platform       string     `json:"platform"`
	Version        string     `json:"version"`
	Kernel         string     `json:"kernel"`
	Arch           string     `json:"arch"`
	CPUs           int        `json:"cpus"`
	CPUModel       string     `json:"cpu_model,omitempty"`
	MemoryTotal    uint64     `json:"memory_total" doc:"Bytes"`
	SwapTotal      uint64     `json:"swap_total" doc:"Bytes"`
	UptimeSeconds  int64      `json:"uptime_seconds"`
	Virtualization string     `json:"virtualization,omitempty"`
	Addrs          []hostAddr `json:"addrs" doc:"Global unicast addresses of physical and private network interfaces"`
	External       string     `json:"external_address,omitempty" doc:"Public IPv4 address set by hand for a server whose interfaces hold only private ones"`
}

type hostAddr struct {
	Iface string `json:"iface"`
	Addr  string `json:"addr"`
	V6    bool   `json:"v6"`
}

type runtimeItem struct {
	Kind              string `json:"kind,omitempty" doc:"docker; empty when the socket did not answer"`
	Name              string `json:"name,omitempty" doc:"Runtime name used by the containers API: docker or docker@<user>"`
	User              string `json:"user,omitempty" doc:"Account of a rootless runtime"`
	Socket            string `json:"socket"`
	Version           string `json:"version,omitempty"`
	APIVersion        string `json:"api_version,omitempty"`
	OS                string `json:"os,omitempty"`
	Arch              string `json:"arch,omitempty"`
	Containers        int    `json:"containers"`
	ContainersRunning int    `json:"containers_running"`
	Images            int    `json:"images"`
	Error             string `json:"error,omitempty"`
}

type nodeItem struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	CreatedAt   time.Time     `json:"created_at"`
	Host        hostItem      `json:"host"`
	Runtimes    []runtimeItem `json:"runtimes"`
	Version     string        `json:"version,omitempty" doc:"Ingrest version running on the node"`
	Remote      bool          `json:"remote" doc:"Served by an agent; requests go through the controller with X-Ingrest-Node"`
	Address     string        `json:"address,omitempty" doc:"Address the agent last connected from"`
	Fingerprint string        `json:"fingerprint,omitempty" doc:"Pinned SHA-256 of the agent certificate"`
	Online      bool          `json:"online"`
	LastSeen    *time.Time    `json:"last_seen,omitempty"`
	ConnectedAt *time.Time    `json:"connected_at,omitempty" doc:"When the current connection of the agent came up"`
	Error       string        `json:"error,omitempty"`
	APILevel    *int          `json:"api_level,omitempty" doc:"API level the node reported; 0 for releases before levels"`
	Compat      string        `json:"compat,omitempty" enum:"current,behind,unsupported,ahead" doc:"How the node's API compares with this controller: behind works through a compatibility layer, unsupported needs a node update, ahead needs a controller update and the node refuses changes"`
}

type RemoteStatus struct {
	Online      bool
	Version     string
	APILevel    int
	Compat      string
	Error       string
	ConnectedAt time.Time
	Node        []byte
}

type empty struct{}

type idIn struct {
	ID string `path:"id" maxLength:"64"`
}

type nodeOut struct {
	Body nodeItem
}

type nodeRenameIn struct {
	ID   string `path:"id" maxLength:"64"`
	Body struct {
		Name string `json:"name" maxLength:"64" doc:"Display name. Empty on the local node shows its host name again"`
	}
}

type nodesOut struct {
	Body struct {
		Items []nodeItem `json:"items"`
	}
}

type Service struct {
	st      *store.Store
	nodes   map[string]Node
	remotes func(id string) (RemoteStatus, bool)
	renamed func(ctx context.Context)

	external func() string
}

func (s *Service) SetRemotes(f func(id string) (RemoteStatus, bool)) { s.remotes = f }

func (s *Service) SetExternal(f func() string) { s.external = f }

func (s *Service) OnRename(f func(ctx context.Context)) { s.renamed = f }

func (s *Service) LocalItem(ctx context.Context) (any, error) {
	row, err := s.st.Q.GetNode(ctx, LocalID)
	if err != nil {
		return nil, err
	}
	return s.item(ctx, row)
}

func (s *Service) remoteItem(row db.Node) nodeItem {
	it := nodeItem{Runtimes: []runtimeItem{}}
	if s.remotes != nil {
		if st, ok := s.remotes(row.ID); ok {
			if len(st.Node) > 0 {
				_ = json.Unmarshal(st.Node, &it)
			}
			it.Online, it.Error, it.Version, it.APILevel, it.Compat = st.Online, st.Error, st.Version, nil, ""
			if st.Online {
				it.APILevel, it.Compat = &st.APILevel, st.Compat
			}
			if !st.ConnectedAt.IsZero() {
				at := st.ConnectedAt
				it.ConnectedAt = &at
			}
			if it.Runtimes == nil {
				it.Runtimes = []runtimeItem{}
			}
			if it.Host.Addrs == nil {
				it.Host.Addrs = []hostAddr{}
			}
		}
	}
	it.ID, it.Name, it.CreatedAt, it.Remote, it.Address, it.Fingerprint = row.ID, row.Name, row.CreatedAt, true, row.Address, row.Fingerprint
	if row.LastSeen.Valid {
		t := row.LastSeen.Time
		it.LastSeen = &t
	}
	return it
}

func NewService(st *store.Store, nodes ...Node) *Service {
	s := &Service{st: st, nodes: map[string]Node{}}
	for _, n := range nodes {
		s.nodes[n.ID()] = n
	}
	return s
}

func (s *Service) Get(id string) (Node, bool) {
	n, ok := s.nodes[id]
	return n, ok
}

func (s *Service) item(ctx context.Context, row db.Node) (nodeItem, error) {
	if row.ID != store.LocalNode {
		return s.remoteItem(row), nil
	}
	it := nodeItem{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt, Runtimes: []runtimeItem{}, Online: true}
	n, ok := s.nodes[row.ID]
	if !ok {
		return it, nil
	}
	it.Version = version.Version
	h, err := n.Host(ctx)
	if err != nil {
		return it, err
	}
	it.Host = hostItem{
		Hostname: h.Hostname, OS: h.OS, Platform: h.Platform, Version: h.Version, Kernel: h.Kernel, Arch: h.Arch,
		CPUs: h.CPUs, CPUModel: h.CPUModel, MemoryTotal: h.MemoryTotal, SwapTotal: h.SwapTotal, UptimeSeconds: int64(h.Uptime.Seconds()), Virtualization: h.Virtualization,
		Addrs: make([]hostAddr, 0, len(h.Addrs)),
	}
	if s.external != nil {
		it.Host.External = s.external()
	}
	for _, a := range h.Addrs {
		it.Host.Addrs = append(it.Host.Addrs, hostAddr{Iface: a.Iface, Addr: a.Addr.String(), V6: a.Addr.Is6()})
	}
	for _, rs := range n.Runtimes(ctx) {
		i := rs.Info
		it.Runtimes = append(it.Runtimes, runtimeItem{
			Kind: string(i.Kind), Name: engine.RuntimeName(i.Kind, i.User), User: i.User, Socket: i.Socket, Version: i.Version, APIVersion: i.APIVersion, OS: i.OS, Arch: i.Arch,
			Containers: i.Containers, ContainersRunning: i.ContainersRunning, Images: i.Images, Error: rs.Error,
		})
	}
	return it, nil
}

func Register(r *api.Registry, svc *Service) {
	tag := "Nodes"
	api.Register(r, api.Op{
		ID: "listNodes", Method: http.MethodGet, Path: "/nodes", Tag: tag, Scope: "nodes:read", ReadOnly: true,
		Summary: "List nodes with host info and container runtimes",
	}, func(ctx context.Context, _ *empty) (*nodesOut, error) {
		rows, err := svc.st.Q.ListNodes(ctx)
		if err != nil {
			return nil, err
		}
		out := &nodesOut{}
		out.Body.Items = make([]nodeItem, 0, len(rows))
		for _, row := range rows {
			it, err := svc.item(ctx, row)
			if err != nil {
				return nil, err
			}
			out.Body.Items = append(out.Body.Items, it)
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "getNode", Method: http.MethodGet, Path: "/nodes/{id}", Tag: tag, Scope: "nodes:read", ReadOnly: true,
		Summary: "Get a node with host info and container runtimes",
	}, func(ctx context.Context, in *idIn) (*nodeOut, error) {
		row, err := svc.st.Q.GetNode(ctx, in.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, api.NotFound()
		}
		if err != nil {
			return nil, err
		}
		it, err := svc.item(ctx, row)
		if err != nil {
			return nil, err
		}
		return &nodeOut{Body: it}, nil
	})

	api.Register(r, api.Op{
		ID: "renameNode", Method: http.MethodPatch, Path: "/nodes/{id}", Tag: tag, Scope: "nodes:write", Idempotent: true,
		Summary: "Rename a node; the local node's name is the panel name",
	}, func(ctx context.Context, in *nodeRenameIn) (*nodeOut, error) {
		row, err := svc.Rename(ctx, in.ID, in.Body.Name)
		if err != nil {
			return nil, err
		}
		it, err := svc.item(ctx, row)
		if err != nil {
			return nil, err
		}
		return &nodeOut{Body: it}, nil
	})
}

func (s *Service) Rename(ctx context.Context, id, name string) (db.Node, error) {
	row, err := s.st.Q.GetNode(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, api.NotFound()
	}
	if err != nil {
		return row, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		if row.ID != LocalID {
			return row, api.BadRequest("name_required", "a remote node needs a name")
		}
		name = LocalID
	}
	if utf8.RuneCountInString(name) > 64 {
		return row, api.BadRequest("name_too_long", "use up to 64 characters")
	}
	if strings.IndexFunc(name, func(r rune) bool { return !unicode.IsGraphic(r) }) >= 0 {
		return row, api.BadRequest("name_invalid", "use printable characters only")
	}
	if name == LocalID && row.ID != LocalID {
		return row, api.BadRequest("name_reserved", "this name is reserved for the panel itself")
	}
	if name == row.Name {
		return row, nil
	}
	if err := s.st.Q.RenameNode(ctx, db.RenameNodeParams{Name: name, ID: row.ID}); err != nil {
		if store.IsUniqueViolation(err) {
			return row, api.Conflict("name_taken", "another node already has this name")
		}
		return row, err
	}
	row.Name = name
	if row.ID != store.LocalNode && s.renamed != nil {
		s.renamed(ctx)
	}
	return row, nil
}
