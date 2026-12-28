package guard

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cilium/tetragon/api/v1/tetragon"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	flushEvery = 10 * time.Second
	pruneEvery = time.Hour
	retryMin   = time.Second
	retryMax   = 30 * time.Second
)

func eventsRequest(set RuntimeSettings) *tetragon.GetEventsRequest {
	exec := []tetragon.EventType{tetragon.EventType_PROCESS_EXEC}
	allow := []*tetragon.Filter{
		{EventSet: exec, ParentBinaryRegex: []string{"(^|/)" + webServerNames + "$"}},
		{EventSet: []tetragon.EventType{tetragon.EventType_PROCESS_KPROBE}, PolicyNames: []string{"ingrest-files", "ingrest-connect", kernelPolicy, customPolicy}},
	}
	if set.on(RuleAppShell) {
		allow = append(allow, &tetragon.Filter{EventSet: exec, BinaryRegex: []string{"(^|/)" + appShellNames + "$"}, ContainerId: []string{".+"}, InInitTree: wrapperspb.Bool(true)})
	}
	if set.on(RuleHostShell) {
		allow = append(allow, &tetragon.Filter{EventSet: exec, BinaryRegex: []string{"(^|/)" + hostShellNames + "$"}})
	}
	binaries, parents := execFilters(set.Custom)
	if len(binaries) > 0 {
		allow = append(allow, &tetragon.Filter{EventSet: exec, BinaryRegex: binaries})
	}
	if len(parents) > 0 {
		allow = append(allow, &tetragon.Filter{EventSet: exec, ParentBinaryRegex: parents})
	}
	return &tetragon.GetEventsRequest{AllowList: allow}
}

func procOf(p *tetragon.Process) proc {
	if p == nil {
		return proc{}
	}
	out := proc{Binary: p.GetBinary(), Args: p.GetArguments(), Container: p.GetDocker(), Outside: p.GetInInitTree() != nil && !p.GetInInitTree().GetValue()}
	if c := p.GetProcessCredentials(); c != nil {
		out.UID = c.GetUid().GetValue()
	} else if u := p.GetUid(); u != nil {
		out.UID = u.GetValue()
	}
	return out
}

func initStart(e *tetragon.ProcessExec) time.Time {
	id := e.GetProcess().GetDocker()
	if id == "" {
		return time.Time{}
	}
	var at time.Time
	for _, p := range append([]*tetragon.Process{e.GetProcess(), e.GetParent()}, e.GetAncestors()...) {
		if p.GetDocker() == id && p.GetStartTime() != nil {
			at = p.GetStartTime().AsTime()
		}
	}
	return at
}

func ancestorCtrs(list []*tetragon.Process) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.GetDocker())
	}
	return out
}

func ancestors(list []*tetragon.Process) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, a.GetBinary())
	}
	return out
}

func fromProto(r *tetragon.GetEventsResponse) (event, bool) {
	switch {
	case r.GetProcessExec() != nil:
		e := r.GetProcessExec()
		ev := event{Kind: "exec", Proc: procOf(e.GetProcess()), Parent: procOf(e.GetParent()), Ancestors: ancestors(e.GetAncestors()), AncCtrs: ancestorCtrs(e.GetAncestors()), InitStart: initStart(e)}
		if t := r.GetTime(); t != nil {
			ev.At = t.AsTime()
		}
		return ev, true
	case r.GetProcessKprobe() != nil:
		k := r.GetProcessKprobe()
		if k.GetFunctionName() == "security_socket_connect" {
			if len(k.GetArgs()) < 2 || k.GetArgs()[1].GetSockaddrArg() == nil {
				return event{}, false
			}
			sa := k.GetArgs()[1].GetSockaddrArg()
			addr, err := netip.ParseAddr(sa.GetAddr())
			port := sa.GetPort()
			if err != nil || port > math.MaxUint16 {
				return event{}, false
			}
			return event{Kind: "connect", Proc: procOf(k.GetProcess()), Addr: addr, Port: uint16(port)}, true
		}
		if t, ok := kernelTarget(k); ok {
			return event{Kind: "kernel", Policy: k.GetPolicyName(), Proc: procOf(k.GetProcess()), Parent: procOf(k.GetParent()), Ancestors: ancestors(k.GetAncestors()), AncCtrs: ancestorCtrs(k.GetAncestors()), Path: t}, true
		}
		if k.GetFunctionName() != "security_file_permission" || len(k.GetArgs()) == 0 || k.GetArgs()[0].GetFileArg() == nil {
			return event{}, false
		}
		return event{Kind: "write", Policy: k.GetPolicyName(), Proc: procOf(k.GetProcess()), Parent: procOf(k.GetParent()), Ancestors: ancestors(k.GetAncestors()), AncCtrs: ancestorCtrs(k.GetAncestors()), Path: k.GetArgs()[0].GetFileArg().GetPath()}, true
	}
	return event{}, false
}

