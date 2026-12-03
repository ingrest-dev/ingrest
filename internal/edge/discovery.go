package edge

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

const (
	discoveryResync   = time.Minute
	discoveryDebounce = 300 * time.Millisecond
)

var discoveryLabelRe = regexp.MustCompile(`^ingrest\.(http|stream)\.upstreams\.([A-Za-z0-9_-]{1,80})\.port$`)

type Discovered struct {
	HTTP   map[string][]string `json:"http"`
	Stream map[string][]string `json:"stream"`
}

func (p Paths) DiscoveryFile() string { return filepath.Join(p.Run, "discovery.json") }

func IsDiscoveryLabel(label string) bool {
	return strings.HasPrefix(label, "ingrest.http.upstreams.") || strings.HasPrefix(label, "ingrest.stream.upstreams.")
}

func DiscoveryLabel(stream bool, upstream string) string {
	if stream {
		return "ingrest.stream.upstreams." + upstream + ".port"
	}
	return "ingrest.http.upstreams." + upstream + ".port"
}

func ContainerAddr(ct engine.ContainerInfo) string {
	if ct.HostNet {
		return "127.0.0.1"
	}
	for _, n := range ct.Networks {
		if n.IP != "" {
			return n.IP
		}
	}
	return ""
}

func ValidPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n < 65536 && strconv.Itoa(n) == s
}

func Discover(list []engine.ContainerInfo, imageLabels func(id string) map[string]string) Discovered {
	out := Discovered{HTTP: map[string][]string{}, Stream: map[string][]string{}}
	for _, ct := range list {
		if !ct.Running || ct.HostNet {
			continue
		}
		ip := ContainerAddr(ct)
		if ip == "" {
			continue
		}
		var inherited map[string]string
		for label, port := range ct.Labels {
			m := discoveryLabelRe.FindStringSubmatch(label)
			if m == nil || !ValidPort(port) {
				continue
			}
			if inherited == nil {
				if inherited = imageLabels(ct.ImageID); inherited == nil {
					break
				}
			}
			if _, ok := inherited[label]; ok {
				continue
			}
			dst := out.HTTP
			if m[1] == "stream" {
				dst = out.Stream
			}
			dst[m[2]] = append(dst[m[2]], net.JoinHostPort(ip, port))
		}
	}
	for _, m := range []map[string][]string{out.HTTP, out.Stream} {
		for k := range m {
			slices.Sort(m[k])
			m[k] = slices.Compact(m[k])
		}
	}
	return out
}

func writeDiscovery(path string, d Discovered) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return writeIfChanged(path, string(data))
}

func WatchDiscovery(ctx context.Context, socket func(context.Context) (string, error), out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	wait := 2 * time.Second
	for ctx.Err() == nil {
		started := time.Now()
		if err := watchOnce(ctx, socket, out); err != nil && ctx.Err() == nil {
			slog.Warn("container discovery", "err", err)
		}
		if time.Since(started) > discoveryResync {
			wait = 2 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
	return nil
}

func watchOnce(ctx context.Context, socket func(context.Context) (string, error), out string) error {
	path, err := socket(ctx)
	if err != nil {
		return err
	}
	rt, err := engine.Connect(ctx, path)
	if err != nil {
		return err
	}
	defer rt.Close()
	p, ok := rt.(engine.APIProvider)
	lister, ok2 := rt.(engine.ContainerLister)
	if !ok || !ok2 {
		return errors.ErrUnsupported
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	res := p.API().Events(ctx, client.EventsListOptions{Filters: client.Filters{}.Add("type", "container", "network")})
	images := map[string]map[string]string{}
	imageLabels := func(id string) map[string]string {
		if labels, ok := images[id]; ok {
			return labels
		}
		ins, err := p.API().ImageInspect(ctx, id)
		if err != nil {
			return nil
		}
		labels := map[string]string{}
		if ins.Config != nil && ins.Config.Labels != nil {
			labels = ins.Config.Labels
		}
		images[id] = labels
		return labels
	}
	sync := func() error {
		list, err := lister.Containers(ctx)
		if err != nil {
			return err
		}
		return writeDiscovery(out, Discover(list, imageLabels))
	}
	if err := sync(); err != nil {
		return err
	}
	resync := time.NewTicker(discoveryResync)
	defer resync.Stop()
	var debounce <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-res.Err:
			return err
		case m := <-res.Messages:
			action, _, _ := strings.Cut(string(m.Action), ":")
			switch action {
			case "start", "restart", "die", "stop", "kill", "destroy", "pause", "unpause", "connect", "disconnect", "rename":
				if debounce == nil {
					debounce = time.After(discoveryDebounce)
				}
			}
		case <-debounce:
			debounce = nil
			if err := sync(); err != nil {
				return err
			}
		case <-resync.C:
			if err := sync(); err != nil {
				return err
			}
		}
	}
}
