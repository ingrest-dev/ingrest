package terminal

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/sshd"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var (
	ErrUserNotFound = errors.New("terminal user not found")
	ErrUserListed   = errors.New("this user is already in the list")
	ErrUserGone     = errors.New("this user no longer exists on the host or cannot log in")

	nameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

const (
	StateOK       = "ok"
	StateMissing  = "missing"
	StateReplaced = "replaced"
	StateNoLogin  = "no_login"

	driftPrefix = "terminal."
	driftSep    = ":"
	driftLink   = "/terminal#users"
	driftNote   = time.Hour
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(sshd.ErrInvalid, field, format, args...)
}

type TermUser struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	UID       int       `json:"uid"`
	Home      string    `json:"home"`
	Shell     string    `json:"shell"`
	Sudo      bool      `json:"sudo" doc:"Member of the sudo group (sudo or wheel by distro)"`
	Password  bool      `json:"password" doc:"Has a usable password"`
	Keys      int       `json:"keys" doc:"Authorized SSH keys"`
	Created   bool      `json:"created" doc:"Created by the panel"`
	State     string    `json:"state" enum:"ok,missing,replaced,no_login" doc:"missing: removed from the host; replaced: same name with another uid; no_login: the shell no longer allows a login"`
	CreatedAt time.Time `json:"created_at"`
}

type TermCandidate struct {
	Name     string `json:"name"`
	UID      int    `json:"uid"`
	Home     string `json:"home"`
	Shell    string `json:"shell"`
	Sudo     bool   `json:"sudo"`
	Password bool   `json:"password"`
	Keys     int    `json:"keys"`
}

type TermUserCreate struct {
	Name     string `json:"name" minLength:"1" maxLength:"32" doc:"Lowercase letters, digits, - and _"`
	Login    string `json:"login" enum:"password,key" doc:"How the user logs in over SSH"`
	Password string `json:"password,omitempty" maxLength:"256" doc:"Required for password login and for sudo, which asks for it"`
	Key      string `json:"key,omitempty" maxLength:"16384" doc:"Public key for key login; empty generates a key pair"`
	Shell    string `json:"shell,omitempty" maxLength:"128" doc:"Login shell from /etc/shells; empty uses the default"`
	Home     string `json:"home,omitempty" maxLength:"4096" doc:"Home directory; empty uses /home/<name>"`
	Sudo     bool   `json:"sudo" doc:"Add to the sudo group"`
}

type TermSettings struct {
	RootShell bool `json:"root_shell" doc:"Allow a shell as the panel user (root); off by default"`
}

const rootShellKey = "terminal.root_shell"

type TermUserConnect struct {
	Name string `json:"name" minLength:"1" maxLength:"32" doc:"User name from listTerminalCandidates"`
	Sudo bool   `json:"sudo" doc:"Add to the sudo group if not a member yet"`
}

type UserRunner func(ctx context.Context, stdin, name string, args ...string) error

func execUserRunner(ctx context.Context, stdin, name string, args ...string) error {
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(buf.String()))
	}
	return nil
}

type Users struct {
	st       *store.Store
	ssh      *sshd.Service
	run      UserRunner
	shells   func() HostShells
	drift    *drift.Board
	onChange func(op, target string)
	now      func() time.Time

	mu    sync.Mutex
	stamp string
}

func NewUsers(st *store.Store, ssh *sshd.Service, board *drift.Board, onChange func(op, target string)) *Users {
	return &Users{st: st, ssh: ssh, run: execUserRunner, shells: Shells, drift: board, onChange: onChange, now: store.Now}
}

func (u *Users) changed(op, target string) {
	if u.onChange != nil {
		u.onChange(op, target)
	}
}

func state(row db.TerminalUser, a sshd.Account, err error) string {
	switch {
	case err != nil:
		return StateMissing
	case int64(a.UID) != row.Uid:
		return StateReplaced
	case !a.Login:
		return StateNoLogin
	}
	return StateOK
}

func (u *Users) view(row db.TerminalUser) TermUser {
	a, err := u.ssh.Lookup(row.Username)
	out := TermUser{
		ID: row.ID, Name: row.Username, UID: int(row.Uid), Shell: row.Shell, Created: row.Created == 1, CreatedAt: row.CreatedAt,
		State: state(row, a, err),
	}
	if err == nil {
		out.Home, out.Shell, out.Sudo, out.Password, out.Keys = a.Home, a.Shell, a.Sudo, a.Password, a.Keys
	}
	return out
}

