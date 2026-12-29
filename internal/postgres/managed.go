package postgres

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ingrest-dev/ingrest/internal/components"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/updlog"
)

type Logger interface {
	Logf(format string, args ...any)
	Write(p []byte) (int, error)
}

func (s *Service) RuntimeKinds(ctx context.Context) []string {
	return engine.Kinds(ctx, s.deps.Engines)
}

func (s *Service) pickRuntime(ctx context.Context, kind string) (engine.Runtime, error) {
	rt, err := engine.Pick(ctx, s.deps.Engines, kind)
	switch {
	case errors.Is(err, engine.ErrNoRuntime):
		return nil, ErrNoRuntime
	case err != nil:
		return nil, invalid("runtime", "%s is not available", kind)
	}
	return rt, nil
}

func (s *Service) client(ctx context.Context, r db.PgInstance) (*client.Client, error) {
	rt, err := s.pickRuntime(ctx, r.Runtime)
	if err != nil {
		return nil, err
	}
	return engine.APIOf(rt)
}

func (s *Service) containerState(ctx context.Context, r db.PgInstance) (*engine.ContainerState, error) {
	rt, err := s.pickRuntime(ctx, r.Runtime)
	if err != nil {
		return nil, err
	}
	st, err := rt.Container(ctx, ContainerName(r.Name))
	if cerrdefs.IsNotFound(err) {
		return nil, nil
	}
	return st, err
}

func dataTarget(major int) string {
	if major >= 18 {
		return "/var/lib/postgresql"
	}
	return "/var/lib/postgresql/data"
}

func pull(ctx context.Context, cli *client.Client, image string, log Logger) error {
	if _, err := cli.ImageInspect(ctx, image); err == nil {
		return nil
	}
	log.Logf("Pulling %s", image)
	return engine.RetryPull(ctx, log.Logf, func() error {
		rc, err := cli.ImagePull(ctx, image, client.ImagePullOptions{})
		if err != nil {
			return fmt.Errorf("pull %s: %w", image, err)
		}
		defer rc.Close()
		return engine.DrainJSON(rc)
	})
}

func (s *Service) ensureDumpDir(id string) (string, error) {
	dir := s.dumpDir(id)
	if err := s.ownedDir(dir, 0o700, pgUID, pgUID); err != nil {
		return "", err
	}
	return dir, nil
}

func (s *Service) createContainer(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	if err := s.prepareContainer(ctx, cli, r, log); err != nil {
		return err
	}
	if err := s.startContainer(ctx, cli, r, log); err != nil {
		return err
	}
	return s.ready(ctx, r, log)
}

func (s *Service) prepareContainer(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	if err := pull(ctx, cli, r.Image, log); err != nil {
		return err
	}
	name := ContainerName(r.Name)
	labels := map[string]string{labelSystem: "true", labelComp: "postgres", labelPG: r.ID}
	if _, err := cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); cerrdefs.IsNotFound(err) {
		log.Logf("Creating network %s", name)
		if _, err := cli.NetworkCreate(context.WithoutCancel(ctx), name, client.NetworkCreateOptions{Driver: "bridge", Labels: labels}); err != nil {
			return fmt.Errorf("create network: %w", err)
		}
	}
	if _, err := cli.VolumeCreate(context.WithoutCancel(ctx), client.VolumeCreateOptions{Name: name, Labels: labels}); err != nil {
		return fmt.Errorf("create volume: %w", err)
	}
	if _, err := s.ensureDumpDir(r.ID); err != nil {
		return err
	}
	_, err := s.ensurePitrDir(r.ID)
	return err
}

func (s *Service) socketDir(id string) string {
	return filepath.Join(s.deps.Data, "postgres", id, "run")
}

func (s *Service) ensureSocketDir(id string) error {
	return s.ownedDir(s.socketDir(id), 0o750, pgUID, poolerGID)
}

