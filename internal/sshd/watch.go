package sshd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	baselineKey = "sshd.baseline"
	watchLink   = "/settings#ssh"
	watchNote   = 24 * time.Hour
	uid0Prefix  = "accounts.uid0."
	manyPrefix  = "accounts.keys_many."
	maxKeyLine  = 1 << 20
	maxUserKeys = 1000

	baselineVersion = 2
)

var defaultKeyFiles = []string{keysFile, ".ssh/authorized_keys2"}

type baseUser struct {
	UID   int    `json:"uid"`
	Shell string `json:"shell"`
}

type baseline struct {
	Version int                 `json:"version"`
	Users   map[string]baseUser `json:"users"`
	Keys    map[string][]string `json:"keys"`
	over    map[string]bool
}

func (s *Service) SetWatch(st *store.Store, board *drift.Board) {
	s.st, s.board = st, board
}

func hasLoginShell(u User) bool {
	return !NoLoginShell(u.Shell)
}

func (s *Service) watchKeyFiles(ctx context.Context) {
	files := defaultKeyFiles
	c, err := s.config(ctx)
	switch {
	case err == nil && len(c.KeysFiles) > 0:
		files = c.KeysFiles
	case err != nil && !errors.Is(err, ErrUnavailable):
		return
	}
	s.keyFilesMu.Lock()
	s.keyFiles = slices.Clone(files)
	s.keyFilesMu.Unlock()
}

func keyFilePath(pattern string, u User) string {
	if pattern == "none" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '%' {
			b.WriteByte(pattern[i])
			continue
		}
		if i++; i == len(pattern) {
			return ""
		}
		switch pattern[i] {
		case '%':
			b.WriteByte('%')
		case 'h':
			if u.Home == "" {
				return ""
			}
			b.WriteString(u.Home)
		case 'u':
			b.WriteString(u.Name)
		case 'U':
			b.WriteString(strconv.Itoa(u.UID))
		default:
			return ""
		}
	}
	p := b.String()
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		if u.Home == "" {
			return ""
		}
		p = filepath.Join(u.Home, p)
	}
	return filepath.Clean(p)
}

func confined(options []string, login bool) bool {
	set := map[string]bool{}
	for _, o := range options {
		name, _, _ := strings.Cut(strings.ToLower(o), "=")
		set[name] = true
	}
	if login && !set["command"] {
		return false
	}
	if set["restrict"] {
		return !set["port-forwarding"] && !set["permitopen"] && !set["permitlisten"]
	}
	return set["command"] && set["no-port-forwarding"]
}

var errNotRegular = errors.New("not a regular file")