func (u *Users) List(ctx context.Context) ([]TermUser, error) {
	rows, err := u.st.Q.ListTerminalUsers(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]TermUser, 0, len(rows))
	for _, r := range rows {
		out = append(out, u.view(r))
	}
	return out, nil
}

func (u *Users) Admins(ctx context.Context) ([]string, error) {
	rows, err := u.st.Q.ListTerminalUsers(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Username)
	}
	return out, nil
}

func (u *Users) Candidates(ctx context.Context) ([]TermCandidate, error) {
	listed, err := u.Admins(ctx)
	if err != nil {
		return nil, err
	}
	accs, err := u.ssh.Accounts()
	if err != nil {
		return nil, err
	}
	out := []TermCandidate{}
	for _, a := range accs {
		if !a.Login || slices.Contains(listed, a.Name) {
			continue
		}
		out = append(out, TermCandidate{Name: a.Name, UID: a.UID, Home: a.Home, Shell: a.Shell, Sudo: a.Sudo, Password: a.Password, Keys: a.Keys})
	}
	return out, nil
}

func (u *Users) get(ctx context.Context, id string) (db.TerminalUser, error) {
	row, err := u.st.Q.GetTerminalUser(ctx, db.GetTerminalUserParams{NodeID: store.LocalNode, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrUserNotFound
	}
	return row, err
}

func (u *Users) RootShell(ctx context.Context) (bool, error) {
	v, err := u.st.Q.GetSetting(ctx, rootShellKey)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v == "true", err
}

func (u *Users) SetRootShell(ctx context.Context, on bool) error {
	if err := u.st.Q.SetSetting(ctx, db.SetSettingParams{Key: rootShellKey, Value: strconv.FormatBool(on), UpdatedAt: u.now()}); err != nil {
		return err
	}
	u.changed("settings", "root_shell")
	return nil
}

func (u *Users) Account(ctx context.Context, id string) (sshd.Account, error) {
	row, err := u.get(ctx, id)
	if err != nil {
		return sshd.Account{}, err
	}
	a, err := u.ssh.Lookup(row.Username)
	if state(row, a, err) != StateOK {
		return sshd.Account{}, ErrUserGone
	}
	return a, nil
}

func (u *Users) listed(ctx context.Context, name string) (bool, error) {
	names, err := u.Admins(ctx)
	return slices.Contains(names, name), err
}

func checkPassword(pw string) error {
	if strings.ContainsAny(pw, "\r\n\x00") {
		return invalid("password", "must be a single line")
	}
	if err := auth.ValidatePassword(pw); err != nil {
		return invalid("password", "%s", err.Error())
	}
	return nil
}

func (u *Users) validate(in *TermUserCreate) error {
	if !nameRe.MatchString(in.Name) {
		return invalid("name", "use lowercase letters, digits, - and _, starting with a letter or _")
	}
	if in.Name == "root" {
		return invalid("name", "root is the panel user")
	}
	if _, err := u.ssh.Lookup(in.Name); err == nil {
		return invalid("name", "a user with this name already exists; connect it instead")
	} else if !errors.Is(err, sshd.ErrNotFound) {
		return err
	}
	sh := u.shells()
	if in.Shell == "" {
		in.Shell = sh.LoginDefault
	}
	want := realPath(in.Shell)
	if !slices.ContainsFunc(sh.Login, func(s string) bool { return realPath(s) == want }) || !u.ssh.LoginShell(in.Shell) {
		return invalid("shell", "not a login shell listed in /etc/shells")
	}
	if in.Home == "" {
		in.Home = "/home/" + in.Name
	}
	if !filepath.IsAbs(in.Home) || filepath.Clean(in.Home) != in.Home || in.Home == "/" {
		return invalid("home", "must be a clean absolute path")
	}
	if _, err := os.Lstat(in.Home); err == nil {
		return invalid("home", "already exists")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	switch in.Login {
	case "password":
		if in.Key != "" {
			return invalid("key", "a key is only used for key login")
		}
	case "key":
		in.Key = strings.TrimSpace(in.Key)
		if in.Key != "" {
			if strings.ContainsAny(in.Key, "\r\n") {
				return invalid("key", "must be a single line")
			}
			if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(in.Key)); err != nil {
				return invalid("key", "not a valid OpenSSH public key")
			}
		}
	default:
		return invalid("login", "must be password or key")
	}
	if in.Login == "password" || in.Sudo || in.Password != "" {
		if in.Password == "" {
			return invalid("password", "required: sudo asks for this password")
		}
		if err := checkPassword(in.Password); err != nil {
			return err
		}
	}
	return nil
}

func (u *Users) Create(ctx context.Context, in TermUserCreate, host string) (*TermUser, string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := u.validate(&in); err != nil {
		return nil, "", err
	}
	if ok, err := u.listed(ctx, in.Name); err != nil {
		return nil, "", err
	} else if ok {
		return nil, "", ErrUserListed
	}
	group := ""
	if in.Sudo {
		g, err := u.ssh.SudoGroup()
		if err != nil {
			return nil, "", err
		}
		group = g
	}
	private := ""
	if in.Login == "key" && in.Key == "" {
		pub, priv, err := sshd.GenerateKey(in.Name + "@" + host)
		if err != nil {
			return nil, "", err
		}
		in.Key, private = pub, string(priv)
	}
	args := []string{"--create-home", "--home-dir", in.Home, "--shell", in.Shell, "--user-group"}
	if group != "" {
		args = append(args, "--groups", group)
	}
	defer u.ssh.Expect(in.Name)()
	if err := u.run(ctx, "", "useradd", append(args, in.Name)...); err != nil {
		if _, lerr := u.ssh.Lookup(in.Name); lerr == nil && wroteUser(err) {
			err = u.rollback(ctx, err, in.Name)
		}
		return nil, "", err
	}
	row, err := u.finish(ctx, in)
	if err != nil {
		return nil, "", u.rollback(ctx, err, in.Name)
	}
	u.changed("create", in.Name)
	view := u.view(row)
	return &view, private, nil
}

func wroteUser(err error) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	code := ee.ExitCode()
	return code == 10 || code == 12 || code == 14 || code == -1
}