func (s *Service) startContainer(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	if err := s.startable(ctx, r.ID); err != nil {
		return err
	}
	name := ContainerName(r.Name)
	labels := map[string]string{labelSystem: "true", labelComp: "postgres", labelPG: r.ID, labelSpec: specVersion}
	pw, err := s.password(r)
	if err != nil {
		return err
	}
	if err := s.ensureSocketDir(r.ID); err != nil {
		return err
	}
	port, err := network.ParsePort("5432/tcp")
	if err != nil {
		return err
	}
	ep, err := s.activeEndpoint(ctx, r.ID)
	if err != nil {
		return err
	}
	cmd := []string{"postgres", "-c", "shared_preload_libraries=pg_stat_statements", "-c", "listen_addresses=*"}
	bindings := []network.PortBinding{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: strconv.Itoa(int(r.Port))}}
	mounts := []mount.Mount{
		{Type: mount.TypeVolume, Source: name, Target: dataTarget(int(r.Major))},
		{Type: mount.TypeBind, Source: s.dumpDir(r.ID), Target: "/dumps"},
		{Type: mount.TypeBind, Source: s.pitrDir(r.ID), Target: pitrMount},
		{Type: mount.TypeBind, Source: s.socketDir(r.ID), Target: pgSocketMount},
	}
	sb, err := s.standbyRow(ctx, r.ID)
	if err != nil {
		return err
	}
	if sb != nil && sb.ClientCert != "" {
		if err := s.writeStandbyTLS(r, sb); err != nil {
			return fmt.Errorf("TLS files: %w", err)
		}
	}
	if ep != nil {
		if err := s.writeTLS(r, ep); err != nil {
			return fmt.Errorf("TLS files: %w", err)
		}
		labels[labelEndpoint] = endpointLabel(ep)
		cmd = append(cmd, tlsFlags()...)
		bindings = append(bindings, network.PortBinding{HostIP: netip.IPv4Unspecified(), HostPort: strconv.Itoa(int(ep.Port))})
	}
	if ep != nil || (sb != nil && sb.ClientCert != "") {
		mounts = append(mounts, mount.Mount{Type: mount.TypeBind, Source: s.tlsDir(r.ID), Target: tlsMount, ReadOnly: true})
	}
	cfg := &container.Config{
		Image:        r.Image,
		Env:          []string{"POSTGRES_USER=" + r.Username, "POSTGRES_PASSWORD=" + pw, "POSTGRES_INITDB_ARGS=--encoding=UTF8 --locale-provider=icu --icu-locale=und", "LANG=C.UTF-8"},
		Cmd:          cmd,
		Labels:       labels,
		ExposedPorts: network.PortSet{port: struct{}{}},
		Healthcheck:  pgHealthcheck(r.Username),
		StopTimeout:  new(stopTimeout),
	}
	hc := &container.HostConfig{
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		NetworkMode:   container.NetworkMode(name),
		LogConfig:     engine.LogConfig(),
		PortBindings:  network.PortMap{port: bindings},
		ShmSize:       256 << 20,
		Mounts:        mounts,
	}
	if err := createAndStart(ctx, cli, log, name, cfg, hc); err != nil {
		return err
	}
	return s.stopIfFenced(ctx, cli, r)
}

func pgHealthcheck(user string) *container.HealthConfig {
	probe := "pg_isready -q -U " + user + " -d postgres"
	return &container.HealthConfig{Test: []string{"CMD-SHELL", probe + " -h 127.0.0.1 || " + probe}, Interval: 3 * time.Minute, Timeout: 5 * time.Second, Retries: 2, StartPeriod: 30 * time.Second, StartInterval: 2 * time.Second}
}

func createAndStart(ctx context.Context, cli *client.Client, log Logger, name string, cfg *container.Config, hc *container.HostConfig) error {
	log.Logf("Creating container %s", name)
	res, err := cli.ContainerCreate(context.WithoutCancel(ctx), client.ContainerCreateOptions{Config: cfg, HostConfig: hc, Name: name})
	if err != nil {
		return fmt.Errorf("create container: %w", err)
	}
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	return nil
}

func (s *Service) settledRow(ctx context.Context, log Logger, id string) (db.PgInstance, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return r, err
	}
	if err := s.startable(ctx, id); err != nil {
		return r, err
	}
	return s.settle(ctx, log, r)
}

func (s *Service) waitReady(ctx context.Context, r db.PgInstance, log Logger) error {
	log.Logf("Waiting for PostgreSQL to accept connections")
	deadline := time.Now().Add(2 * time.Minute)
	var last error
	for time.Now().Before(deadline) {
		conn, err := s.connect(ctx, r, "")
		if err == nil {
			_, err = conn.Exec(ctx, "SELECT 1")
			closeConn(conn)
			if err == nil {
				return nil
			}
		}
		last = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("PostgreSQL did not start: %w", last)
}

func (s *Service) RunCreate(ctx context.Context, log Logger, id string) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if err := s.createContainer(ctx, cli, r, log); err != nil {
		return err
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return err
	}
	defer closeConn(conn)
	if err := createExtension(ctx, conn, "pg_stat_statements"); err != nil {
		log.Logf("pg_stat_statements: %v", err)
	}
	log.Logf("PostgreSQL %s is ready on 127.0.0.1:%d", ImageVersion(r.Image), r.Port)
	s.changed("createPgInstance", r.Name)
	return nil
}

