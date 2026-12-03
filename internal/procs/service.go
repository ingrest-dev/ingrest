package procs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const DefaultUnitDir = "/etc/systemd/system"

type Deps struct {
	Store    *store.Store
	Box      *secrets.Box
	Host     Host
	Dir      string
	UnitDir  string
	OnChange func(op, target string)
}

type cpuSample struct {
	at time.Time
	ns uint64
}

type Service struct {
	deps    Deps
	now     func() time.Time
	mu      sync.Mutex
	cpuMu   sync.Mutex
	samples map[string]cpuSample
}

func NewService(deps Deps) *Service {
	if deps.Host == nil {
		deps.Host = OSHost{}
	}
	if deps.UnitDir == "" {
		deps.UnitDir = DefaultUnitDir
	}
	return &Service{deps: deps, now: time.Now, samples: map[string]cpuSample{}}
}

func (s *Service) changed(op, target string) {
	if s.deps.OnChange != nil {
		s.deps.OnChange(op, target)
	}
}

type files struct {
	unit, env string
}

func (s *Service) paths(name string) files {
	return files{
		unit: filepath.Join(s.deps.UnitDir, UnitName(name)),
		env:  filepath.Join(s.deps.Dir, name+".env"),
	}
}

func (s *Service) row(ctx context.Context, id string) (db.Process, error) {
	r, err := s.deps.Store.Q.GetProcess(ctx, id)
	return store.LocalRow(r, r.NodeID, err, ErrNotFound)
}

func (s *Service) env(r db.Process) ([]envvars.Entry, error) {
	return secrets.OpenList[envvars.Entry](s.deps.Box, r.Env, "proc-env:"+r.ID)
}

func (s *Service) sealEnv(id string, env []envvars.Entry) ([]byte, error) {
	return secrets.SealList(s.deps.Box, env, "proc-env:"+id)
}

