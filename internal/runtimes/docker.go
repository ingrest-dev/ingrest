package runtimes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

var (
	dockerOfficial  = []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin", "docker-ce-rootless-extras", "docker-model-plugin"}
	dockerDistroApt = []string{"docker.io", "docker-cli", "docker-buildx", "docker-compose", "docker-compose-v2", "docker-doc", "podman-docker", "containerd", "runc"}
	dockerDistroDnf = []string{"docker", "docker-client", "docker-client-latest", "docker-common", "docker-latest", "docker-latest-logrotate", "docker-logrotate", "docker-engine", "podman-docker", "moby-engine"}
)

func DockerPackages() []string { return slices.Clone(dockerOfficial) }

func (s *Service) dockerItem(ctx context.Context, o OSInfo, l latest, up map[string]string) RuntimeInstall {
	it := RuntimeInstall{Kind: Docker}
	fam := o.Family()
	pkgs := s.installed(ctx, fam, "docker-ce", "docker.io", "moby-engine", "docker")
	if p, ok := firstOf(pkgs, "docker-ce"); ok {
		it.Installed, it.Source, it.Package, it.Version = true, SourceOfficial, p.Name, CleanVersion(p.Version)
	} else if p, ok := firstOf(pkgs, "docker.io", "moby-engine", "docker"); ok {
		it.Installed, it.Source, it.Package, it.Version = true, SourceDistro, p.Name, CleanVersion(p.Version)
	} else if s.d.Host.LookPath("dockerd") {
		it.Installed, it.Source, it.Version = true, SourceOther, s.binaryVersion(ctx, "dockerd")
	}
	if !o.DockerScript() {
		it.Reason = "unsupported_os"
		return it
	}
	it.Method = SourceOfficial
	it.Latest = l.Docker
	switch {
	case !it.Installed:
		it.Action = ActionInstall
	case it.Source == SourceOther:
		it.Reason = "unmanaged"
	case it.Source == SourceDistro:
		it.Action = ActionSwitch
	default:
		if v, ok := up["docker-ce"]; ok && compareVersions(CleanVersion(v), it.Latest) > 0 {
			it.Latest = CleanVersion(v)
		}
		if compareVersions(it.Latest, it.Version) > 0 {
			it.Action = ActionUpdate
		} else {
			it.Latest = ""
		}
	}
	return it
}

func names(pkgs []pkg) []string {
	out := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		out = append(out, p.Name)
	}
	return out
}

const dockerNuke = "/var/lib/docker/nuke-graph-directory.sh"

const dockerDefaults = "{\n  \"log-opts\": {\"max-size\": \"10m\", \"max-file\": \"3\"}\n}\n"

func (s *Service) installDocker(ctx context.Context, w io.Writer, want string) error {
	o := s.OS()
	fam := o.Family()
	if !o.DockerScript() {
		return fmt.Errorf("%w: get.docker.com does not support %s", ErrUnsupported, o.ID)
	}
	it := s.dockerItem(ctx, o, latest{}, nil)
	if it.Source == SourceOther {
		return fmt.Errorf("%w: docker is installed outside the package manager", ErrUnsupported)
	}
	if it.Source == SourceOfficial {
		return s.updateDocker(ctx, w, fam, want)
	}
	fmt.Fprintf(w, "Downloading %s\n", s.dockerScript)
	script, err := s.get(ctx, s.dockerScript, 1<<20)
	if err != nil {
		return err
	}
	var steps []string
	switch fam {
	case FamilyApt:
		distro := names(s.installed(ctx, fam, dockerDistroApt...))
		if len(distro) > 0 {
			fmt.Fprintf(w, "Removing distribution packages: %v (images, containers and volumes in /var/lib/docker are kept)\n", distro)
			steps = append(steps, "apt-get -o Dpkg::Use-Pty=0 remove -y -q "+strings.Join(distro, " "))
		}
		steps = append(steps, "rm -f "+dockerNuke)
	case FamilyDnf:
		distro := names(s.installed(ctx, fam, dockerDistroDnf...))
		if len(distro) > 0 {
			fmt.Fprintf(w, "Removing distribution packages: %v\n", distro)
			steps = append(steps, "dnf remove -y "+strings.Join(distro, " "))
		}
	}
	if file := s.DaemonFile(ctx); !s.exists(file) {
		if err := writeConfig(s.path(file), []byte(dockerDefaults), publicFile); err != nil {
			return err
		}
		fmt.Fprintf(w, "Wrote %s (container logs limited to 3 files of 10 MB)\n", file)
	}
	if err := s.settleLive(ctx, w); err != nil {
		return err
	}
	f, err := os.CreateTemp("", "get-docker-*.sh")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(script); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := s.d.Host.RunUnit(ctx, w, "sh", "-c", strings.Join(append(steps, "sh "+f.Name()), " && ")); err != nil {
		return err
	}
	return s.startDocker(ctx, w)
}

var ErrNotApproved = errors.New("the package manager now offers a newer Docker version than the approved one; the next check offers it")

