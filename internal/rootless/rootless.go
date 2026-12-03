package rootless

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostsys"
	"github.com/ingrest-dev/ingrest/internal/osuser"
	"github.com/ingrest-dev/ingrest/internal/runtimes"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	portStartPath = "/proc/sys/net/ipv4/ip_unprivileged_port_start"
	portSysctl    = "/etc/sysctl.d/60-ingrest-unprivileged-ports.conf"
	moduleConf    = "/etc/modules-load.d/ingrest-rootless.conf"
	bridgeSysctl  = "/proc/sys/net/bridge/bridge-nf-call-iptables"
	setupTool     = "dockerd-rootless-setuptool.sh"
	setupPackage  = "docker-ce-rootless-extras"
	userUnit      = ".config/systemd/user/docker.service"
	subIDCount    = 65536
	subIDFloor    = 100000
	minUserUID    = 1000
	dbusSocket    = "/usr/lib/systemd/user/dbus.socket"
	disableLimit  = 3 * time.Minute

	daemonConf  = "{\n  \"userland-proxy\": false,\n  \"log-opts\": {\"max-size\": \"10m\", \"max-file\": \"3\"}\n}\n"
	managerConf = "[Service]\nRestart=on-failure\nRestartSec=5\nOOMScoreAdjust=-100\nDelegate=cpu cpuset io memory pids\n"
)

var (
	ErrUnavailable = errors.New("rootless Docker tools are not installed: install Docker from the official packages")
	ErrNotFound    = errors.New("not found")

	userNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	ansiRe     = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	tools      = map[string]string{"newuidmap": "uidmap", "slirp4netns": "slirp4netns", "iptables": "iptables"}
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

type CmdError struct{ Msg string }

func (e *CmdError) Error() string { return e.Msg }

type Account osuser.Account

func (a *Account) runtimeDir() string { return "/run/user/" + strconv.FormatUint(uint64(a.UID), 10) }

func (a *Account) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	rd := a.runtimeDir()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: a.UID, Gid: a.GID}}
	cmd.Dir = a.Home
	cmd.Env = []string{"HOME=" + a.Home, "USER=" + a.Name, "LOGNAME=" + a.Name, "XDG_RUNTIME_DIR=" + rd, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + rd + "/bus", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	return cmd
}

func (a *Account) scope() []string { return []string{"--user", "-M", a.Name + "@"} }

