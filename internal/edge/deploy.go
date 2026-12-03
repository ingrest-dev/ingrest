package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type Host interface {
	IPv6() bool
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, perm os.FileMode) error
	RemoveFile(path string) error
	Systemctl(ctx context.Context, args ...string) error
	UnitActive(ctx context.Context, unit string) bool
}

func (m *Manager) Deploy(ctx context.Context, out io.Writer, actor string) (*State, error) {
	return m.deploy(ctx, out, actor, "")
}

func (m *Manager) deploy(ctx context.Context, out io.Writer, actor, want string) (*State, error) {
	rt, err := m.runtime(ctx)
	if err != nil {
		return nil, err
	}
	pulled, err := m.pullImage(ctx, rt, want, out)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	prev, err := m.State(ctx)
	if err != nil {
		return nil, err
	}
	if prev != nil && prev.Runtime != rt.Kind() {
		return nil, fmt.Errorf("the web server is deployed on %s; remove it before switching to %s", prev.Runtime, rt.Kind())
	}
	fmt.Fprintf(out, "runtime: %s (%s)\n", rt.Kind(), rt.Socket())
	if err := m.checkPorts(ctx, rt); err != nil {
		return nil, err
	}
	if err := m.prepare(); err != nil {
		return nil, err
	}
	if err := m.ensureEdge(ctx, rt); err != nil {
		return nil, fmt.Errorf("edge proxy: %w", err)
	}
	m.migrateOwner(ctx)
	ref, err := m.chooseImage(ctx, prev, want)
	if err != nil {
		return nil, err
	}
	if ref != pulled.ref {
		if pulled, err = m.fetchImage(ctx, rt, ref, out); err != nil {
			return nil, err
		}
	}
	image, table := pulled.image, pulled.table
	b, snapshot, err := m.bundle(ctx)
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(out, "testing configuration")
	sg, err := m.stage(ctx, s, b, rt, image, true)
	if err != nil {
		var te *TestError
		if errors.As(err, &te) {
			err = imageFault{err}
		}
		return nil, err
	}
	undoArmor := m.armorUndo(ctx)
	if _, err := m.syncArmor(ctx, s, b.Reads); err != nil {
		m.discard(sg)
		return nil, err
	}
	if sg.changed {
		fmt.Fprintf(out, "activating configuration %s\n", sg.id)
		if err := m.activate(sg.id); err != nil {
			m.discard(sg)
			return nil, err
		}
	}
	if s.tuning().QUICBPF {
		fmt.Fprintln(out, "checking quic_bpf")
		if err := m.probeBPF(ctx, rt, image); err != nil {
			return nil, imageFault{err}
		}
	}
	spec := m.containerSpec(image, s.tuning(), m.armored(ctx, s))
	undo := func() error { return errors.Join(undoArmor(), sg.undo(m)()) }
	if err := m.deployContainer(ctx, rt, spec, out, undo); err != nil {
		return nil, errors.Join(err, undo())
	}
	ctx = context.WithoutCancel(ctx)
	st := m.nextState(ctx, rt.Kind(), prev, image)
	commit := chainCommit(m.saveConf(sg.main), b.Commit)
	err = m.st.Tx(ctx, func(q *db.Queries) error {
		if sg.changed {
			meta := Meta{Actor: actor, Message: "web server deploy", Snapshot: snapshot}
			if err := m.record(ctx, q, sg.id, StatusApplied, meta, sg.files, sg.diff()); err != nil {
				return err
			}
		}
		if err := commit(ctx, q); err != nil {
			return err
		}
		return saveTo(ctx, q, stateKey, st)
	})
	if err != nil {
		return nil, err
	}
	if sg.changed {
		m.prune(ctx, sg.id)
	}
	nginxconf.Use(table)
	keep := []string{st.Image, st.PrevImage}
	if is, err := m.imageState(ctx); err == nil && is.Pin != "" {
		keep = append(keep, is.Pin)
	}
	m.dropOldImages(ctx, rt, out, keep...)
	m.dropTables(st.Image, st.PrevImage)
	fmt.Fprintln(out, "web server is healthy")
	return st, nil
}

