package sshd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

var (
	ErrNoSudo    = errors.New("neither a sudo nor a wheel group exists, or sudo is not installed")
	ErrLastAdmin = errors.New("root login is off and this is the last terminal user with sudo rights that can log in over SSH")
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

func (s *Service) adminLogins(ctx context.Context, c sshdConfig, skipName, skipUser, skipID string) (int, error) {
	if s.admins == nil {
		return 0, nil
	}
	names, err := s.admins(ctx)
	if err != nil {
		return 0, err
	}
	users, err := s.loginUsers()
	if err != nil {
		return 0, err
	}
	groups := s.groups(users)
	n := 0
	for _, a := range s.accounts(users) {
		if a.UID == 0 || a.Name == skipName || !slices.Contains(names, a.Name) {
			continue
		}
		if !a.Login || !a.Sudo || !a.Password || !c.permits(a.User, groups[a.Name]) {
			continue
		}
		if c.PasswordAuth || keyLogins(c) && s.usableKeys(a.User, skipUser, skipID) > 0 {
			n++
		}
	}
	return n, nil
}

func (s *Service) losesAdmins(ctx context.Context, cur, next sshdConfig, skipName, skipUser, skipID string) (bool, error) {
	after, err := s.adminLogins(ctx, next, skipName, skipUser, skipID)
	if err != nil || after > 0 {
		return false, err
	}
	if cur.PermitRootLogin != "no" {
		return true, nil
	}
	before, err := s.adminLogins(ctx, cur, "", "", "")
	return before > 0, err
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

func (s *Service) adminWay(ctx context.Context, c sshdConfig, skipName, skipUser, skipID string) (bool, error) {
	if s.rootLogin(c, skipUser, skipID) {
		return true, nil
	}
	n, err := s.adminLogins(ctx, c, skipName, skipUser, skipID)
	return n > 0, err
}

func (s *Service) losesWay(ctx context.Context, cur, next sshdConfig, skipName, skipUser, skipID string) (bool, error) {
	after, err := s.adminWay(ctx, next, skipName, skipUser, skipID)
	if err != nil || after {
		return false, err
	}
	return s.adminWay(ctx, cur, "", "", "")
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