func readKeyLines(p string, fn func(line []byte)) error {
	before, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return errNotRegular
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(before, fi) {
		return errNotRegular
	}
	if fi.Size() > maxKeysFile {
		return errKeysTooLarge
	}
	limited := &io.LimitedReader{R: f, N: maxKeysFile + 1}
	r := bufio.NewReader(limited)
	var line []byte
	long := false
	for {
		chunk, err := r.ReadSlice('\n')
		switch {
		case long:
		case len(line)+len(chunk) > maxKeyLine:
			long, line = true, line[:0]
		default:
			line = append(line, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if !long && len(line) > 0 {
			fn(line)
		}
		line, long = line[:0], false
		if err != nil {
			if errors.Is(err, io.EOF) && limited.N == 0 {
				return errKeysTooLarge
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *Service) fingerprints(u User) ([]string, bool) {
	s.keyFilesMu.Lock()
	files := s.keyFiles
	s.keyFilesMu.Unlock()
	if files == nil {
		files = defaultKeyFiles
	}
	login := hasLoginShell(u)
	seen := map[string]bool{}
	over := false
	for _, pattern := range files {
		p := keyFilePath(pattern, u)
		if p == "" {
			continue
		}
		err := readKeyLines(p, func(l []byte) {
			pub, _, options, _, err := ssh.ParseAuthorizedKey(bytes.TrimSpace(l))
			if err != nil || confined(options, login) {
				return
			}
			if fp := ssh.FingerprintSHA256(pub); !seen[fp] {
				if len(seen) >= maxUserKeys {
					over = true
					return
				}
				seen[fp] = true
			}
		})
		if errors.Is(err, errKeysTooLarge) {
			over = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), over
}

func (s *Service) current() (baseline, []User, error) {
	all, err := s.passwd()
	if err != nil {
		return baseline{}, nil, err
	}
	b := baseline{Version: baselineVersion, Users: map[string]baseUser{}, Keys: map[string][]string{}, over: map[string]bool{}}
	for _, u := range all {
		b.Users[u.Name] = baseUser{UID: u.UID, Shell: u.Shell}
		fps, over := s.fingerprints(u)
		if len(fps) > 0 {
			b.Keys[u.Name] = fps
		}
		if over {
			b.over[u.Name] = true
			s.board.Set(drift.Item{Key: manyPrefix + u.Name, Code: "host_ssh_keys_many", Args: []string{u.Name, strconv.Itoa(maxUserKeys)}, Link: watchLink})
		}
	}
	s.board.ClearPrefix(manyPrefix, func(k string) bool { return b.over[strings.TrimPrefix(k, manyPrefix)] })
	return b, all, nil
}

func (s *Service) loadBaseline(ctx context.Context) (baseline, bool, error) {
	var b baseline
	found, err := store.LoadJSON(ctx, s.st.Q, baselineKey, &b)
	if errors.Is(err, store.ErrDamaged) {
		return baseline{}, false, nil
	}
	if b.Users == nil || b.Version != baselineVersion {
		found = false
	}
	if b.Keys == nil {
		b.Keys = map[string][]string{}
	}
	return b, found, err
}

func (s *Service) CheckAccounts(ctx context.Context, _ bool) error {
	if s.st == nil {
		return nil
	}
	s.watchKeyFiles(ctx)
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	cur, all, err := s.current()
	if err != nil {
		return err
	}
	root := map[string]bool{}
	for _, u := range all {
		if u.UID == 0 && u.Name != "root" {
			key := uid0Prefix + u.Name
			root[key] = true
			s.board.Set(drift.Item{Key: key, Code: "host_uid0", Args: []string{u.Name}, Link: watchLink})
		}
	}
	s.board.ClearPrefix(uid0Prefix, func(k string) bool { return root[k] })
	base, found, err := s.loadBaseline(ctx)
	if err != nil {
		return err
	}
	if found {
		for name := range cur.over {
			if keys, ok := base.Keys[name]; ok {
				cur.Keys[name] = keys
			} else {
				delete(cur.Keys, name)
			}
		}
		s.compare(base, cur, all)
	}
	if found && maps.EqualFunc(base.Users, cur.Users, func(a, b baseUser) bool { return a == b }) &&
		maps.EqualFunc(base.Keys, cur.Keys, slices.Equal[[]string]) {
		return nil
	}
	return store.SaveJSON(ctx, s.st.Q, baselineKey, cur)
}

func (s *Service) compare(base, cur baseline, all []User) {
	for _, u := range all {
		if s.expected[u.Name] {
			continue
		}
		was, known := base.Users[u.Name]
		switch {
		case !hasLoginShell(u):
		case !known:
			s.board.Note(drift.Item{Key: "accounts.user." + u.Name, Code: "host_user_new", Args: []string{u.Name, u.Shell}, Link: watchLink}, watchNote)
		case !hasLoginShell(User{Shell: was.Shell}):
			s.board.Note(drift.Item{Key: "accounts.user." + u.Name, Code: "host_user_shell", Args: []string{u.Name, u.Shell}, Link: watchLink}, watchNote)
		}
		baseKeys := map[string]bool{}
		for _, fp := range base.Keys[u.Name] {
			baseKeys[fp] = true
		}
		for _, fp := range cur.Keys[u.Name] {
			if !baseKeys[fp] {
				s.board.Note(drift.Item{Key: "accounts.key." + u.Name + "." + fp, Code: "host_ssh_key", Args: []string{u.Name, fp}, Link: watchLink}, watchNote)
			}
		}
	}
}

func (s *Service) learn(ctx context.Context, edit func(b *baseline)) error {
	if s.st == nil {
		return nil
	}
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	return s.learnLocked(ctx, edit)
}

func (s *Service) learnLocked(ctx context.Context, edit func(b *baseline)) error {
	if s.st == nil {
		return nil
	}
	b, found, err := s.loadBaseline(ctx)
	if err != nil || !found {
		return err
	}
	edit(&b)
	return store.SaveJSON(ctx, s.st.Q, baselineKey, b)
}

func (s *Service) Adopt(ctx context.Context, name string) error {
	all, err := s.passwd()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(u User) bool { return u.Name == name })
	if i < 0 {
		return ErrNotFound
	}
	u := all[i]
	return s.learn(ctx, func(b *baseline) {
		b.Users[u.Name] = baseUser{UID: u.UID, Shell: u.Shell}
		fps, _ := s.fingerprints(u)
		b.Keys[u.Name] = slices.Compact(slices.Sorted(slices.Values(append(b.Keys[u.Name], fps...))))
	})
}

func (s *Service) Expect(name string) func() {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	if s.expected == nil {
		s.expected = map[string]bool{}
	}
	s.expected[name] = true
	return func() {
		s.watchMu.Lock()
		defer s.watchMu.Unlock()
		delete(s.expected, name)
	}
}

func (s *Service) Forget(ctx context.Context, name string) error {
	return s.learn(ctx, func(b *baseline) {
		delete(b.Users, name)
		delete(b.Keys, name)
	})
}

func (s *Service) learnKey(user, fp string, add bool) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	s.learnKeyLocked(user, fp, add)
}

func (s *Service) learnKeyLocked(user, fp string, add bool) {
	err := s.learnLocked(context.Background(), func(b *baseline) {
		keys := slices.DeleteFunc(b.Keys[user], func(k string) bool { return k == fp })
		if add {
			keys = append(keys, fp)
			slices.Sort(keys)
		}
		if len(keys) == 0 {
			delete(b.Keys, user)
			return
		}
		b.Keys[user] = keys
	})
	if err != nil {
		slog.Warn("ssh key baseline", "user", user, "err", err)
	}
}