func (m *Manager) checkPorts(ctx context.Context, rt engine.Runtime) error {
	cur, err := rt.Container(ctx, ContainerName)
	if err != nil {
		return err
	}
	if cur != nil && cur.Running {
		return nil
	}
	for _, port := range []int{80, 443} {
		if portTaken(ctx, port) {
			return fmt.Errorf("port %d is used by another program; stop it and deploy again", port)
		}
	}
	return nil
}

func up(c *engine.ContainerState) bool {
	return c != nil && c.Running && c.Status != "restarting"
}

func portTaken(ctx context.Context, port int) bool {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return errors.Is(err, syscall.EADDRINUSE)
	}
	ln.Close()
	return false
}

func (m *Manager) nextState(ctx context.Context, kind engine.Kind, prev *State, image string) *State {
	st := &State{Runtime: kind, Image: image, DeployedAt: time.Now().UTC()}
	if prev == nil {
		return st
	}
	st.PrevImage = prev.PrevImage
	if prev.Image != image && m.usable(ctx, prev.Image) {
		st.PrevImage = prev.Image
	}
	if st.PrevImage == image || !m.usable(ctx, st.PrevImage) {
		st.PrevImage = ""
	}
	return st
}

func (m *Manager) deployContainer(ctx context.Context, rt engine.Runtime, spec engine.ContainerSpec, out io.Writer, undo func() error) error {
	cur, err := rt.Container(ctx, ContainerName)
	if err != nil {
		return err
	}
	if stale, err := rt.Container(ctx, prevName); err != nil {
		return err
	} else if stale != nil {
		if err := rt.RemoveContainer(ctx, stale.ID); err != nil {
			return err
		}
	}
	if up(cur) && cur.Labels[LabelSpec] == spec.Labels[LabelSpec] {
		fmt.Fprintln(out, "container is up to date, reloading")
		return m.reload(ctx, rt, cur.ID)
	}
	call := func(f func(context.Context) error) error {
		cctx, cancel := context.WithTimeout(ctx, swapWait)
		defer cancel()
		return f(cctx)
	}
	if cur != nil {
		fmt.Fprintln(out, "stopping current container")
		if err := call(func(ctx context.Context) error { return rt.RenameContainer(ctx, cur.ID, prevName) }); err != nil {
			return err
		}
		if err := call(func(ctx context.Context) error { return rt.StopContainer(ctx, cur.ID, stopTimeout) }); err != nil {
			return errors.Join(err, call(func(ctx context.Context) error { return rt.RenameContainer(ctx, cur.ID, ContainerName) }))
		}
	}
	var id string
	err = call(func(ctx context.Context) (err error) {
		id, err = rt.CreateContainer(ctx, spec)
		return err
	})
	if err == nil {
		fmt.Fprintln(out, "starting new container")
		if err = call(func(ctx context.Context) error { return rt.StartContainer(ctx, id) }); err == nil {
			if err = m.waitHealthy(ctx); err != nil {
				err = imageFault{err}
			}
		}
	}
	if err == nil {
		if cur != nil {
			if err := call(func(ctx context.Context) error { return rt.RemoveContainer(ctx, cur.ID) }); err != nil {
				fmt.Fprintf(out, "warning: the previous container stays as %s: %v\n", prevName, err)
			}
		}
		return nil
	}
	fmt.Fprintf(out, "deploy failed, rolling back: %v\n", err)
	rctx, cancel := engine.Detached(ctx)
	defer cancel()
	rollback := []error{err}
	if id != "" {
		rollback = append(rollback, rt.RemoveContainer(rctx, id))
	}
	if undo != nil {
		rollback = append(rollback, undo())
	}
	if cur != nil {
		rollback = append(rollback, rt.RenameContainer(rctx, cur.ID, ContainerName), rt.StartContainer(rctx, cur.ID))
	}
	return errors.Join(rollback...)
}