func hostReason(s string) string {
	s = strings.TrimSpace(s)
	for line := range strings.Lines(s) {
		if _, reason, ok := strings.Cut(line, "BAD PASSWORD:"); ok && strings.TrimSpace(reason) != "" {
			return strings.TrimSpace(reason)
		}
	}
	s = strings.TrimRight(s, ": ")
	if i := strings.LastIndexAny(s, "\n:"); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

func (u *Users) rollback(ctx context.Context, err error, name string) error {
	rbErr := u.run(context.WithoutCancel(ctx), "", "userdel", "--remove", name)
	if fErr := u.ssh.Forget(context.WithoutCancel(ctx), name); fErr != nil {
		slog.Warn("account baseline", "user", name, "err", fErr)
	}
	if rbErr != nil {
		return errors.Join(err, fmt.Errorf("roll back the new user: %w", rbErr))
	}
	return err
}

func (u *Users) finish(ctx context.Context, in TermUserCreate) (db.TerminalUser, error) {
	if err := u.ssh.Adopt(ctx, in.Name); err != nil {
		return db.TerminalUser{}, err
	}
	if in.Password != "" {
		if err := u.run(ctx, in.Name+":"+in.Password+"\n", "chpasswd"); err != nil {
			return db.TerminalUser{}, invalid("password", "the host refused the password: %s", hostReason(err.Error()))
		}
	}
	if in.Key != "" {
		if _, err := u.ssh.AddKey(in.Name, in.Key); err != nil {
			return db.TerminalUser{}, err
		}
	}
	a, err := u.ssh.Lookup(in.Name)
	if err != nil {
		return db.TerminalUser{}, err
	}
	return u.insert(ctx, a, true)
}

func (u *Users) insert(ctx context.Context, a sshd.Account, created bool) (db.TerminalUser, error) {
	row := db.TerminalUser{
		ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Username: a.Name, Uid: int64(a.UID), Shell: a.Shell,
		Sudo: b2i(a.Sudo), Created: b2i(created), CreatedAt: u.now(),
	}
	return row, u.st.Q.InsertTerminalUser(ctx, db.InsertTerminalUserParams(row))
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (u *Users) Connect(ctx context.Context, in TermUserConnect) (*TermUser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if ok, err := u.listed(ctx, in.Name); err != nil {
		return nil, err
	} else if ok {
		return nil, ErrUserListed
	}
	accs, err := u.ssh.Accounts()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(accs, func(a sshd.Account) bool { return a.Name == in.Name && a.Login })
	if i < 0 {
		return nil, invalid("name", "not a login user of this host")
	}
	a, added := accs[i], ""
	if in.Sudo && !a.Sudo {
		group, err := u.ssh.SudoGroup()
		if err != nil {
			return nil, err
		}
		if err := u.run(ctx, "", "usermod", "--append", "--groups", group, a.Name); err != nil {
			return nil, err
		}
		added = group
		if a, err = u.ssh.Lookup(a.Name); err != nil {
			return nil, u.dropGroup(ctx, err, in.Name, added)
		}
	}
	row, err := u.insert(ctx, a, false)
	if err != nil {
		return nil, u.dropGroup(ctx, err, in.Name, added)
	}
	u.changed("connect", a.Name)
	view := u.view(row)
	return &view, nil
}

func (u *Users) dropGroup(ctx context.Context, err error, name, group string) error {
	if group == "" {
		return err
	}
	if rbErr := u.run(context.WithoutCancel(ctx), "", "gpasswd", "--delete", name, group); rbErr != nil {
		return errors.Join(err, fmt.Errorf("roll back the %s group: %w", group, rbErr))
	}
	return err
}

func (u *Users) Disconnect(ctx context.Context, id string) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	row, err := u.get(ctx, id)
	if err != nil {
		return "", err
	}
	if err := u.ssh.CheckDisconnect(ctx, row.Username, func() error {
		return u.st.Q.DeleteTerminalUser(ctx, db.DeleteTerminalUserParams{NodeID: store.LocalNode, ID: id})
	}); err != nil {
		return "", err
	}
	u.drift.Clear(driftPrefix + row.Username)
	u.drift.ClearPrefix(driftPrefix+row.Username+driftSep, nil)
	u.changed("disconnect", row.Username)
	return row.Username, nil
}

func (u *Users) Check(ctx context.Context, _ bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	stamp := u.ssh.Stamp()
	if stamp != "" && stamp == u.stamp {
		return nil
	}
	rows, err := u.st.Q.ListTerminalUsers(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, r := range rows {
		key := driftPrefix + r.Username
		listed[r.Username] = true
		a, lerr := u.ssh.Lookup(r.Username)
		item := drift.Item{Key: key, Args: []string{r.Username}, Link: driftLink}
		switch state(r, a, lerr) {
		case StateMissing:
			item.Code = "terminal_user_missing"
			u.drift.Set(item)
			continue
		case StateReplaced:
			item.Code = "terminal_user_replaced"
			u.drift.Set(item)
			continue
		}
		u.drift.Clear(key)
		shell, sudo := a.Shell, b2i(a.Sudo)
		if shell == r.Shell && sudo == r.Sudo {
			continue
		}
		if shell != r.Shell {
			u.drift.Note(drift.Item{Key: key + driftSep + "shell", Code: "terminal_user_shell", Args: []string{r.Username, shell}, Link: driftLink}, driftNote)
		}
		if sudo != r.Sudo {
			code := "terminal_user_sudo"
			if sudo == 1 {
				code = "terminal_user_sudo_added"
			}
			u.drift.Note(drift.Item{Key: key + driftSep + "sudo", Code: code, Args: []string{r.Username}, Link: driftLink}, driftNote)
		}
		if err := u.st.Q.UpdateTerminalUserState(ctx, db.UpdateTerminalUserStateParams{Shell: shell, Sudo: sudo, NodeID: store.LocalNode, ID: r.ID}); err != nil {
			return err
		}
		u.changed("drift", r.Username)
	}
	u.drift.ClearPrefix(driftPrefix, func(k string) bool {
		name, _, _ := strings.Cut(strings.TrimPrefix(k, driftPrefix), driftSep)
		return listed[name]
	})
	u.stamp = stamp
	return nil
}
