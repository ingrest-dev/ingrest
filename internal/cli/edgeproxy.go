package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/maint"
)

func init() {
	register("edge-proxy", "write the container addresses the web server uses for upstream discovery (run by "+edge.ProxyUnit+")", runEdgeProxy)
}

func runEdgeProxy(ctx context.Context, fs *flag.FlagSet, args []string) error {
	upstream := fs.String("upstream", "", "Docker API socket")
	out := fs.String("out", "", "discovery file the web server reads")
	sockets := fs.String("sockets", "", "directory of upstream unix sockets the workers must reach")
	gid := fs.Int("socket-gid", -1, "group of the web server workers")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || *upstream == "" {
		return errors.New("usage: ingrest edge-proxy --upstream SOCKET --out FILE")
	}
	if *sockets != "" && *gid >= 0 {
		go func() {
			if err := edge.WatchSockets(ctx, *sockets, *gid); err != nil {
				slog.Error("upstream sockets", "err", err)
			}
		}()
	}
	socket := func(context.Context) (string, error) { return *upstream, nil }
	return edge.WatchDiscovery(ctx, socket, *out)
}

func init() {
	register("edge-rotate", "rotate the web server logs when the panel is not installed (run by "+edgeRotateService+")", runEdgeRotate)
}

func runEdgeRotate(ctx context.Context, fs *flag.FlagSet, args []string) error {
	dir := fs.String("dir", "", "web server log directory")
	socket := fs.String("runtime", "", "Docker API socket")
	container := fs.String("container", edge.ContainerName, "web server container")
	maxMB := fs.Int("max-mb", 100, "rotate a log when it grows past this size")
	keep := fs.Int("keep", 365, "at most this many rotated files per log")
	keepMB := fs.Int("keep-mb", 700, "total size of the rotated files of one log in MB; 0 limits only the count")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *socket == "" {
		return errors.New("usage: ingrest edge-rotate --dir DIR --runtime SOCKET")
	}
	state := filepath.Join(*dir, edgeRotateState)
	today := time.Now().Format(time.DateOnly)
	last, _ := os.ReadFile(state)
	daily := strings.TrimSpace(string(last)) != today
	var due []string
	for _, name := range maint.LogNames(*dir) {
		fi, err := os.Stat(filepath.Join(*dir, name))
		if err == nil && fi.Size() > 0 && (daily || fi.Size() >= int64(*maxMB)<<20) {
			due = append(due, name)
		}
	}
	if daily {
		if err := os.WriteFile(state, []byte(today), 0o600); err != nil {
			return err
		}
	}
	if len(due) == 0 {
		return nil
	}
	reopen := func(ctx context.Context) error {
		rt, err := engine.Connect(ctx, *socket)
		if err != nil {
			return err
		}
		defer rt.Close()
		return rt.SignalContainer(ctx, *container, "USR1")
	}
	done, err := maint.RotateLogs(ctx, *dir, due, maint.WebLogSettings{MaxSizeMB: *maxMB, Keep: *keep, KeepMB: *keepMB, Compress: true}, reopen)
	for _, name := range done {
		fmt.Println("rotated " + name)
	}
	return err
}
