package containers

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const (
	LabelSystem     = "dev.ingrest.system"
	LabelRole       = "dev.ingrest.role"
	LabelProject    = "com.docker.compose.project"
	LabelService    = "com.docker.compose.service"
	labelOneoff     = "com.docker.compose.oneoff"
	labelConfigHash = "com.docker.compose.config-hash"
	composePrefix   = "com.docker.compose."
	LabelWorkdir    = "com.docker.compose.project.working_dir"
	LabelApp        = "dev.ingrest.app"

	TopicEvents = "containers"
	TopicStats  = "container-stats"
	TopicLogs   = "container-logs"

	loopWindow = 10 * time.Minute
	loopDies   = 3
)

var (
	ErrNotFound = errors.New("container not found")
	ErrLogsCut  = errors.New("container logs were cut at the read limit")
	ErrNoRootFS = errors.New("the container has no root filesystem on the host")
	ErrSystem   = errors.New("system container")
	ErrNoExec   = errors.New("privileged system container")
	ErrInvalid  = errors.New("invalid request")
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrInvalid, field, format, args...)
}

type ContainerPortItem struct {
	Private  int    `json:"private"`
	Public   int    `json:"public,omitempty"`
	IP       string `json:"ip,omitempty"`
	Protocol string `json:"protocol" enum:"tcp,udp,sctp"`
}

type ContainerNetworkItem struct {
	Name    string   `json:"name"`
	IP      string   `json:"ip,omitempty"`
	IPv6    string   `json:"ipv6,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
}

type ContainerSiteRef struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Domain string `json:"domain,omitempty"`
	Via    string `json:"via" enum:"discovery,port" doc:"discovery: Docker labels; port: upstream server on a published port"`
}

type ContainerSummary struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Runtime       string                 `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
	Image         string                 `json:"image"`
	ImageID       string                 `json:"image_id"`
	State         string                 `json:"state" enum:"created,running,paused,restarting,removing,exited,dead"`
	Health        string                 `json:"health,omitempty" enum:"starting,healthy,unhealthy"`
	FailingStreak int                    `json:"failing_streak,omitempty"`
	ExitCode      int                    `json:"exit_code"`
	OOMKilled     bool                   `json:"oom_killed,omitempty"`
	CreatedAt     time.Time              `json:"created_at"`
	StartedAt     *time.Time             `json:"started_at,omitempty"`
	FinishedAt    *time.Time             `json:"finished_at,omitempty"`
	RestartCount  int                    `json:"restart_count" doc:"Restarts by the runtime since the container was created"`
	RecentDies    int                    `json:"recent_dies" doc:"Exits seen in the last 10 minutes"`
	RestartLoop   bool                   `json:"restart_loop"`
	System        bool                   `json:"system" doc:"Managed by the panel; only restart and exec are allowed"`
	Role          string                 `json:"role,omitempty"`
	Stack         string                 `json:"stack,omitempty" doc:"Compose project"`
	Service       string                 `json:"service,omitempty" doc:"Compose service"`
	HostNetwork   bool                   `json:"host_network"`
	NetworkMode   string                 `json:"network_mode,omitempty"`
	Ports         []ContainerPortItem    `json:"ports"`
	Networks      []ContainerNetworkItem `json:"networks"`
	MemoryLimit   int64                  `json:"memory_limit,omitempty" doc:"Bytes; 0 means no limit"`
	CPULimit      float64                `json:"cpu_limit,omitempty" doc:"CPUs; 0 means no limit"`
	RestartPolicy string                 `json:"restart_policy,omitempty"`
	Sites         []ContainerSiteRef     `json:"sites"`
}

type ContainerMount struct {
	Type        string `json:"type"`
	Name        string `json:"name,omitempty"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination"`
	ReadWrite   bool   `json:"rw"`
}

type ContainerDetail struct {
	ContainerSummary
	Command    []string          `json:"command"`
	Entrypoint []string          `json:"entrypoint"`
	WorkingDir string            `json:"working_dir,omitempty"`
	User       string            `json:"user,omitempty"`
	EnvKeys    []string          `json:"env_keys" doc:"Variable names; values need GET /containers/{id}/env"`
	Labels     map[string]string `json:"labels"`
	Mounts     []ContainerMount  `json:"mounts"`
	PidsLimit  int64             `json:"pids_limit,omitempty"`
	Tty        bool              `json:"tty"`
	Error      string            `json:"error,omitempty" doc:"Last runtime error"`
}

