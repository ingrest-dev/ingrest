package sshd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/crypto/ssh"
)

const (
	keysFile    = ".ssh/authorized_keys"
	maxKeysFile = 4 << 20
)

var errKeysTooLarge = errors.New("larger than 4 MiB")

type User struct {
	Name  string `json:"name"`
	UID   int    `json:"uid"`
	GID   int    `json:"-"`
	Home  string `json:"home"`
	Shell string `json:"shell"`
	Keys  int    `json:"keys"`
}

type Key struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment"`
	Options     string `json:"options,omitempty"`
}

func (s *Service) passwd() ([]User, error) {
	data, err := os.ReadFile(s.paths.Passwd)
	if err != nil {
		return nil, err
	}
	var out []User
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) != 7 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, User{Name: f[0], UID: uid, GID: gid, Home: f[5], Shell: f[6]})
	}
	return out, sc.Err()
}

func (s *Service) loginUsers() ([]User, error) {
	all, err := s.passwd()
	if err != nil {
		return nil, err
	}
	var out []User
	for _, u := range all {
		if u.UID != 0 && (u.UID < 1000 || u.UID >= 65534) {
			continue
		}
		if strings.HasSuffix(u.Shell, "nologin") || strings.HasSuffix(u.Shell, "/false") || u.Home == "" {
			continue
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *Service) Users() ([]User, error) {
	users, err := s.loginUsers()
	if err != nil {
		return nil, err
	}
	for i := range users {
		keys, _ := s.readKeys(users[i])
		users[i].Keys = len(keys)
	}
	return users, nil
}

func (s *Service) user(name string) (User, error) {
	users, err := s.loginUsers()
	if err != nil {
		return User{}, err
	}
	for _, u := range users {
		if u.Name == name {
			return u, nil
		}
	}
	return User{}, ErrNotFound
}

func lineID(line string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(line)))
	return hex.EncodeToString(sum[:8])
}

func parseKey(line string) (Key, bool) {
	pub, comment, options, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return Key{}, false
	}
	return Key{
		ID: lineID(line), Type: pub.Type(), Fingerprint: ssh.FingerprintSHA256(pub), Comment: comment, Options: strings.Join(options, ","),
	}, true
}