func (s *Service) view(r db.Process, props map[string]string) (*Process, error) {
	var sp ProcSpec
	if err := json.Unmarshal([]byte(r.Spec), &sp); err != nil {
		return nil, err
	}
	env, err := s.env(r)
	if err != nil {
		return nil, err
	}
	p := &Process{ID: r.ID, Name: r.Name, Unit: UnitName(r.Name), Spec: sp, Env: envvars.Items(env), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	p.Status = s.status(p.Unit, props)
	return p, nil
}

func unsetNum(v string) (uint64, bool) {
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil || n == ^uint64(0) {
		return 0, false
	}
	return n, true
}

func (s *Service) status(unit string, props map[string]string) ProcStatus {
	if props == nil {
		return ProcStatus{Active: "unknown"}
	}
	if props["LoadState"] == "not-found" {
		return ProcStatus{Active: "missing"}
	}
	st := ProcStatus{Active: props["ActiveState"], Sub: props["SubState"], Result: props["Result"], Enabled: props["UnitFileState"]}
	if st.Active == "" {
		st.Active = "unknown"
	}
	st.PID, _ = strconv.Atoi(props["MainPID"])
	st.Restarts, _ = strconv.Atoi(props["NRestarts"])
	if ts := strings.TrimPrefix(props["ActiveEnterTimestamp"], "@"); ts != "" && st.Active == "active" {
		if sec, err := strconv.ParseInt(ts, 10, 64); err == nil && sec > 0 {
			t := time.Unix(sec, 0).UTC()
			st.Since = &t
		}
	}
	if m, ok := unsetNum(props["MemoryCurrent"]); ok && st.Active == "active" && m <= 1<<62 {
		v := int64(m)
		st.Memory = &v
	}
	if code, err := strconv.Atoi(props["ExecMainStatus"]); err == nil && st.Active != "active" && props["ExecMainStatus"] != "" {
		st.ExitStatus = &code
	}
	if ns, ok := unsetNum(props["CPUUsageNSec"]); ok && st.Active == "active" {
		st.CPU = s.cpu(unit, ns)
	}
	return st
}

func (s *Service) cpu(unit string, ns uint64) *float64 {
	s.cpuMu.Lock()
	defer s.cpuMu.Unlock()
	now := s.now()
	prev, ok := s.samples[unit]
	if ok && now.Sub(prev.at) < time.Second {
		return nil
	}
	s.samples[unit] = cpuSample{at: now, ns: ns}
	if !ok || ns < prev.ns || now.Sub(prev.at) > 10*time.Minute {
		return nil
	}
	pct := float64(ns-prev.ns) / float64(now.Sub(prev.at).Nanoseconds()) * 100
	return &pct
}

func (s *Service) show(ctx context.Context, names ...string) map[string]map[string]string {
	units := make([]string, len(names))
	for i, n := range names {
		units[i] = UnitName(n)
	}
	props, err := s.deps.Host.Show(ctx, units)
	if err != nil {
		slog.Warn("process status", "err", err)
		return nil
	}
	return props
}

func (s *Service) List(ctx context.Context) ([]Process, error) {
	rows, err := s.deps.Store.Q.ListProcesses(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.Name
	}
	props := s.show(ctx, names...)
	out := make([]Process, 0, len(rows))
	for _, r := range rows {
		p, err := s.view(r, props[UnitName(r.Name)])
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, id string) (*Process, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.view(r, s.show(ctx, r.Name)[UnitName(r.Name)])
}

func (s *Service) check(sp ProcSpec) error {
	if err := sp.validate(); err != nil {
		return err
	}
	if sp.User != "" {
		if err := s.deps.Host.CheckUser(sp.User); err != nil {
			return err
		}
	}
	if sp.Dir != "" && !s.deps.Host.DirExists(sp.Dir) {
		return invalid("spec.dir", "directory does not exist")
	}
	return nil
}

func (s *Service) write(name string, sp ProcSpec, env []envvars.Entry) (bool, error) {
	f := s.paths(name)
	changed := false
	for _, w := range []struct {
		path string
		data []byte
		perm os.FileMode
	}{
		{f.env, renderEnv(env), 0o600},
		{f.unit, renderUnit(name, sp, s.deps.Dir), 0o644},
	} {
		if cur, err := s.deps.Host.ReadFile(w.path); err == nil && bytes.Equal(cur, w.data) {
			continue
		}
		if err := s.deps.Host.WriteFile(w.path, w.data, w.perm); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

func (s *Service) removeFiles(name string) error {
	f := s.paths(name)
	return errors.Join(s.deps.Host.Remove(f.unit), s.deps.Host.Remove(f.env))
}

func (s *Service) autostart(ctx context.Context, name string, on bool) error {
	if on {
		return s.deps.Host.Systemctl(ctx, "enable", UnitName(name))
	}
	return s.deps.Host.Systemctl(ctx, "disable", UnitName(name))
}

func unique(err error) error {
	if store.IsUniqueViolation(err) {
		return ErrNameTaken
	}
	return err
}

func (s *Service) Create(ctx context.Context, in ProcInput) (*Process, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !nameRe.MatchString(in.Name) {
		return nil, invalid("name", "lowercase letters, digits and dashes, up to 48 characters")
	}
	in.Spec.normalize()
	if err := s.check(in.Spec); err != nil {
		return nil, err
	}
	env, err := mergeEnv(nil, in.Env)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.deps.Store.Q.ListProcesses(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Name == in.Name {
			return nil, ErrNameTaken
		}
	}
	id := uuid.Must(uuid.NewV7()).String()
	sealed, err := s.sealEnv(id, env)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	if _, err := s.write(in.Name, in.Spec, env); err != nil {
		return nil, errors.Join(err, s.removeFiles(in.Name))
	}
	if err := s.deps.Host.Systemctl(ctx, "daemon-reload"); err != nil {
		return nil, errors.Join(err, s.removeFiles(in.Name))
	}
	if in.Spec.Autostart {
		if err := s.autostart(ctx, in.Name, true); err != nil {
			return nil, errors.Join(err, s.removeFiles(in.Name), s.deps.Host.Systemctl(ctx, "daemon-reload"))
		}
	}
	now := store.Now()
	if err := unique(s.deps.Store.Q.InsertProcess(ctx, db.InsertProcessParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Spec: string(raw), Env: sealed, CreatedAt: now, UpdatedAt: now})); err != nil {
		_ = s.deps.Host.Systemctl(ctx, "disable", UnitName(in.Name))
		return nil, errors.Join(err, s.removeFiles(in.Name), s.deps.Host.Systemctl(ctx, "daemon-reload"))
	}
	if in.Start == nil || *in.Start {
		if err := s.deps.Host.Systemctl(ctx, "start", UnitName(in.Name)); err != nil {
			slog.Warn("start process", "name", in.Name, "err", err)
		}
	}
	s.changed("create", in.Name)
	return s.Get(ctx, id)
}

func (s *Service) Update(ctx context.Context, id string, in ProcInput) (*Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name != "" && in.Name != r.Name {
		return nil, invalid("name", "the name cannot be changed")
	}
	in.Spec.normalize()
	if err := s.check(in.Spec); err != nil {
		return nil, err
	}
	old, err := s.env(r)
	if err != nil {
		return nil, err
	}
	env, err := mergeEnv(old, in.Env)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealEnv(id, env)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(in.Spec)
	if err != nil {
		return nil, err
	}
	var oldSpec ProcSpec
	if err := json.Unmarshal([]byte(r.Spec), &oldSpec); err != nil {
		return nil, err
	}
	rollback := func(err error) (*Process, error) {
		_, werr := s.write(r.Name, oldSpec, old)
		return nil, errors.Join(err, werr, s.deps.Host.Systemctl(ctx, "daemon-reload"))
	}
	if _, err := s.write(r.Name, in.Spec, env); err != nil {
		return rollback(err)
	}
	if err := s.deps.Host.Systemctl(ctx, "daemon-reload"); err != nil {
		return rollback(err)
	}
	if err := s.deps.Store.Q.UpdateProcess(ctx, db.UpdateProcessParams{Spec: string(raw), Env: sealed, UpdatedAt: store.Now(), ID: id}); err != nil {
		return rollback(err)
	}
	if err := s.autostart(ctx, r.Name, in.Spec.Autostart); err != nil {
		return nil, err
	}
	if in.Start == nil || *in.Start {
		if err := s.deps.Host.Systemctl(ctx, "try-restart", UnitName(r.Name)); err != nil {
			slog.Warn("restart process", "name", r.Name, "err", err)
		}
	}
	s.changed("update", r.Name)
	return s.Get(ctx, id)
}

func (s *Service) Delete(ctx context.Context, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return "", err
	}
	unit := UnitName(r.Name)
	if err := s.deps.Host.Systemctl(ctx, "disable", "--now", unit); err != nil {
		slog.Warn("stop process", "name", r.Name, "err", err)
	}
	if err := s.removeFiles(r.Name); err != nil {
		return "", err
	}
	if err := s.deps.Host.Systemctl(ctx, "daemon-reload"); err != nil {
		return "", err
	}
	_ = s.deps.Host.Systemctl(ctx, "reset-failed", unit)
	if err := s.deps.Store.Q.DeleteProcess(ctx, id); err != nil {
		return "", err
	}
	s.cpuMu.Lock()
	delete(s.samples, unit)
	s.cpuMu.Unlock()
	s.changed("delete", r.Name)
	return r.Name, nil
}

func (s *Service) Action(ctx context.Context, id, action string) (*Process, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	unit := UnitName(r.Name)
	switch action {
	case "start", "restart":
		_ = s.deps.Host.Systemctl(ctx, "reset-failed", unit)
		err = s.deps.Host.Systemctl(ctx, action, unit)
	case "stop":
		err = s.deps.Host.Systemctl(ctx, "stop", unit)
	default:
		return nil, invalid("action", "use start, stop or restart")
	}
	s.changed(action, r.Name)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnit, err)
	}
	return s.Get(ctx, id)
}