type ContainerStatsItem struct {
	ID          string  `json:"id"`
	CPU         float64 `json:"cpu" doc:"Percent of one CPU"`
	Memory      int64   `json:"memory" doc:"Bytes without page cache"`
	MemoryLimit int64   `json:"memory_limit" doc:"Bytes; the host memory when the container has no limit"`
	NetRx       uint64  `json:"net_rx"`
	NetTx       uint64  `json:"net_tx"`
	BlockRead   uint64  `json:"block_read"`
	BlockWrite  uint64  `json:"block_write"`
	Pids        uint64  `json:"pids"`
}

type ContainerLogLine struct {
	Time   time.Time `json:"t"`
	Stream string    `json:"s" enum:"stdout,stderr"`
	Text   string    `json:"m"`
}

type ContainerEvent struct {
	Type     string    `json:"type" enum:"container,image,network,volume"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Runtime  string    `json:"runtime"`
	Action   string    `json:"action"`
	At       time.Time `json:"at"`
	Image    string    `json:"image,omitempty"`
	ExitCode *int      `json:"exit_code,omitempty"`
}

const appProjectPrefix = "ingrest-app-"

type StackRef struct {
	Runtime string
	Project string
	Dir     string
}

func stackRef(kind string, labels map[string]string) StackRef {
	return StackRef{Runtime: kind, Project: labels[LabelProject], Dir: labels[LabelWorkdir]}
}

func stackOf(project string) string {
	if strings.HasPrefix(project, appProjectPrefix) {
		return ""
	}
	return project
}

type imageInspector interface {
	ImageInspect(ctx context.Context, image string, opts ...client.ImageInspectOption) (client.ImageInspectResult, error)
}

type labelCache struct {
	cli  imageInspector
	mu   sync.Mutex
	seen map[string]map[string]string
}

func newLabelCache(cli imageInspector) *labelCache {
	return &labelCache{cli: cli, seen: map[string]map[string]string{}}
}

func (c *labelCache) image(ctx context.Context, image string) map[string]string {
	c.mu.Lock()
	img, ok := c.seen[image]
	c.mu.Unlock()
	if ok {
		return img
	}
	img = imageLabels(ctx, c.cli, image)
	c.mu.Lock()
	c.seen[image] = img
	c.mu.Unlock()
	return img
}

func (c *labelCache) own(ctx context.Context, image string, labels map[string]string) (map[string]string, bool) {
	for k := range labels {
		if steering(k) {
			return stripLabels(labels, c.image(ctx, image))
		}
	}
	return labels, false
}

func steering(k string) bool {
	return strings.HasPrefix(k, "dev.ingrest.") || strings.HasPrefix(k, composePrefix)
}

func (c *labelCache) drop(ctx context.Context, ins *container.InspectResponse) {
	if ins.Config == nil {
		return
	}
	if labels, ok := c.own(ctx, ins.Image, ins.Config.Labels); ok {
		cfg := *ins.Config
		cfg.Labels = labels
		ins.Config = &cfg
	}
}

func dropImageLabels(ctx context.Context, cli imageInspector, ins *container.InspectResponse) {
	newLabelCache(cli).drop(ctx, ins)
}

func dropListImageLabels(ctx context.Context, cli imageInspector, items []container.Summary) {
	c := newLabelCache(cli)
	for i, it := range items {
		if labels, ok := c.own(ctx, it.ImageID, it.Labels); ok {
			items[i].Labels = labels
		}
	}
}

func imageLabels(ctx context.Context, cli imageInspector, image string) map[string]string {
	im, err := cli.ImageInspect(ctx, image)
	if err != nil || im.Config == nil {
		return nil
	}
	return im.Config.Labels
}

func stripLabels(labels, image map[string]string) (map[string]string, bool) {
	var out map[string]string
	hash := labels[labelConfigHash]
	composed := hash != "" && hash != image[labelConfigHash]
	for k := range labels {
		if !steering(k) || composed && strings.HasPrefix(k, composePrefix) {
			continue
		}
		if v, ok := image[k]; ok && v == labels[k] {
			if out == nil {
				out = maps.Clone(labels)
			}
			delete(out, k)
		}
	}
	return out, out != nil
}

func systemContainer(ins container.InspectResponse) bool {
	return ins.Config != nil && ins.Config.Labels[LabelSystem] == "true"
}

func privilegedSystem(ins container.InspectResponse) bool {
	return systemContainer(ins) && ins.HostConfig != nil && ins.HostConfig.Privileged
}