func (s *Service) candidate(ctx context.Context, fam Family) (string, bool) {
	if fam == FamilyDnf {
		out, err := s.d.Host.Output(ctx, "dnf", "-q", "repoquery", "--refresh", "--upgrades", "--latest-limit", "1", "--qf", "%{version}\n", "docker-ce")
		v := strings.TrimSpace(string(out))
		return CleanVersion(v), err == nil && v == ""
	}
	out, _ := s.d.Host.Output(ctx, "apt-cache", "policy", "docker-ce")
	for line := range strings.Lines(string(out)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Candidate:"); ok {
			return CleanVersion(strings.TrimSpace(v)), false
		}
	}
	return "", false
}

func (s *Service) updateDocker(ctx context.Context, w io.Writer, fam Family, want string) error {
	before := s.installed(ctx, fam, dockerOfficial...)
	have := names(before)
	if len(have) == 0 {
		return errors.New("docker-ce is not installed")
	}
	if fam == FamilyApt {
		s.dropDockerNuke(w)
	}
	err := s.settleLive(ctx, w)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Updating %v; running containers restart with the daemon\n", have)
	switch fam {
	case FamilyApt:
		if err = s.d.Host.RunUnit(ctx, w, "apt-get", "-o", "Dpkg::Use-Pty=0", "update", "-q"); err == nil {
			if err = s.approved(ctx, fam, want); err == nil {
				err = s.d.Host.RunUnit(ctx, w, "apt-get", append([]string{"-o", "Dpkg::Use-Pty=0", "install", "-y", "-q", "--only-upgrade"}, have...)...)
			}
		}
	case FamilyDnf:
		if err = s.approved(ctx, fam, want); err == nil {
			err = s.d.Host.RunUnit(ctx, w, "dnf", append([]string{"upgrade", "-y", "--refresh"}, have...)...)
		}
	}
	if err != nil {
		return err
	}
	changed := !slices.Equal(before, s.installed(ctx, fam, dockerOfficial...))
	err = s.startDocker(ctx, w)
	if changed {
		s.restartUserDaemons(ctx, w)
	} else {
		fmt.Fprintln(w, "No Docker package changed; rootless daemons keep running")
	}
	return err
}

func (s *Service) dropDockerNuke(w io.Writer) {
	if err := os.Remove(s.path(dockerNuke)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(w, "Warning: %s was not removed; purging docker.io would delete /var/lib/docker: %v\n", dockerNuke, err)
	}
}

func (s *Service) approved(ctx context.Context, fam Family, want string) error {
	if want == "" {
		return nil
	}
	got, none := s.candidate(ctx, fam)
	if none {
		return nil
	}
	if got == "" || compareVersions(got, want) > 0 {
		return fmt.Errorf("%w: approved %s, offered %q", ErrNotApproved, want, got)
	}
	return nil
}

func (s *Service) restartUserDaemons(ctx context.Context, w io.Writer) {
	for _, name := range s.d.RootlessUsers(ctx) {
		if err := s.d.Host.Run(ctx, io.Discard, "systemctl", "--user", "-M", name+"@", "try-restart", "docker.service"); err != nil {
			fmt.Fprintf(w, "Warning: rootless Docker of %s did not restart: %v\n", name, err)
			continue
		}
		fmt.Fprintf(w, "Restarted rootless Docker of %s\n", name)
	}
}

type fileAccess struct {
	mode     os.FileMode
	uid, gid int
}

var (
	publicFile = fileAccess{mode: 0o644, uid: -1, gid: -1}
	rootFile   = fileAccess{mode: 0o600, uid: -1, gid: -1}
)

func accessOf(path string) fileAccess {
	fi, err := os.Stat(path)
	if err != nil {
		return publicFile
	}
	a := fileAccess{mode: fi.Mode().Perm() &^ 0o022, uid: -1, gid: -1}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		a.uid, a.gid = int(st.Uid), int(st.Gid)
	}
	return a
}

func writeConfig(path string, data []byte, access fileAccess) error {
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec
			return err
		}
	}
	return fsutil.WriteFileOwned(path, data, access.mode, access.uid, access.gid)
}

func (s *Service) startDocker(ctx context.Context, w io.Writer) error {
	l := s.d.Layout(ctx)
	units := []string{"enable", "--now", "docker.socket", "docker.service"}
	args := []string{"version", "--format", "Docker {{.Server.Version}} (API {{.Server.APIVersion}}) is running"}
	if l.Source != "" && l.Source != engine.SourceDefault {
		units = []string{"enable", "--now", "docker.service"}
		args = append([]string{"-H", "unix://" + l.Sockets[0]}, args...)
	}
	if err := s.d.Host.Run(ctx, w, "systemctl", units...); err != nil {
		return err
	}
	return s.d.Host.Run(ctx, w, "docker", args...)
}

func (s *Service) ensureAppArmor(ctx context.Context, w io.Writer) {
	if s.OS().Family() != FamilyApt || s.exists("/usr/sbin/apparmor_parser") || s.exists("/sbin/apparmor_parser") {
		return
	}
	on, _ := os.ReadFile(s.path("/sys/module/apparmor/parameters/enabled"))
	if strings.TrimSpace(string(on)) != "Y" || !s.exists("/sys/kernel/security/apparmor") {
		return
	}
	fmt.Fprintln(w, "Installing apparmor for the web server kernel rules")
	if err := s.d.Host.RunUnit(ctx, w, "apt-get", "-o", "Dpkg::Use-Pty=0", "install", "-y", "-q", "apparmor"); err != nil {
		fmt.Fprintf(w, "warning: apparmor was not installed, the web server runs without kernel rules: %v\n", err)
	}
}