func (s *Service) Logs(ctx context.Context, id string, lines int, after string) (string, []ProcLogLine, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return "", nil, err
	}
	out, err := s.deps.Host.Journal(ctx, UnitName(r.Name), lines, after)
	return r.Name, out, err
}

func (s *Service) Init(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.deps.Store.Q.ListProcesses(ctx, store.LocalNode)
	if err != nil {
		slog.Error("list processes", "err", err)
		return
	}
	var changed []db.Process
	for _, r := range rows {
		var sp ProcSpec
		if err := json.Unmarshal([]byte(r.Spec), &sp); err != nil {
			continue
		}
		env, err := s.env(r)
		if err != nil {
			slog.Error("process env", "name", r.Name, "err", err)
			continue
		}
		ok, err := s.write(r.Name, sp, env)
		if err != nil {
			slog.Error("write process unit", "name", r.Name, "err", err)
			continue
		}
		if ok {
			changed = append(changed, r)
		}
	}
	if len(changed) == 0 {
		return
	}
	if err := s.deps.Host.Systemctl(ctx, "daemon-reload"); err != nil {
		slog.Error("daemon-reload", "err", err)
		return
	}
	for _, r := range changed {
		var sp ProcSpec
		_ = json.Unmarshal([]byte(r.Spec), &sp)
		if sp.Autostart {
			if err := s.deps.Host.Systemctl(ctx, "enable", "--now", UnitName(r.Name)); err != nil {
				slog.Error("enable process", "name", r.Name, "err", err)
			}
		}
	}
}