type RootlessUser struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	UID        int       `json:"uid"`
	Home       string    `json:"home"`
	Runtime    string    `json:"runtime" doc:"Runtime name in the containers and stacks API"`
	Created    bool      `json:"created" doc:"The account was created by the panel"`
	Linger     bool      `json:"linger"`
	Socket     string    `json:"socket"`
	Active     bool      `json:"active" doc:"The API socket answers"`
	SubUIDs    string    `json:"subuids" doc:"start:count from /etc/subuid"`
	Version    string    `json:"version,omitempty"`
	Containers int       `json:"containers"`
	Running    int       `json:"running"`
	Error      string    `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type RootlessCandidate struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
	Home string `json:"home"`
}

type RootlessStatus struct {
	Available  bool                `json:"available" doc:"The rootless Docker setup tool is installed"`
	Missing    []string            `json:"missing" doc:"Packages installed when rootless Docker is enabled"`
	PortStart  int                 `json:"port_start" doc:"net.ipv4.ip_unprivileged_port_start: the lowest port any user may bind"`
	Users      []RootlessUser      `json:"users"`
	Candidates []RootlessCandidate `json:"candidates" doc:"Regular accounts without rootless Docker"`
}

type RootlessInput struct {
	Name   string `json:"name" minLength:"1" maxLength:"32" doc:"Account name"`
	Create bool   `json:"create,omitempty" doc:"Create the account when it does not exist (home directory, no login shell)"`
}

type Rootless struct {
	st       *store.Store
	engines  Engines
	onChange func(op, target string)
	sem      chan struct{}
	etc      string
	lingers  string
	portLive string
	portConf string
	stop     func(ctx context.Context, acc *Account) error
	daemon   func(ctx context.Context, acc *Account, action string) error
	boot     func() string
	drift    *drift.Board
}

type Engines interface {
	ByName(ctx context.Context, name string) (engine.Runtime, error)
}

func New(st *store.Store, engines Engines, onChange func(op, target string)) *Rootless {
	return &Rootless{st: st, engines: engines, onChange: onChange, sem: make(chan struct{}, 1), etc: "/etc", lingers: "/var/lib/systemd/linger", portLive: portStartPath, portConf: portSysctl, stop: stopDaemon, daemon: controlDaemon, boot: hostsys.BootID}
}

func (r *Rootless) lock(ctx context.Context) error {
	select {
	case r.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Rootless) unlock() { <-r.sem }

func (r *Rootless) SetDrift(b *drift.Board) { r.drift = b }

func (r *Rootless) changed(op, target string) {
	if r.onChange != nil {
		r.onChange(op, target)
	}
}

func lookupAccount(name string) (*Account, error) {
	a, err := osuser.Lookup(name)
	if err != nil {
		return nil, err
	}
	acc := Account(a)
	return &acc, nil
}

func (r *Rootless) Sockets(ctx context.Context) []string {
	rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, engine.UserSocket(int(row.Uid)))
	}
	return out
}

func (r *Rootless) Names(ctx context.Context) []string {
	rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Username)
	}
	return out
}

func available(ctx context.Context) bool {
	if _, err := exec.LookPath(setupTool); err == nil {
		return true
	}
	out, err := exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${Status}", "docker-ce").Output()
	return err == nil && strings.HasSuffix(string(out), "ok installed")
}

func missing() []string {
	out := []string{}
	if _, err := exec.LookPath(setupTool); err != nil {
		out = append(out, setupPackage)
	}
	for bin, pkg := range tools {
		if _, err := exec.LookPath(bin); err != nil {
			out = append(out, pkg)
		}
	}
	if _, err := os.Stat(dbusSocket); err != nil {
		out = append(out, "dbus-user-session")
	}
	slices.Sort(out)
	return out
}

func (r *Rootless) Status(ctx context.Context) (*RootlessStatus, error) {
	out := &RootlessStatus{Available: available(ctx), Missing: missing(), PortStart: portStart(), Users: []RootlessUser{}, Candidates: []RootlessCandidate{}}
	rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	enabled := map[string]bool{}
	subs := readSubIDs(filepath.Join(r.etc, "subuid"))
	for _, row := range rows {
		enabled[row.Username] = true
		out.Users = append(out.Users, r.describe(ctx, row, subs))
	}
	for _, c := range r.accounts() {
		if !enabled[c.Name] {
			out.Candidates = append(out.Candidates, c)
		}
	}
	return out, nil
}

func (r *Rootless) describe(ctx context.Context, row db.RootlessUser, subs []subID) RootlessUser {
	u := RootlessUser{ID: row.ID, Name: row.Username, UID: int(row.Uid), Runtime: engine.RuntimeName(engine.Docker, row.Username), Created: row.Created == 1, CreatedAt: row.CreatedAt, Socket: engine.UserSocket(int(row.Uid))}
	acc, err := lookupAccount(row.Username)
	if err != nil {
		u.Error = "account not found: " + err.Error()
		return u
	}
	u.Home = acc.Home
	if int(acc.UID) != u.UID {
		u.Error = fmt.Sprintf("uid changed from %d to %d; disable and enable rootless Docker again", u.UID, acc.UID)
	}
	_, err = os.Stat(filepath.Join(r.lingers, row.Username))
	u.Linger = err == nil
	for _, s := range subs {
		if s.owner == row.Username || s.owner == strconv.Itoa(u.UID) {
			u.SubUIDs = fmt.Sprintf("%d:%d", s.start, s.count)
			break
		}
	}
	info, err := r.info(ctx, u.Runtime)
	if err != nil {
		if u.Error == "" {
			u.Error = err.Error()
		}
		return u
	}
	u.Active, u.Version = true, info.Version
	u.Containers, u.Running = info.Containers, info.ContainersRunning
	return u
}

func (r *Rootless) info(ctx context.Context, runtime string) (engine.Info, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rt, err := r.engines.ByName(ctx, runtime)
	if err != nil {
		return engine.Info{}, errors.New("the rootless Docker daemon is not answering")
	}
	return rt.Info(ctx)
}

func alive(ctx context.Context, socket string) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{DialContext: engine.DialSocket(socket)}}
	defer c.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://d/_ping", nil)
	if err != nil {
		return false
	}
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK
}

func (r *Rootless) accounts() []RootlessCandidate {
	f, err := os.Open(filepath.Join(r.etc, "passwd"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []RootlessCandidate
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 7 {
			continue
		}
		uid, err := strconv.Atoi(parts[2])
		if err != nil || uid < minUserUID || uid >= 65534 || !userNameRe.MatchString(parts[0]) {
			continue
		}
		out = append(out, RootlessCandidate{Name: parts[0], UID: uid, Home: parts[5]})
	}
	return out
}

type subID struct {
	owner        string
	start, count int
}

func readSubIDs(path string) []subID {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []subID
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.Split(strings.TrimSpace(line), ":")
		if len(parts) != 3 {
			continue
		}
		start, err1 := strconv.Atoi(parts[1])
		count, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || count <= 0 {
			continue
		}
		out = append(out, subID{owner: parts[0], start: start, count: count})
	}
	return out
}

func hasSubID(list []subID, name string, uid uint32) bool {
	return slices.ContainsFunc(list, func(s subID) bool {
		return (s.owner == name || s.owner == strconv.FormatUint(uint64(uid), 10)) && s.count >= subIDCount
	})
}

func nextSubID(lists ...[]subID) int {
	next := subIDFloor
	for _, list := range lists {
		for _, s := range list {
			next = max(next, s.start+s.count)
		}
	}
	return next
}

func portStart() int {
	b, err := os.ReadFile(portStartPath)
	if err != nil {
		return 1024
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 1024
	}
	return n
}

func lastLine(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(ansiRe.ReplaceAllString(out, "")), "\n")
	for _, l := range slices.Backward(lines) {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return err.Error()
}

func exitErr(name string, args []string, out []byte, err error) error {
	return &CmdError{Msg: fmt.Sprintf("%s %s: %s", name, strings.Join(args[:min(2, len(args))], " "), lastLine(string(out), err))}
}

func run(ctx context.Context, name string, args ...string) error {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		return exitErr(name, args, buf.Bytes(), err)
	}
	return nil
}

func runAs(ctx context.Context, acc *Account, stdin string, name string, args ...string) error {
	var buf bytes.Buffer
	cmd := acc.command(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		slog.Warn("rootless docker command failed", "user", acc.Name, "cmd", name, "output", buf.String())
		return exitErr(name, args, buf.Bytes(), err)
	}
	return nil
}

func waitFor(ctx context.Context, ready func() bool, what string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for !ready() {
		if time.Now().After(deadline) {
			return &CmdError{Msg: fmt.Sprintf("%s did not appear within %s", what, timeout)}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

func ensurePackages(ctx context.Context, w io.Writer) error {
	need := missing()
	if len(need) == 0 {
		return nil
	}
	if _, err := exec.LookPath("apt-get"); err != nil {
		return invalid("name", "install these packages first: %s", strings.Join(need, ", "))
	}
	fmt.Fprintf(w, "Installing %s\n", strings.Join(need, ", "))
	host := runtimes.OSHost{}
	if err := host.RunUnit(ctx, w, "apt-get", "-o", "Dpkg::Use-Pty=0", "update", "-q"); err != nil {
		return err
	}
	return host.RunUnit(ctx, w, "apt-get", append([]string{"-o", "Dpkg::Use-Pty=0", "install", "-y", "-q"}, need...)...)
}

func (r *Rootless) Check(ctx context.Context, in RootlessInput) error {
	if !userNameRe.MatchString(in.Name) {
		return invalid("name", "use lowercase letters, digits, - and _, starting with a letter")
	}
	if !available(ctx) {
		return ErrUnavailable
	}
	if _, err := r.st.Q.GetRootlessUserByName(ctx, db.GetRootlessUserByNameParams{NodeID: store.LocalNode, Username: in.Name}); err == nil {
		return invalid("name", "rootless Docker is already enabled for %s", in.Name)
	}
	acc, err := lookupAccount(in.Name)
	if err != nil {
		var unknown user.UnknownUserError
		if !errors.As(err, &unknown) {
			return err
		}
		if !in.Create {
			return invalid("name", "user %s does not exist", in.Name)
		}
		return nil
	}
	if acc.UID < minUserUID || acc.UID >= 65534 {
		return invalid("name", "%s is a system account (uid %d); use a regular user", in.Name, acc.UID)
	}
	if fi, err := os.Stat(acc.Home); err != nil || !fi.IsDir() || !filepath.IsAbs(acc.Home) {
		return invalid("name", "home directory %s does not exist", acc.Home)
	}
	return nil
}

func (r *Rootless) Enable(ctx context.Context, in RootlessInput, w io.Writer) (err error) {
	if err := r.lock(ctx); err != nil {
		return err
	}
	defer r.unlock()
	if err := r.Check(ctx, in); err != nil {
		return err
	}
	if err := ensurePackages(ctx, w); err != nil {
		return err
	}
	created := false
	if _, err := lookupAccount(in.Name); err != nil {
		if err := run(ctx, "useradd", "--create-home", "--shell", "/usr/sbin/nologin", "--user-group", in.Name); err != nil {
			return err
		}
		created = true
		fmt.Fprintf(w, "Created account %s\n", in.Name)
	}
	acc, err := lookupAccount(in.Name)
	if err != nil {
		return err
	}
	_, lingerErr := os.Stat(filepath.Join(r.lingers, acc.Name))
	_, dropInErr := os.Stat(r.managerDropIn(acc.UID))
	_, unitErr := os.Stat(filepath.Join(acc.Home, userUnit))
	defer func() {
		if err != nil {
			r.rollback(ctx, acc, rollbackState{account: created, linger: lingerErr != nil, dropIn: dropInErr != nil, daemon: unitErr != nil}, w)
		}
	}()
	if err := r.ensureSubIDs(ctx, acc); err != nil {
		return err
	}
	if err := run(ctx, "loginctl", "enable-linger", acc.Name); err != nil {
		return err
	}
	fmt.Fprintf(w, "Starting the Docker daemon of %s\n", acc.Name)
	if err := r.ensureManager(ctx, acc, true); err != nil {
		return err
	}
	row := db.InsertRootlessUserParams{ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Username: acc.Name, Uid: int64(acc.UID), CreatedAt: store.Now()}
	if created {
		row.Created = 1
	}
	if err := r.st.Q.InsertRootlessUser(ctx, row); err != nil {
		return err
	}
	r.changed("enableRootless", acc.Name)
	fmt.Fprintf(w, "Rootless Docker is on: runtime %s\n", engine.RuntimeName(engine.Docker, acc.Name))
	return nil
}

type rollbackState struct {
	account, linger, dropIn, daemon bool
}

func (r *Rootless) rollback(ctx context.Context, acc *Account, st rollbackState, w io.Writer) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	fmt.Fprintln(w, "Rolling back")
	note := func(err error) {
		if err != nil {
			fmt.Fprintf(w, "Rollback: %v\n", err)
		}
	}
	if st.daemon {
		note(r.stop(ctx, acc))
	}
	if st.linger {
		note(run(ctx, "loginctl", "disable-linger", acc.Name))
	}
	if st.dropIn {
		note(r.removeDropIn(ctx, acc))
	}
	if rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode); err == nil && len(rows) == 0 {
		_ = os.Remove(moduleConf)
	}
	if st.account {
		note(run(ctx, "systemctl", "stop", fmt.Sprintf("user@%d.service", acc.UID)))
		note(run(ctx, "userdel", "--remove", acc.Name))
	}
}

func stopDaemon(ctx context.Context, acc *Account) error {
	err := runAs(ctx, acc, "", setupTool, "uninstall")
	if err == nil {
		return nil
	}
	if run(ctx, "systemctl", append(acc.scope(), "disable", "--now", "docker.service")...) != nil && alive(ctx, engine.UserSocket(int(acc.UID))) {
		return err
	}
	return nil
}

func (r *Rootless) removeDropIn(ctx context.Context, acc *Account) error {
	p := r.managerDropIn(acc.UID)
	if err := os.Remove(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	_ = os.Remove(filepath.Dir(p))
	return run(ctx, "systemctl", "daemon-reload")
}

func (r *Rootless) managerDropIn(uid uint32) string {
	return filepath.Join(r.etc, "systemd", "system", fmt.Sprintf("user@%d.service.d", uid), "50-ingrest.conf")
}

func writeDropIn(path, conf string) (bool, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec
		return false, err
	}
	changed, err := fsutil.WriteIfChanged(path, []byte(conf), 0o644)
	if err == nil && !changed {
		err = os.Chmod(path, 0o644) //nolint:gosec
	}
	return changed, err
}

func ensureModule(ctx context.Context) error {
	if _, err := os.Stat(bridgeSysctl); err != nil {
		if err := run(ctx, "modprobe", "br_netfilter"); err != nil {
			slog.Warn("rootless docker: br_netfilter is not loaded", "err", err)
		}
	}
	return writeModuleConf(moduleConf)
}

func writeModuleConf(path string) error {
	const line = "br_netfilter\n"
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm() == 0o644 {
		if cur, err := os.ReadFile(path); err == nil && string(cur) == line {
			return nil
		}
	}
	return fsutil.WriteFileAtomic(path, []byte(line), 0o644)
}

func (r *Rootless) ensureManager(ctx context.Context, acc *Account, fresh bool) error {
	if err := ensureModule(ctx); err != nil {
		return err
	}
	action := "start"
	changed, err := writeDropIn(r.managerDropIn(acc.UID), managerConf)
	if err != nil {
		return err
	}
	if changed {
		if err := run(ctx, "systemctl", "daemon-reload"); err != nil {
			return err
		}
		if fresh {
			action = "restart"
		}
	}
	if err := run(ctx, "systemctl", action, fmt.Sprintf("user@%d.service", acc.UID)); err != nil {
		return err
	}
	bus := filepath.Join(acc.runtimeDir(), "bus")
	if err := waitFor(ctx, func() bool { _, err := os.Stat(bus); return err == nil }, bus, 20*time.Second); err != nil {
		return fmt.Errorf("user manager: %w", err)
	}
	return ensureDaemon(ctx, acc)
}

func ensureDaemon(ctx context.Context, acc *Account) error {
	script := `dir="$HOME/.config/docker"; mkdir -p "$dir" && { [ -e "$dir/daemon.json" ] || cat > "$dir/daemon.json"; }`
	if err := runAs(ctx, acc, daemonConf, "sh", "-c", script); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(acc.Home, userUnit)); err != nil {
		if err := runAs(ctx, acc, "", setupTool, "install"); err != nil {
			return err
		}
	} else {
		_ = run(ctx, "systemctl", append(acc.scope(), "reset-failed", "docker.service")...)
		if err := run(ctx, "systemctl", append(acc.scope(), "enable", "--now", "docker.service")...); err != nil {
			return err
		}
	}
	socket := engine.UserSocket(int(acc.UID))
	return waitFor(ctx, func() bool { return alive(ctx, socket) }, socket, 30*time.Second)
}

const repairEvery = 2 * time.Minute

func (r *Rootless) Repair(ctx context.Context) {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return
	}
	t := time.NewTicker(repairEvery)
	defer t.Stop()
	r.repair(ctx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.repair(ctx, false)
		}
	}
}

func (r *Rootless) repair(ctx context.Context, full bool) {
	rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode)
	if err != nil {
		return
	}
	for _, row := range rows {
		if r.lock(ctx) != nil {
			return
		}
		r.repairUser(ctx, row.ID, full)
		r.unlock()
	}
}

func (r *Rootless) repairUser(ctx context.Context, id string, full bool) {
	row, err := r.st.Q.GetRootlessUser(ctx, id)
	if err != nil {
		return
	}
	acc, err := lookupAccount(row.Username)
	if err != nil || int64(acc.UID) != row.Uid {
		return
	}
	if _, err := os.Stat(filepath.Join(r.lingers, acc.Name)); errors.Is(err, fs.ErrNotExist) {
		slog.Warn("rootless docker: lingering was turned off outside the panel", "user", acc.Name)
		if err := run(ctx, "loginctl", "enable-linger", acc.Name); err != nil {
			slog.Warn("repair rootless docker", "user", acc.Name, "err", err)
			return
		}
		r.drift.Note(drift.Item{Key: "rootless." + acc.Name, Code: "rootless_linger", Args: []string{acc.Name}, Link: "/settings#users"}, time.Hour)
		full = true
	}
	if !full && alive(ctx, engine.UserSocket(int(acc.UID))) {
		return
	}
	if r.keptStopped(ctx, acc.Name) {
		return
	}
	if err := r.ensureManager(ctx, acc, false); err != nil {
		slog.Warn("repair rootless docker", "user", acc.Name, "err", err)
	}
}

func (r *Rootless) ensureSubIDs(ctx context.Context, acc *Account) error {
	uids := readSubIDs(filepath.Join(r.etc, "subuid"))
	gids := readSubIDs(filepath.Join(r.etc, "subgid"))
	var args []string
	if !hasSubID(uids, acc.Name, acc.UID) || !hasSubID(gids, acc.Name, acc.UID) {
		start := nextSubID(uids, gids)
		rng := fmt.Sprintf("%d-%d", start, start+subIDCount-1)
		if !hasSubID(uids, acc.Name, acc.UID) {
			args = append(args, "--add-subuids", rng)
		}
		if !hasSubID(gids, acc.Name, acc.UID) {
			args = append(args, "--add-subgids", rng)
		}
	}
	if len(args) == 0 {
		return nil
	}
	return run(ctx, "usermod", append(args, acc.Name)...)
}

func (r *Rootless) Disable(ctx context.Context, id string) (string, error) {
	if err := r.lock(ctx); err != nil {
		return "", err
	}
	defer r.unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), disableLimit)
	defer cancel()
	row, err := r.st.Q.GetRootlessUser(ctx, id)
	if row, err = store.LocalRow(row, row.NodeID, err, ErrNotFound); err != nil {
		return "", err
	}
	if acc, err := lookupAccount(row.Username); err == nil && int64(acc.UID) == row.Uid {
		if err := r.stop(ctx, acc); err != nil {
			return "", err
		}
		if err := run(ctx, "loginctl", "disable-linger", acc.Name); err != nil {
			return "", err
		}
		if err := r.removeDropIn(ctx, acc); err != nil {
			return "", err
		}
	}
	if err := r.st.Q.DeleteRootlessUser(ctx, row.ID); err != nil {
		return "", err
	}
	if rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode); err == nil && len(rows) == 0 {
		_ = os.Remove(moduleConf)
	}
	r.changed("disableRootless", row.Username)
	return row.Username, nil
}

func (r *Rootless) SetPortStart(start int) error {
	if start < 0 || start > 1024 {
		return invalid("start", "use a port between 0 and 1024")
	}
	tmp := r.portConf + ".tmp"
	if err := os.WriteFile(tmp, []byte("net.ipv4.ip_unprivileged_port_start = "+strconv.Itoa(start)+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := os.WriteFile(r.portLive, []byte(strconv.Itoa(start)+"\n"), 0o600); err != nil {
		return err
	}
	var err error
	if start == 1024 {
		err = removeIfPresent(r.portConf)
	} else {
		err = os.Rename(tmp, r.portConf)
	}
	if err != nil {
		return err
	}
	r.changed("rootlessPorts", strconv.Itoa(start))
	return nil
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