func (s *Service) RunUpgrade(ctx context.Context, log Logger, id string) (err error) {
	r, err := s.settledRow(ctx, log, id)
	if err != nil {
		return err
	}
	image, pinned := CurrentImage(int(r.Major))
	if pinned && !components.Outdated(r.Image, image) {
		image = r.Image
	}
	if !pinned {
		image = r.Image
		log.Logf("PostgreSQL %d gets no new releases any more; upgrade to PostgreSQL %d to keep getting them", r.Major, DefaultMajor())
	}
	if image == r.Image {
		st, err := s.containerState(ctx, r)
		if err != nil {
			return err
		}
		if st != nil && st.Labels[labelSpec] == specVersion {
			if pinned {
				log.Logf("Already on the newest pinned version")
			}
			return nil
		}
		log.Logf("Recreating the container with the current settings")
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if _, err := cli.VolumeInspect(ctx, ContainerName(r.Name), client.VolumeInspectOptions{}); cerrdefs.IsNotFound(err) {
		return fmt.Errorf("the data volume %s is gone; restore the instance from a backup", ContainerName(r.Name))
	} else if err != nil {
		return err
	}
	if err := s.requireData(ctx, cli, r); err != nil {
		return err
	}
	if err := pull(ctx, cli, image, log); err != nil {
		return err
	}
	name := ContainerName(r.Name)
	done := s.holdPooler(ctx, log, r)
	defer func() { done(err == nil) }()
	log.Logf("Stopping %s", name)
	if err := stopAndRemove(ctx, cli, name); err != nil {
		s.bringBack(ctx, cli, r, log)
		return err
	}
	old := r.Image
	r.Image = image
	if err := s.createContainer(ctx, cli, r, log); err != nil {
		log.Logf("Upgrade failed, restoring %s: %v", ImageVersion(old), err)
		engine.ForceRemove(ctx, cli, name, false)
		r.Image = old
		if rerr := s.createContainer(context.WithoutCancel(ctx), cli, r, log); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	if err := s.deps.Store.Q.SetPgVersion(context.WithoutCancel(ctx), db.SetPgVersionParams{Major: r.Major, Image: image, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
		return err
	}
	if old == image {
		log.Logf("Recreated %s", r.Name)
	} else {
		log.Logf("Upgraded %s from %s to %s", r.Name, ImageVersion(old), ImageVersion(image))
	}
	s.changed("upgradePgInstance", r.Name)
	return nil
}

type imageRef struct {
	name, image string
	major       int
}

func (s *Service) imageOf(ctx context.Context, id string) imageRef {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return imageRef{}
	}
	return imageRef{name: r.Name, image: r.Image, major: int(r.Major)}
}

func (s *Service) poolerImageOf(ctx context.Context, id string) imageRef {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return imageRef{}
	}
	p, err := s.poolerRow(ctx, id)
	if err != nil {
		return imageRef{name: PoolerName(r.Name)}
	}
	return imageRef{name: PoolerName(r.Name), image: p.Image}
}

func (s *Service) recordUpgrade(ctx context.Context, run *jobs.Run, kind string, before, after imageRef, tried string, err error) {
	if s.deps.History == nil || before.name == "" {
		return
	}
	e := updlog.UpdateEntry{Kind: kind, Object: before.name, From: ImageLabel(before.image), To: ImageLabel(after.image), Actor: run.Actor(), JobID: run.ID()}
	switch {
	case err != nil:
		if ctx.Err() != nil || tried == "" || before.image == "" || !components.Outdated(before.image, tried) {
			return
		}
		e.To, e.Result, e.Error = ImageLabel(tried), updlog.ResultFail, err.Error()
	case before.image == after.image || before.image == "" || after.image == "":
		return
	}
	s.deps.History.Record(context.WithoutCancel(ctx), e)
}

func (s *Service) bringBack(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) {
	bg := context.WithoutCancel(ctx)
	name := ContainerName(r.Name)
	if _, err := cli.ContainerInspect(bg, name, client.ContainerInspectOptions{}); err == nil {
		if _, err := cli.ContainerStart(bg, name, client.ContainerStartOptions{}); err != nil {
			log.Logf("%s did not start again: %v", name, err)
		}
		return
	}
	log.Logf("Recreating %s on %s", name, ImageVersion(r.Image))
	if err := s.createContainer(bg, cli, r, log); err != nil {
		log.Logf("%s was not recreated: %v", name, err)
	}
}

func stopAndRemove(ctx context.Context, cli *client.Client, name string) error {
	return stopRemove(ctx, cli, name, "", stopTimeout)
}

func stopRemove(ctx context.Context, cli *client.Client, name, signal string, timeout int) error {
	if _, err := cli.ContainerStop(context.WithoutCancel(ctx), name, client.ContainerStopOptions{Signal: signal, Timeout: &timeout}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	if _, err := cli.ContainerRemove(context.WithoutCancel(ctx), name, client.ContainerRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return nil
}

type DeleteParams struct {
	ID     string `json:"id"`
	Volume bool   `json:"volume"`
}

func (s *Service) RunDelete(ctx context.Context, log Logger, p DeleteParams) error {
	r, err := s.row(ctx, p.ID)
	if err != nil {
		return err
	}
	if r.Kind == KindManaged {
		cli, err := s.client(ctx, r)
		if errors.Is(err, ErrNoRuntime) {
			log.Logf("No container runtime is available; forgetting %s, its container and volumes stay wherever they are", r.Name)
			if _, err := s.Forget(ctx, r.ID); err != nil {
				return err
			}
			s.changed("deletePgInstance", r.Name)
			return nil
		}
		if err != nil {
			return err
		}
		name := ContainerName(r.Name)
		volumes, err := s.ownVolumes(ctx, r)
		if err != nil && p.Volume {
			return fmt.Errorf("volumes of %s: %w; delete it without volumes to keep them", r.Name, err)
		}
		s.removeHelpers(ctx, cli, r)
		s.dropPoolerContainer(ctx, cli, r, log)
		log.Logf("Removing container %s", name)
		if _, err := cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return err
		}
		if _, err := cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			log.Logf("Network %s kept: %v", name, err)
		}
		if p, err := s.deps.Store.Q.GetPgPitr(ctx, r.ID); err == nil && p.LastBackupAt.Valid {
			log.Logf("Base backups of %s stay in the storage; their key stays in the recovery keys export", r.Name)
		}
		for _, volume := range volumes {
			if !p.Volume {
				log.Logf("Volume %s is kept", volume)
				continue
			}
			log.Logf("Removing volume %s", volume)
			if err := removeOwned(ctx, cli, volume, r.ID); err != nil {
				return err
			}
		}
	}
	if _, err := s.Forget(ctx, r.ID); err != nil {
		return err
	}
	s.changed("deletePgInstance", r.Name)
	return nil
}

func (s *Service) ownVolumes(ctx context.Context, r db.PgInstance) ([]string, error) {
	volumes := []string{ContainerName(r.Name)}
	if r.PrevVolume != "" {
		volumes = append(volumes, r.PrevVolume)
	}
	pr, err := s.pitrRow(ctx, r.ID)
	switch {
	case err == nil && pr.Previous != "":
		volumes = append(volumes, pr.Previous)
	case err != nil && !errors.Is(err, ErrPitrOff):
		return volumes, err
	}
	in, err := intentOf(r)
	if err != nil {
		return volumes, err
	}
	if in != nil {
		volumes = append(volumes, in.volumes()...)
	}
	return volumes, nil
}

type toolSpec struct {
	cmd    []string
	env    []string
	login  *runLogin
	stdout io.Writer
}

func (t toolSpec) out(rest io.Writer) io.Writer {
	if t.stdout != nil {
		return t.stdout
	}
	return rest
}

func (s *Service) runTool(ctx context.Context, r db.PgInstance, t toolSpec, out io.Writer) error {
	cli, err := s.toolClient(ctx, r)
	if err != nil {
		return err
	}
	pw, err := s.password(r)
	if err != nil {
		return err
	}
	user, socket := r.Username, pgSocketMount
	if t.login != nil && t.login.name != "" {
		user, pw, socket = t.login.name, t.login.password, "127.0.0.1"
	}
	if r.Kind == KindManaged {
		env := append([]string{"PGUSER=" + user, "PGPASSWORD=" + pw, "PGHOST=" + socket}, t.env...)
		return execTo(ctx, cli, ContainerName(r.Name), t.cmd, env, t.out(out), out)
	}
	image, err := toolImage(int(r.Major))
	if err != nil {
		return err
	}
	if err := pull(ctx, cli, image, logWriter{out}); err != nil {
		return err
	}
	dir, err := s.ensureDumpDir(r.ID)
	if err != nil {
		return err
	}
	env := append([]string{"PGHOST=" + r.Host, "PGPORT=" + strconv.Itoa(int(r.Port)), "PGUSER=" + user, "PGPASSWORD=" + pw, "PGSSLMODE=" + r.Sslmode}, t.env...)
	return runOnce(ctx, cli, image, t.cmd, env, dir, t.out(out), out)
}

func toolImage(major int) (string, error) {
	if major > DefaultMajor() {
		return "", fmt.Errorf("PostgreSQL %d is not supported for dumps; supported: up to %d", major, DefaultMajor())
	}
	image, _ := CurrentImage(DefaultMajor())
	return image, nil
}

func (s *Service) toolClient(ctx context.Context, r db.PgInstance) (*client.Client, error) {
	if r.Kind == KindManaged {
		return s.client(ctx, r)
	}
	rt, err := s.pickRuntime(ctx, "")
	if err != nil {
		return nil, errors.New("dumps of external servers need Docker to run the client tools")
	}
	return engine.APIOf(rt)
}

type logWriter struct{ w io.Writer }

func (l logWriter) Logf(format string, args ...any) { fmt.Fprintf(l.w, format+"\n", args...) }
func (l logWriter) Write(p []byte) (int, error)     { return l.w.Write(p) }

func execIn(ctx context.Context, cli *client.Client, name string, cmd, env []string, out io.Writer) error {
	return execTo(ctx, cli, name, cmd, env, out, out)
}

func execTo(ctx context.Context, cli *client.Client, name string, cmd, env []string, stdout, stderr io.Writer) error {
	code, err := engine.ExecStream(ctx, cli, name, engine.ExecOptions{Cmd: cmd, Env: env, User: "postgres", Stdout: stdout, Stderr: stderr})
	if err != nil && !errors.Is(err, engine.ErrOutput) {
		return err
	}
	if code != 0 {
		return &ToolError{Tool: cmd[0], Code: code}
	}
	return nil
}

func runOnce(ctx context.Context, cli *client.Client, image string, cmd, env []string, dir string, stdout, stderr io.Writer) error {
	cfg := &container.Config{Image: image, Cmd: cmd, Env: env, User: "postgres", Labels: map[string]string{labelSystem: "true", labelComp: "postgres-tool"}}
	hc := &container.HostConfig{NetworkMode: "host", Mounts: []mount.Mount{{Type: mount.TypeBind, Source: dir, Target: "/dumps"}}, LogConfig: container.LogConfig{Type: "none"}}
	res, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc})
	if err != nil {
		return err
	}
	defer func() {
		engine.ForceRemove(ctx, cli, res.ID, true)
	}()
	att, err := cli.ContainerAttach(ctx, res.ID, client.ContainerAttachOptions{Stream: true, Stdout: true, Stderr: true})
	if err != nil {
		return err
	}
	defer att.Close()
	defer context.AfterFunc(ctx, att.Close)()
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return err
	}
	if _, err := stdcopy.StdCopy(stdout, stderr, att.Reader); err != nil {
		return cmp.Or(ctx.Err(), fmt.Errorf("read the output of %s: %w", cmd[0], err))
	}
	code, err := waitExit(ctx, cli, res.ID)
	if err == nil && code != 0 {
		return &ToolError{Tool: cmd[0], Code: int(code)}
	}
	return err
}

func followContainer(ctx context.Context, cli *client.Client, id string, stdout, stderr io.Writer) (int64, error) {
	logs, err := cli.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return 0, err
	}
	defer logs.Close()
	_, _ = stdcopy.StdCopy(stdout, stderr, logs)
	return waitExit(ctx, cli, id)
}

type ToolError struct {
	Tool string
	Code int
}

func (e *ToolError) Error() string { return fmt.Sprintf("%s exited with status %d", e.Tool, e.Code) }

func waitExit(ctx context.Context, cli *client.Client, id string) (int64, error) {
	wait := cli.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case r := <-wait.Result:
		return r.StatusCode, nil
	case err := <-wait.Error:
		return 0, err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