func kernelTarget(k *tetragon.ProcessKprobe) (string, bool) {
	if k.GetPolicyName() != kernelPolicy {
		return "", false
	}
	fn := k.GetFunctionName()
	var arg *tetragon.KprobeArgument
	if len(k.GetArgs()) > 0 {
		arg = k.GetArgs()[0]
	}
	switch {
	case fn == "do_init_module":
		return strings.TrimSpace("module " + arg.GetModuleArg().GetName()), true
	case fn == "bpf_check":
		a := arg.GetBpfAttrArg()
		return strings.TrimSpace(strings.Join([]string{"bpf", strings.TrimPrefix(a.GetProgType(), "BPF_PROG_TYPE_"), a.GetProgName()}, " ")), true
	case strings.Contains(fn, "sys_kexec"):
		return "kexec", true
	}
	return "", false
}

func (s *Service) handle(ctx context.Context, r *tetragon.GetEventsResponse) {
	now := time.Now()
	s.stMu.Lock()
	s.stream.Events++
	s.stream.LastEvent = &now
	if rl := r.GetRateLimitInfo(); rl != nil {
		s.stream.Dropped += rl.GetNumberOfDroppedProcessEvents()
	}
	s.stMu.Unlock()
	ev, ok := fromProto(r)
	if !ok {
		return
	}
	at := now
	if t := r.GetTime(); t != nil {
		at = t.AsTime()
	}
	if ev.Kind == "connect" {
		if s.d.OnConnect != nil {
			s.d.OnConnect(Connect{At: at, Workload: s.connWorkload(ctx, ev.Proc.Container), Binary: ev.Proc.Binary, Addr: ev.Addr, Port: ev.Port})
		}
		return
	}
	set := s.settingsNow()
	if ev.Policy != customPolicy {
		if h, ok := s.judge.eval(ev); ok {
			if v, ok := set.Severity[h.Rule]; ok {
				h.Severity = v
			}
			s.record(ctx, h, at)
		}
	}
	for _, h := range s.judge.custom(ev, set.Custom) {
		s.record(ctx, h, at)
	}
}

func (s *Service) setStream(connected bool, err error) {
	s.stMu.Lock()
	flipped := s.stream.Connected != connected
	s.stream.Connected = connected
	s.stream.Error = ""
	if err != nil {
		s.stream.Error = err.Error()
	}
	s.stMu.Unlock()
	if flipped {
		s.changed("stream")
	}
}

func (s *Service) streamStatus() RuntimeStream {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	return s.stream
}

func (s *Service) consume(ctx context.Context) error {
	if _, err := os.Stat(s.Socket()); err != nil {
		return err
	}
	conn, err := grpc.NewClient("unix://"+s.Socket(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	client := tetragon.NewFineGuidanceSensorsClient(conn)
	set := s.settingsNow()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	key := filterKey(set)
	s.setClient(client, cancel, key)
	defer s.setClient(nil, nil, "")
	if key != filterKey(s.settingsNow()) {
		return errRestart
	}
	stream, err := client.GetEvents(sctx, eventsRequest(set))
	if err != nil {
		if sctx.Err() != nil && ctx.Err() == nil {
			return errRestart
		}
		return err
	}
	s.setStream(true, nil)
	go s.syncCustom(sctx, true)
	for {
		r, err := stream.Recv()
		if err != nil {
			if sctx.Err() != nil && ctx.Err() == nil {
				return errRestart
			}
			if errors.Is(err, io.EOF) {
				return errors.New("the agent closed the event stream")
			}
			return err
		}
		s.handle(ctx, r)
	}
}

func (s *Service) Run(ctx context.Context) {
	var saves sync.WaitGroup
	saves.Go(func() { s.flushLoop(ctx) })
	defer saves.Wait()
	retry := retryMin
	for {
		if s.Enabled(ctx) {
			err := s.consume(ctx)
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, errRestart) {
				continue
			}
			s.setStream(false, err)
			if err != nil && s.Enabled(ctx) {
				slog.Debug("runtime events", "err", err)
			}
		} else {
			s.setStream(false, nil)
			retry = retryMin
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			retry = retryMin
		case <-time.After(retry):
			retry = min(retry*2, retryMax)
		}
	}
}

func (s *Service) flushLoop(ctx context.Context) {
	flush := time.NewTicker(flushEvery)
	prune := time.NewTicker(pruneEvery)
	defer flush.Stop()
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = s.flush(context.WithoutCancel(ctx))
			return
		case <-flush.C:
			if err := s.flush(ctx); err != nil {
				slog.Error("store runtime findings", "err", err)
			}
		case <-prune.C:
			if err := s.prune(ctx); err != nil {
				slog.Error("prune runtime findings", "err", err)
			}
		}
	}
}