func (m *Manager) dropOldImages(ctx context.Context, rt engine.Runtime, out io.Writer, keep ...string) {
	p, ok := rt.(engine.APIProvider)
	if !ok {
		return
	}
	res, err := p.API().ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return
	}
	for _, im := range res.Items {
		refs := append(slices.Clone(im.RepoTags), im.RepoDigests...)
		own := slices.DeleteFunc(slices.Clone(refs), func(r string) bool { return !ownImageRef(r) })
		if len(own) == 0 || slices.ContainsFunc(refs, func(r string) bool { return slices.Contains(keep, r) }) {
			continue
		}
		if len(own) < len(refs) {
			fmt.Fprintf(out, "untagging old web server image %s\n", own[0])
		} else {
			fmt.Fprintf(out, "removing old web server image %s\n", own[0])
		}
		for _, ref := range own {
			if _, err := p.API().ImageRemove(ctx, ref, client.ImageRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
				fmt.Fprintf(out, "warning: remove %s: %v\n", ref, err)
			}
		}
	}
}

func ownImageRef(ref string) bool {
	return strings.HasPrefix(ref, builtRepo+":") || engine.RefRepo(ref) == ImageRepo
}

const signalWait = 15 * time.Second

var swapWait = 2 * time.Minute

func (m *Manager) reload(ctx context.Context, rt engine.Runtime, id string) error {
	sctx, cancel := context.WithTimeout(ctx, signalWait)
	defer cancel()
	if err := rt.SignalContainer(sctx, id, "HUP"); err != nil {
		return err
	}
	return m.waitHealthy(ctx)
}

func (m *Manager) Reload(ctx context.Context, actor string) error {
	return m.Refresh(ctx, Meta{Actor: actor, Message: "web server reload"})
}

func (m *Manager) Refresh(ctx context.Context, meta Meta) error {
	return m.refresh(ctx, meta, true)
}

func (m *Manager) Sync(ctx context.Context, meta Meta) error {
	return m.refresh(ctx, meta, false)
}

func (m *Manager) refresh(ctx context.Context, meta Meta, force bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, _, _, err := m.current(ctx); err != nil {
		return err
	}
	b, snapshot, err := m.bundle(ctx)
	if err != nil {
		return err
	}
	meta.Snapshot, meta.Force = snapshot, force
	_, err = m.apply(ctx, b, meta, nil)
	return err
}

func (m *Manager) current(ctx context.Context) (*State, engine.Runtime, *engine.ContainerState, error) {
	st, err := m.State(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if st == nil {
		return nil, nil, nil, ErrNotDeployed
	}
	rt, err := m.runtimes.Runtime(ctx, st.Runtime)
	if err != nil {
		return nil, nil, nil, err
	}
	cur, err := rt.Container(ctx, ContainerName)
	if err != nil {
		return nil, nil, nil, err
	}
	if cur == nil || !cur.Running {
		return nil, nil, nil, fmt.Errorf("%w: container is not running", ErrNotDeployed)
	}
	return st, rt, cur, nil
}

func (m *Manager) Outdated(ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.State(ctx)
	if err != nil || st == nil {
		return false
	}
	if st.Built() {
		return true
	}
	rt, err := m.runtimes.Runtime(ctx, st.Runtime)
	if err != nil {
		return false
	}
	cur, err := rt.Container(ctx, ContainerName)
	return err == nil && cur != nil && m.specChanged(ctx, st, cur)
}

func (m *Manager) specChanged(ctx context.Context, st *State, cur *engine.ContainerState) bool {
	spec, err := m.liveSpec(ctx, st.Image)
	return err == nil && cur.Labels[LabelSpec] != spec.Labels[LabelSpec]
}

func (m *Manager) Remove(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.State(ctx)
	if err != nil {
		return err
	}
	if st == nil {
		return ErrNotDeployed
	}
	rt, err := m.runtimes.Runtime(ctx, st.Runtime)
	if err != nil {
		return err
	}
	if cur, err := rt.Container(ctx, ContainerName); err != nil {
		return err
	} else if cur != nil {
		if err := rt.StopContainer(ctx, cur.ID, stopTimeout); err != nil {
			return err
		}
		if err := rt.RemoveContainer(ctx, cur.ID); err != nil {
			return err
		}
	}
	if err := m.removeEdge(ctx); err != nil {
		return err
	}
	if err := m.unloadArmor(ctx); err != nil {
		return err
	}
	return m.st.Q.DeleteSetting(ctx, stateKey)
}

func (m *Manager) Reopen(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, rt, cur, err := m.current(ctx)
	if err != nil {
		return err
	}
	return rt.SignalContainer(ctx, cur.ID, "USR1")
}
