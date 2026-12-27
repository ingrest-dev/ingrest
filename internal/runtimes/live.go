package runtimes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var (
	startWait  = time.Minute
	answerWait = 5 * time.Second
	liveWait   = 30 * time.Second
	livePoll   = 500 * time.Millisecond
)

var errLiveStuck = invalid("settings.live_restore", "a reload does not turn live restore off in the running Docker, and containers would stay down after a restart; restart Docker with live restore on, then turn it off")

func liveFlag(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		name, _, _ := strings.Cut(a, "=")
		return name == "--live-restore"
	})
}

func flagStays(running, unit []string) bool {
	hidden := unit == nil || slices.ContainsFunc(unit, func(a string) bool { return strings.Contains(a, "$") })
	return liveFlag(unit) || liveFlag(running) && hidden
}

func (s *Service) liveRestore(ctx context.Context) (on, up bool, err error) {
	if props, err := s.dockerUnit(ctx); err == nil && props["ActiveState"] != "active" && props["ActiveState"] != "reloading" {
		return false, false, nil
	}
	on, err = answered(ctx, s.d.LiveRestore)
	return on, true, err
}

func answered(ctx context.Context, ask func(context.Context) (bool, error)) (bool, error) {
	deadline := time.Now().Add(answerWait)
	for {
		on, err := ask(ctx)
		if err == nil || time.Now().After(deadline) {
			return on, err
		}
		select {
		case <-ctx.Done():
			return on, err
		case <-time.After(livePoll):
		}
	}
}

func (s *Service) survivors(raw []byte) bool {
	var conf struct {
		ExecRoot string `json:"exec-root"`
	}
	_ = json.Unmarshal(raw, &conf)
	for _, state := range []string{"/run/containerd", filepath.Join(cmpOr(conf.ExecRoot, "/run/docker"), "containerd/daemon")} {
		tasks := s.path(filepath.Join(state, "io.containerd.runtime.v2.task"))
		files, _ := filepath.Glob(filepath.Join(tasks, "*", "*", "init.pid"))
		for _, f := range files {
			pid, err := os.ReadFile(f)
			if err == nil && len(pid) > 0 && !strings.HasPrefix(f, filepath.Join(tasks, "k8s.io")+"/") && s.exists("/proc/"+string(pid)) {
				return true
			}
		}
	}
	return false
}

func (s *Service) waitStarted(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	for {
		if props, err := s.dockerUnit(ctx); err != nil || props["ActiveState"] != "activating" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(livePoll):
		}
	}
}

func (s *Service) settleLive(ctx context.Context, w io.Writer) error {
	s.apply.Lock()
	defer s.apply.Unlock()
	return s.dropLive(ctx, w)
}

func (s *Service) dropLive(ctx context.Context, w io.Writer) error {
	doc, old, err := s.readDaemon(ctx)
	if err != nil || daemonSettings(doc).LiveRestore {
		return nil //nolint:nilerr
	}
	running, unit := s.d.DaemonArgs(ctx)
	if flagStays(running, unit) {
		logHiddenFlag(w, running, unit)
		return nil
	}
	on, _, err := s.liveRestore(ctx)
	if err != nil {
		logLiveUnknown(w, err)
		return nil
	}
	if !on {
		return nil
	}
	if liveFlag(running) {
		return errLiveStuck
	}
	file := s.DaemonFile(ctx)
	c := &daemonChange{file: file, access: accessOf(s.path(file)), old: old}
	if _, set := doc["live-restore"]; !set {
		doc["live-restore"] = json.RawMessage("false")
		if err := c.render(doc); err != nil {
			return err
		}
		c.write = true
		if err := s.writeDaemon(c); err != nil {
			return err
		}
	}
	_, err = s.turnLiveOff(ctx, w, c)
	return err
}

func logHiddenFlag(w io.Writer, running, unit []string) {
	if liveFlag(running) && !liveFlag(unit) {
		_, _ = fmt.Fprintln(w, "live restore comes from a dockerd flag that is not spelled out in docker.service; if it was removed, containers may stay down after Docker stops")
	}
}

func liveIn(raw []byte) bool {
	var doc map[string]json.RawMessage
	return json.Unmarshal(raw, &doc) == nil && daemonSettings(doc).LiveRestore
}

func withLive(raw []byte) ([]byte, error) {
	doc := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
	}
	if doc == nil {
		doc = map[string]json.RawMessage{}
	}
	setKey(doc, "live-restore", true, false)
	c := &daemonChange{}
	err := c.render(doc)
	return c.next, err
}

func logLiveUnknown(w io.Writer, err error) {
	_, _ = fmt.Fprintf(w, "Docker does not tell if live restore is on: %v\n", err)
}

func (s *Service) turnLiveOff(ctx context.Context, w io.Writer, c *daemonChange) (restored bool, err error) {
	_, _ = fmt.Fprintln(w, "turning live restore off in the running Docker, so that containers start again after a restart")
	if err = s.reloadLiveOff(ctx, w); err == nil {
		return false, nil
	}
	if !c.write {
		return true, err
	}
	rerr := s.rollBack(c)
	switch {
	case errors.Is(rerr, errEdited):
		return false, fmt.Errorf("%w; daemon.json was edited meanwhile and is kept", err)
	case rerr != nil:
		return false, fmt.Errorf("%w; the previous daemon.json was not restored: %w", err, rerr)
	}
	if rerr := s.d.Host.Run(context.WithoutCancel(ctx), w, "systemctl", "reload", "docker"); rerr != nil {
		_, _ = fmt.Fprintf(w, "Docker did not reload the previous daemon.json: %v\n", rerr)
	}
	return true, fmt.Errorf("%w; the previous daemon.json is restored", err)
}

func (s *Service) reloadLiveOff(ctx context.Context, w io.Writer) error {
	ctx, cancel := context.WithTimeoutCause(ctx, liveWait, errLiveStuck)
	defer cancel()
	if err := s.d.Host.Run(ctx, w, "systemctl", "reload", "docker"); err != nil {
		return err
	}
	for {
		if on, err := s.d.LiveRestore(ctx); err == nil && !on {
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(livePoll):
		}
	}
}
