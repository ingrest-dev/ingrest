package sshd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

var (
	ErrNoSudo    = errors.New("neither a sudo nor a wheel group exists, or sudo is not installed")
	ErrLastAdmin = errors.New("root login is off and this is the last terminal user with sudo rights that can log in over SSH")
	ErrUnchecked = errors.New("could not check the sudo rights of a terminal user; try again")
)

type Account struct {
	User
	Sudo     bool
	Password bool
	Login    bool
}

func sudoInstalled() bool {
	_, err := exec.LookPath("sudo")
	return err == nil
}

func (s *Service) SetAdmins(fn func(ctx context.Context) ([]string, error)) { s.admins = fn }

func (s *Service) SetSudo(fn func() bool) { s.hasSudo = fn }

func (s *Service) groupNames() map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(s.paths.Group)
	if err != nil {
		return out
	}
	for l := range strings.Lines(string(data)) {
		if name, _, ok := strings.Cut(l, ":"); ok {
			out[name] = true
		}
	}
	return out
}

func (s *Service) LoginShell(shell string) bool {
	return loginShell(shell, s.shells())
}

func (s *Service) SudoGroup() (string, error) {
	if s.hasSudo != nil && !s.hasSudo() {
		return "", ErrNoSudo
	}
	names := s.groupNames()
	for _, g := range []string{"sudo", "wheel"} {
		if names[g] {
			return g, nil
		}
	}
	return "", ErrNoSudo
}

func (s *Service) passwords() map[string]bool {
	out := map[string]bool{}
	if s.paths.Shadow == "" {
		return out
	}
	data, err := os.ReadFile(s.paths.Shadow)
	if err != nil {
		return out
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) >= 2 {
			out[f[0]] = f[1] != "" && !strings.HasPrefix(f[1], "!") && !strings.HasPrefix(f[1], "*")
		}
	}
	return out
}

func (s *Service) accounts(users []User) []Account {
	shells := s.shells()
	groups := s.groups(users)
	pw := s.passwords()
	group, _ := s.SudoGroup()
	out := make([]Account, 0, len(users))
	for _, u := range users {
		out = append(out, Account{
			User: u, Password: pw[u.Name], Login: u.Home != "" && loginShell(u.Shell, shells),
			Sudo: group != "" && slices.Contains(groups[u.Name], group),
		})
	}
	return out
}

func (s *Service) Lookup(name string) (Account, error) {
	all, err := s.passwd()
	if err != nil {
		return Account{}, err
	}
	i := slices.IndexFunc(all, func(u User) bool { return u.Name == name })
	if i < 0 {
		return Account{}, ErrNotFound
	}
	a := s.accounts(all[i : i+1])[0]
	keys, _ := s.readKeys(a.User)
	a.Keys = len(keys)
	return a, nil
}

func (s *Service) Accounts() ([]Account, error) {
	users, err := s.loginUsers()
	if err != nil {
		return nil, err
	}
	users = slices.DeleteFunc(users, func(u User) bool { return u.UID == 0 })
	out := s.accounts(users)
	for i := range out {
		keys, _ := s.readKeys(out[i].User)
		out[i].Keys = len(keys)
	}
	return out, nil
}

func (s *Service) adminCheck(ctx context.Context, c sshdConfig, skipName, skipUser, skipID string) (int, []string, error) {
	if s.admins == nil {
		return 0, nil, nil
	}
	names, err := s.admins(ctx)
	if err != nil {
		return 0, nil, err
	}
	users, err := s.loginUsers()
	if err != nil {
		return 0, nil, err
	}
	groups := s.groups(users)
	accounts := s.accounts(users)
	n := 0
	var why []string
	var unknown error
	for _, name := range names {
		if name == skipName {
			continue
		}
		i := slices.IndexFunc(accounts, func(a Account) bool { return a.Name == name })
		if i < 0 || accounts[i].UID == 0 {
			why = append(why, name+": not a login account on this host")
			continue
		}
		a := accounts[i]
		reason, failed := s.adminGap(ctx, c, a, groups[a.Name], skipUser, skipID)
		switch {
		case reason == "":
			n++
		case failed && unknown == nil:
			unknown = fmt.Errorf("%w (%s: %s)", ErrUnchecked, name, reason)
			fallthrough
		default:
			why = append(why, name+": "+reason)
		}
	}
	if n == 0 && unknown != nil {
		return 0, why, unknown
	}
	return n, why, nil
}

func (s *Service) adminGap(ctx context.Context, c sshdConfig, a Account, groups []string, skipUser, skipID string) (string, bool) {
	if !a.Login {
		return "the shell or home does not allow a login", false
	}
	if !c.permits(a.User, groups) {
		return "AllowUsers, DenyUsers or the group lists of sshd shut the user out", false
	}
	keys := keyLogins(c) && s.usableKeys(a.User, skipUser, skipID) > 0
	switch {
	case keys || c.PasswordAuth && a.Password:
	case !keyLogins(c):
		return "key login is off or reads another AuthorizedKeysFile, and password login is unavailable", false
	case !c.PasswordAuth:
		return "SSH password login is off and the user has no usable key", false
	default:
		return "no password and no usable key", false
	}
	g := s.sudoRights(ctx, a)
	switch {
	case g.checkErr != "":
		return "could not check sudo: " + g.checkErr, true
	case !g.root:
		return "no root shell through sudo", false
	case !g.nopasswd && !a.Password:
		return "sudo asks for a password and the user has none", false
	}
	return "", false
}