func (s *Service) readLines(u User) ([]string, error) {
	root, err := os.OpenRoot(u.Home)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(keysFile, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s/%s: %w", u.Home, keysFile, errNotRegular)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeysFile+1))
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxKeysFile || len(data) > maxKeysFile {
		return nil, fmt.Errorf("%s/%s: %w", u.Home, keysFile, errKeysTooLarge)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n"), nil
}

func (s *Service) readKeys(u User) ([]Key, error) {
	lines, err := s.readLines(u)
	if err != nil {
		return nil, err
	}
	var out []Key
	for _, l := range lines {
		if k, ok := parseKey(l); ok {
			out = append(out, k)
		}
	}
	return out, nil
}

func (s *Service) Keys(name string) ([]Key, error) {
	u, err := s.user(name)
	if err != nil {
		return nil, err
	}
	keys, err := s.readKeys(u)
	if keys == nil {
		keys = []Key{}
	}
	return keys, err
}

func (s *Service) writeLines(u User, lines []string) error {
	root, err := os.OpenRoot(u.Home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(".ssh")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := root.Mkdir(".ssh", 0o700); err != nil {
			return err
		}
		if err := root.Lchown(".ssh", u.UID, u.GID); err != nil {
			return err
		}
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("%s/.ssh is not a directory", u.Home)
	}
	if fi, err := root.Lstat(keysFile); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s/%s is not a regular file", u.Home, keysFile)
	}
	tmp := ".ssh/.authorized_keys.ingrest"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	_, err = f.WriteString(body)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = root.Lchown(tmp, u.UID, u.GID)
	}
	if err == nil {
		err = root.Rename(tmp, keysFile)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func (s *Service) AddKey(name, line string) (*Key, error) {
	line = strings.TrimSpace(line)
	if strings.ContainsAny(line, "\r\n") {
		return nil, invalid("key", "must be a single line")
	}
	k, ok := parseKey(line)
	if !ok {
		return nil, invalid("key", "not a valid OpenSSH public key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.user(name)
	if err != nil {
		return nil, err
	}
	lines, err := s.readLines(u)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		if old, ok := parseKey(l); ok && old.Fingerprint == k.Fingerprint {
			return nil, invalid("key", "this key is already authorized")
		}
	}
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	s.learnKeyLocked(u.Name, k.Fingerprint, true)
	if err := s.writeLines(u, append(lines, line)); err != nil {
		if fps, _ := s.fingerprints(u); !slices.Contains(fps, k.Fingerprint) {
			s.learnKeyLocked(u.Name, k.Fingerprint, false)
		}
		return nil, err
	}
	return &k, nil
}

func (s *Service) DeleteKey(ctx context.Context, name, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.user(name)
	if err != nil {
		return err
	}
	lines, err := s.readLines(u)
	if err != nil {
		return err
	}
	kept := lines[:0:0]
	found, fp := false, ""
	for _, l := range lines {
		if lineID(l) == id && strings.TrimSpace(l) != "" {
			found = true
			if k, ok := parseKey(l); ok {
				fp = k.Fingerprint
			}
			continue
		}
		kept = append(kept, l)
	}
	if !found {
		return ErrNotFound
	}
	c, err := s.config(ctx)
	switch {
	case errors.Is(err, ErrUnavailable):
		return s.dropKey(u, kept, fp)
	case err != nil:
		return err
	}
	if !c.PasswordAuth {
		before, err := s.loginKeys(c, "", "")
		if err != nil {
			return err
		}
		after, err := s.loginKeys(c, u.Name, id)
		if err != nil {
			return err
		}
		if before > 0 && after == 0 {
			return invalid("key", "this is the last key of a user that can log in and passwords are disabled")
		}
	}
	if c.PermitRootLogin == "no" {
		if lost, _, err := s.losesAdmins(ctx, c, c, "", u.Name, id); err != nil {
			return err
		} else if lost {
			return invalid("key", "root login is off and this is the last way in for a terminal user with sudo rights")
		}
	} else if lost, err := s.losesWay(ctx, c, c, "", u.Name, id); err != nil {
		return err
	} else if lost {
		return invalid("key", "this is the last way in over SSH for root and for every terminal user with sudo rights")
	}
	return s.dropKey(u, kept, fp)
}

func (s *Service) dropKey(u User, kept []string, fp string) error {
	if err := s.writeLines(u, kept); err != nil {
		return err
	}
	if fps, _ := s.fingerprints(u); fp != "" && !slices.Contains(fps, fp) {
		s.learnKey(u.Name, fp, false)
	}
	return nil
}

func (s *Service) loginKeys(c sshdConfig, skipUser, skipID string) (int, error) {
	if !keyLogins(c) {
		return 0, nil
	}
	users, err := s.loginUsers()
	if err != nil {
		return 0, err
	}
	shells := s.shells()
	groups := s.groups(users)
	total := 0
	for _, u := range users {
		if u.UID == 0 && c.PermitRootLogin != "yes" && c.PermitRootLogin != "prohibit-password" {
			continue
		}
		if !loginShell(u.Shell, shells) || !c.permits(u, groups[u.Name]) {
			continue
		}
		total += s.usableKeys(u, skipUser, skipID)
	}
	return total, nil
}

func keyLogins(c sshdConfig) bool {
	return c.Pubkey && slices.ContainsFunc(c.KeysFiles, func(f string) bool { return f == keysFile || f == "%h/"+keysFile })
}

func (s *Service) usableKeys(u User, skipUser, skipID string) int {
	lines, err := s.readLines(u)
	if err != nil {
		return 0
	}
	n := 0
	for _, l := range lines {
		k, ok := parseKey(l)
		if !ok || u.Name == skipUser && k.ID == skipID || forced(k.Options) {
			continue
		}
		n++
	}
	return n
}

func forced(options string) bool {
	for _, o := range strings.Split(strings.ToLower(options), ",") {
		if strings.HasPrefix(o, "command=") || strings.HasPrefix(o, "from=") {
			return true
		}
	}
	return false
}

var noLogin = []string{"nologin", "false", "git-shell", "sync", "shutdown", "halt", "rbash"}

func NoLoginShell(shell string) bool {
	return slices.Contains(noLogin, filepath.Base(shell))
}

func loginShell(shell string, allowed []string) bool {
	if NoLoginShell(shell) {
		return false
	}
	return allowed == nil || slices.Contains(allowed, shell)
}

func (s *Service) shells() []string {
	if s.paths.Shells == "" {
		return nil
	}
	data, err := os.ReadFile(s.paths.Shells)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

func (s *Service) groups(users []User) map[string][]string {
	out := map[string][]string{}
	if s.paths.Group == "" {
		return out
	}
	data, err := os.ReadFile(s.paths.Group)
	if err != nil {
		return out
	}
	byGID := map[string]string{}
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Split(l, ":")
		if len(f) != 4 {
			continue
		}
		byGID[f[2]] = f[0]
		for _, m := range strings.Split(f[3], ",") {
			if m != "" {
				out[m] = append(out[m], f[0])
			}
		}
	}
	for _, u := range users {
		if g, ok := byGID[strconv.Itoa(u.GID)]; ok && !slices.Contains(out[u.Name], g) {
			out[u.Name] = append(out[u.Name], g)
		}
	}
	return out
}

func userMatches(patterns []string, name string, withHost bool) bool {
	for _, p := range patterns {
		user, _, hasHost := strings.Cut(p, "@")
		if ok, _ := path.Match(user, name); ok && (!hasHost || withHost) {
			return true
		}
	}
	return false
}

func groupMatches(patterns, groups []string) bool {
	for _, p := range patterns {
		for _, g := range groups {
			if ok, _ := path.Match(p, g); ok {
				return true
			}
		}
	}
	return false
}

func (c sshdConfig) permits(u User, groups []string) bool {
	if userMatches(c.DenyUsers, u.Name, true) || groupMatches(c.DenyGroups, groups) {
		return false
	}
	if len(c.AllowUsers) > 0 && !userMatches(c.AllowUsers, u.Name, false) {
		return false
	}
	return len(c.AllowGroups) == 0 || groupMatches(c.AllowGroups, groups)
}

func GenerateKey(comment string) (public string, private []byte, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", nil, err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment, pem.EncodeToMemory(block), nil
}
