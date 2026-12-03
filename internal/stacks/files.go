package stacks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	KindCompose = "compose"
	KindEnv     = "env"
	defaultFile = "compose.yml"
	defaultEnv  = ".env"
	maxFiles    = 16
)

type StackFile struct {
	Path    string `json:"path" minLength:"1" maxLength:"255" doc:"Relative to the stack directory"`
	Kind    string `json:"kind" enum:"compose,env"`
	Content string `json:"content" maxLength:"524288"`
}

type StackBundle struct {
	Files []StackFile `json:"files" maxItems:"16" doc:"Compose files in merge order, then env files in order"`
}

type StackSetup struct {
	Files    []string `json:"files" doc:"Compose files in merge order, relative to the stack directory"`
	EnvFiles []string `json:"env_files" doc:"Env files passed with --env-file, in order; empty: compose reads .env of the stack directory"`
	Profiles []string `json:"profiles" doc:"Profiles passed with --profile"`
}

func setupOf(row db.Stack) StackSetup {
	var st StackSetup
	_ = json.Unmarshal([]byte(row.Files), &st.Files)
	_ = json.Unmarshal([]byte(row.EnvFiles), &st.EnvFiles)
	_ = json.Unmarshal([]byte(row.Profiles), &st.Profiles)
	if len(st.Files) == 0 {
		st.Files = []string{defaultFile}
	}
	st.EnvFiles = nonNilStrings(st.EnvFiles)
	st.Profiles = nonNilStrings(st.Profiles)
	return st
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func encodeSetup(st StackSetup) (files, envFiles, profiles string) {
	enc := func(v []string) string {
		buf, _ := json.Marshal(nonNilStrings(v))
		return string(buf)
	}
	return enc(st.Files), enc(st.EnvFiles), enc(st.Profiles)
}

func (st StackSetup) equal(o StackSetup) bool {
	return slices.Equal(st.Files, o.Files) && slices.Equal(st.EnvFiles, o.EnvFiles) && slices.Equal(st.Profiles, o.Profiles)
}

func (st StackSetup) main() string { return st.Files[0] }

func (st StackSetup) envPaths() []string {
	if len(st.EnvFiles) == 0 {
		return []string{defaultEnv}
	}
	return st.EnvFiles
}

func (st StackSetup) skeleton() []StackFile {
	out := make([]StackFile, 0, len(st.Files)+len(st.EnvFiles)+1)
	for _, f := range st.Files {
		out = append(out, StackFile{Path: f, Kind: KindCompose})
	}
	for _, f := range st.envPaths() {
		out = append(out, StackFile{Path: f, Kind: KindEnv})
	}
	return out
}

func (st StackSetup) paths() []string {
	return append(slices.Clone(st.Files), st.envPaths()...)
}

func Simple(f Files) StackBundle {
	return StackBundle{Files: []StackFile{{Path: defaultFile, Kind: KindCompose, Content: f.Compose}, {Path: defaultEnv, Kind: KindEnv, Content: f.Env}}}
}

func (b StackBundle) simpleIndex() (int, int) {
	compose, env := -1, -1
	for i, f := range b.Files {
		switch {
		case f.Kind == KindCompose && f.Path == defaultFile:
			compose = i
		case f.Kind == KindEnv && f.Path == defaultEnv:
			env = i
		}
	}
	return compose, env
}

func (b StackBundle) Simple() Files {
	var f Files
	c, e := b.simpleIndex()
	if c >= 0 {
		f.Compose = b.Files[c].Content
	}
	if e >= 0 {
		f.Env = b.Files[e].Content
	}
	return f
}

func (b StackBundle) WithSimple(f Files) (StackBundle, error) {
	if len(b.Files) == 0 {
		return Simple(f), nil
	}
	out := b.clone()
	c, e := out.simpleIndex()
	if c < 0 || e < 0 {
		return b, invalid("files", "the stack has no %s and %s, the files the library writes", defaultFile, defaultEnv)
	}
	out.Files[c].Content = f.Compose
	out.Files[e].Content = f.Env
	return out, nil
}

func (b StackBundle) Hash() string { return b.normalized().hash() }

func (b StackBundle) clone() StackBundle {
	return StackBundle{Files: slices.Clone(b.Files)}
}

func (b StackBundle) normalized() StackBundle {
	out := b.clone()
	for i := range out.Files {
		out.Files[i].Content = normalizeText(out.Files[i].Content)
	}
	return out
}

func (b StackBundle) hash() string {
	h := sha256.New()
	for _, f := range b.Files {
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00%d\n", f.Path, f.Kind, len(f.Content))
		h.Write([]byte(f.Content))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (st StackSetup) check(b StackBundle) error {
	want := st.skeleton()
	same := len(want) == len(b.Files)
	for i := 0; same && i < len(want); i++ {
		same = want[i].Path == b.Files[i].Path && want[i].Kind == b.Files[i].Kind
	}
	if same {
		return nil
	}
	names := make([]string, len(want))
	for i, f := range want {
		names[i] = f.Path
	}
	return invalid("files", "the stack files are %s, in this order", strings.Join(names, ", "))
}

func localPath(dir, p string) (string, bool) {
	if filepath.IsAbs(p) {
		rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
		if err != nil {
			return "", false
		}
		p = rel
	}
	p = filepath.ToSlash(filepath.Clean(p))
	return p, filepath.IsLocal(p)
}

func readInRoot(root *os.Root, name string) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	buf, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return "", err
	}
	if len(buf) > maxFileSize {
		return "", fmt.Errorf("%s is larger than %d KiB", name, maxFileSize>>10)
	}
	return string(buf), nil
}

func (s *Service) readBundle(row db.Stack) (StackBundle, error) {
	st := setupOf(row)
	out := StackBundle{Files: st.skeleton()}
	root, err := os.OpenRoot(row.Dir)
	if err != nil {
		return out, err
	}
	defer func() { _ = root.Close() }()
	for i, f := range out.Files {
		c, err := readInRoot(root, f.Path)
		if err != nil {
			if f.Kind == KindEnv && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return out, fmt.Errorf("%s: %w", f.Path, err)
		}
		out.Files[i].Content = c
	}
	return out, nil
}

func (s *Service) writeBundle(row db.Stack, b StackBundle) error {
	if err := os.MkdirAll(row.Dir, 0o750); err != nil {
		return err
	}
	if row.Source == "manual" {
		if err := s.chownRootless(row); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(row.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	implicit := len(setupOf(row).EnvFiles) == 0
	for _, f := range b.Files {
		if f.Kind == KindEnv && implicit && f.Content == "" {
			if err := root.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%s: %w", f.Path, err)
			}
			continue
		}
		mode := os.FileMode(0o640)
		if f.Kind == KindEnv {
			mode = 0o600
		}
		if err := writeInRoot(root, f.Path, []byte(f.Content), mode, s.chown != nil); err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
	}
	return nil
}

func ownerOf(fi os.FileInfo) (int, int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

func mkdirOwned(root *os.Root, dir string, chown bool) error {
	var missing []string
	parent := dir
	for parent != "." {
		if _, err := root.Lstat(parent); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, parent)
		parent = path.Dir(parent)
	}
	if len(missing) == 0 {
		return nil
	}
	if err := root.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if !chown {
		return nil
	}
	pi, err := root.Stat(parent)
	if err != nil {
		return err
	}
	uid, gid, ok := ownerOf(pi)
	if !ok {
		return nil
	}
	for _, d := range missing {
		if err := root.Lchown(d, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func writeInRoot(root *os.Root, name string, data []byte, mode os.FileMode, chown bool) error {
	uid, gid, own := 0, 0, false
	dir := path.Dir(name)
	switch fi, err := root.Lstat(name); {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return errors.New("not a regular file")
		}
		mode = fi.Mode().Perm()
		uid, gid, own = ownerOf(fi)
	case errors.Is(err, os.ErrNotExist):
		if err := mkdirOwned(root, dir, chown); err != nil {
			return err
		}
		if di, err := root.Stat(dir); err == nil {
			uid, gid, own = ownerOf(di)
		}
	default:
		return err
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	tmp := path.Join(dir, "."+path.Base(name)+"."+hex.EncodeToString(rnd[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if chown && own {
		if err := f.Chown(uid, gid); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

func activeProfiles(ctx context.Context, row db.Stack, st StackSetup, b StackBundle, pr *project) ([]string, error) {
	all := st
	all.Profiles = []string{"*"}
	p, err := loadBundle(ctx, projectOf(row), row.Dir, all, b)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	var multi [][]string
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		svc := p.Services[name]
		if !slices.ContainsFunc(pr.services[name], func(c StackContainer) bool { return !c.oneoff }) {
			continue
		}
		switch len(svc.Profiles) {
		case 0:
		case 1:
			set[svc.Profiles[0]] = true
		default:
			multi = append(multi, svc.Profiles)
		}
	}
	for _, pfs := range multi {
		if !slices.ContainsFunc(pfs, func(pf string) bool { return set[pf] || slices.Contains(st.Profiles, pf) }) {
			set[pfs[0]] = true
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}