type sudoGrant struct {
	root, nopasswd bool
	checkErr       string
}

const sudoWait = 5 * time.Second

var errSudoSlow = errors.New("sudo did not answer in time")

func runuserPath() string {
	for _, p := range []string{"runuser", "/usr/sbin/runuser", "/sbin/runuser"} {
		if found, err := exec.LookPath(p); err == nil {
			return found
		}
	}
	return "runuser"
}

func (s *Service) sudo(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.sudoWait)
	defer cancel()
	out, err := s.run(ctx, name, args...)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return out, fmt.Errorf("%w (%s)", errSudoSlow, s.sudoWait)
	}
	return out, err
}

func sudoExited(err error) bool {
	ee, ok := errors.AsType[*exec.ExitError](err)
	return ok && ee.Exited()
}

func sudoReason(out []byte, err error) string {
	text := strings.TrimSpace(string(out))
	if text == "" || !sudoExited(err) {
		text = err.Error()
	}
	return textx.Cut(text, 160)
}

func passwordNeeded(out []byte) bool {
	text := string(out)
	return strings.Contains(text, "a password is required") || strings.Contains(text, "interactive authentication is required")
}

func (s *Service) sudoRights(ctx context.Context, a Account) sudoGrant {
	if s.hasSudo != nil && !s.hasSudo() {
		return sudoGrant{}
	}
	if out, err := s.sudo(ctx, "sudo", "-n", "-l", "-U", a.Name, "-u", "root", "/bin/sh"); err != nil {
		if !sudoExited(err) {
			return sudoGrant{checkErr: sudoReason(out, err)}
		}
		return sudoGrant{}
	}
	g := sudoGrant{root: true}
	out, err := s.sudo(ctx, "env", "LC_ALL=C", runuserPath(), "-u", a.Name, "--", "sudo", "-k", "-n", "-u", "root", "/bin/sh", "-c", "true")
	switch {
	case err == nil:
		g.nopasswd = true
		return g
	case !sudoExited(err) || !passwordNeeded(out):
		g.checkErr = sudoReason(out, err)
	}
	return g
}

func (s *Service) losesAdmins(ctx context.Context, cur, next sshdConfig, skipName, skipUser, skipID string) (bool, []string, error) {
	after, why, err := s.adminCheck(ctx, next, skipName, skipUser, skipID)
	if err != nil || after > 0 {
		return false, nil, err
	}
	if cur.PermitRootLogin != "no" {
		return true, why, nil
	}
	before, _, err := s.adminCheck(ctx, cur, "", "", "")
	return before > 0, why, err
}

func (s *Service) CheckDisconnect(ctx context.Context, name string, apply func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkDisconnect(ctx, name); err != nil {
		return err
	}
	if apply == nil {
		return nil
	}
	return apply()
}

func (s *Service) checkDisconnect(ctx context.Context, name string) error {
	c, err := s.config(ctx)
	if errors.Is(err, ErrUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	if lost, err := s.losesWay(ctx, c, c, name, "", ""); err != nil {
		return err
	} else if lost {
		return ErrLastAdmin
	}
	return nil
}

func (s *Service) losesWay(ctx context.Context, cur, next sshdConfig, skipName, skipUser, skipID string) (bool, error) {
	if s.rootLogin(next, skipUser, skipID) {
		return false, nil
	}
	after, _, err := s.adminCheck(ctx, next, skipName, skipUser, skipID)
	if err != nil || after > 0 {
		return false, err
	}
	if s.rootLogin(cur, "", "") {
		return true, nil
	}
	before, _, err := s.adminCheck(ctx, cur, "", "", "")
	return before > 0, err
}

func (s *Service) rootLogin(c sshdConfig, skipUser, skipID string) bool {
	if c.PermitRootLogin != "yes" && c.PermitRootLogin != "prohibit-password" {
		return false
	}
	users, err := s.loginUsers()
	if err != nil {
		return false
	}
	i := slices.IndexFunc(users, func(u User) bool { return u.UID == 0 })
	if i < 0 {
		return false
	}
	root := users[i]
	if !loginShell(root.Shell, s.shells()) || !c.permits(root, s.groups(users)[root.Name]) {
		return false
	}
	if keyLogins(c) && s.usableKeys(root, skipUser, skipID) > 0 {
		return true
	}
	return c.PermitRootLogin == "yes" && c.PasswordAuth && s.passwords()[root.Name]
}

func (s *Service) Stamp() string {
	var b strings.Builder
	for _, p := range []string{s.paths.Passwd, s.paths.Group} {
		if fi, err := os.Stat(p); err == nil {
			b.WriteString(fi.ModTime().String())
			b.WriteString(strconv.FormatInt(fi.Size(), 10))
		}
	}
	return b.String()
}

func adminWhy(why []string) string {
	if len(why) == 0 {
		return " (Terminal → Users lists nobody)"
	}
	if len(why) > 5 {
		why = append(why[:5:5], fmt.Sprintf("%d more", len(why)-5))
	}
	return " (" + strings.Join(why, "; ") + ")"
}
