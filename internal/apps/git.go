package apps

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-git/go-git/v5/storage/filesystem"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/memory"
	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/await"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Credentials struct {
	PrivateKey []byte
	Token      string
	HostKey    string
	seen       atomic.Pointer[string]
}

func (c *Credentials) Seen() string {
	if key := c.seen.Load(); key != nil {
		return *key
	}
	return ""
}

func (c *Credentials) hostKeyCallback(_ string, _ net.Addr, key ssh.PublicKey) error {
	got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	c.seen.Store(&got)
	if c.HostKey == "" || c.HostKey == got {
		return nil
	}
	return fmt.Errorf("%w (now %s %s); confirm it with the git provider, then trust the new key in the app settings", errHostKeyChanged, key.Type(), ssh.FingerprintSHA256(key))
}

func (c *Credentials) auth(src AppSource) (transport.AuthMethod, error) {
	switch src.Auth {
	case "key":
		if len(c.PrivateKey) == 0 {
			return nil, errors.New("the deploy key is missing")
		}
		user := "git"
		if m := scpRe.FindStringSubmatch(src.URL); m != nil {
			user = m[1]
		} else if ep, err := transport.NewEndpoint(src.URL); err == nil && ep.User != "" {
			user = ep.User
		}
		pk, err := gitssh.NewPublicKeys(user, c.PrivateKey, "")
		if err != nil {
			return nil, err
		}
		pk.HostKeyCallback = c.hostKeyCallback
		return pk, nil
	case "token", AuthGitHubApp:
		if c.Token == "" {
			return nil, errors.New("the access token is missing")
		}
		return &githttp.BasicAuth{Username: tokenUser(src.Provider), Password: c.Token}, nil
	}
	return nil, nil
}

func tokenUser(provider string) string {
	switch provider {
	case "github":
		return "x-access-token"
	case "gitlab":
		return "oauth2"
	case "bitbucket":
		return "x-token-auth"
	}
	return "git"
}

type SourceRefs struct {
	Default  string   `json:"default,omitempty" doc:"Branch HEAD points to"`
	Branches []string `json:"branches"`
	Tags     []string `json:"tags"`
	HostKey  string   `json:"host_key,omitempty" doc:"SSH host key seen during the check; pass it when saving the app to pin it"`
	Found    bool     `json:"found" doc:"The configured branch exists, or a tag matches the pattern"`
}

func ListRefs(ctx context.Context, src AppSource, cred *Credentials) (*SourceRefs, error) {
	am, err := cred.auth(src)
	if err != nil {
		return &SourceRefs{Branches: []string{}, Tags: []string{}}, err
	}
	rem := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{src.URL}})
	refs, err := await.Do(ctx, func() ([]*plumbing.Reference, error) {
		return rem.ListContext(ctx, &git.ListOptions{Auth: am, PeelingOption: git.AppendPeeled})
	})
	out := &SourceRefs{Branches: []string{}, Tags: []string{}, HostKey: cred.Seen()}
	if err != nil {
		return out, gitErr(err)
	}
	for _, r := range refs {
		n := r.Name()
		switch {
		case n == plumbing.HEAD && r.Type() == plumbing.SymbolicReference:
			out.Default = r.Target().Short()
		case n.IsBranch():
			out.Branches = append(out.Branches, n.Short())
		case n.IsTag() && !strings.HasSuffix(n.String(), "^{}"):
			out.Tags = append(out.Tags, n.Short())
		}
	}
	slices.Sort(out.Branches)
	slices.Sort(out.Tags)
	switch src.Trigger {
	case "tag":
		out.Found = latestTag(out.Tags, src.Branch) != ""
	default:
		out.Found = slices.Contains(out.Branches, src.Branch)
	}
	return out, nil
}

func RemoteHashes(ctx context.Context, src AppSource, cred *Credentials) (map[string]string, error) {
	am, err := cred.auth(src)
	if err != nil {
		return nil, err
	}
	rem := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{src.URL}})
	ctx, cancel := context.WithTimeout(ctx, refsTimeout)
	defer cancel()
	refs, err := await.Do(ctx, func() ([]*plumbing.Reference, error) {
		return rem.ListContext(ctx, &git.ListOptions{Auth: am, PeelingOption: git.AppendPeeled})
	})
	if err != nil {
		return nil, gitErr(err)
	}
	out := map[string]string{}
	for _, r := range refs {
		if r.Type() != plumbing.HashReference {
			continue
		}
		name := r.Name().String()
		if peeled, ok := strings.CutSuffix(name, "^{}"); ok {
			out[peeled] = r.Hash().String()
			continue
		}
		if _, ok := out[name]; !ok {
			out[name] = r.Hash().String()
		}
	}
	return out, nil
}

func latestTag(tags []string, pattern string) string {
	var best string
	for _, t := range tags {
		if ok, _ := path.Match(pattern, t); ok && (best == "" || versionLess(best, t)) {
			best = t
		}
	}
	return best
}

func versionLess(a, b string) bool {
	pa, pb := splitVersion(a), splitVersion(b)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if pa[i] != pb[i] {
			if len(pa[i]) != len(pb[i]) && isDigits(pa[i]) && isDigits(pb[i]) {
				return len(pa[i]) < len(pb[i])
			}
			return pa[i] < pb[i]
		}
	}
	return len(pa) < len(pb)
}

func splitVersion(s string) []string {
	var out []string
	cur := ""
	digit := false
	for i, r := range s {
		d := r >= '0' && r <= '9'
		if i > 0 && d != digit {
			out = append(out, strings.TrimLeft(cur, "0"))
			cur = ""
		}
		digit = d
		cur += string(r)
	}
	return append(out, cur)
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type Commit struct {
	SHA     string
	Message string
	Full    string
	Author  string
	Ref     string
	Tree    string
}

func watchTree(c *object.Commit, watched []string) (string, error) {
	if len(watched) == 0 {
		return "", nil
	}
	t, err := c.Tree()
	if err != nil {
		return "", err
	}
	globs := map[string][]string{}
	for _, w := range watched {
		if strings.ContainsAny(w, "*?[") {
			globs[w] = nil
		}
	}
	if len(globs) > 0 {
		walk := object.NewTreeWalker(t, true, nil)
		defer walk.Close()
		for {
			name, e, err := walk.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", err
			}
			if !e.Mode.IsFile() {
				continue
			}
			for w, lines := range globs {
				if watches(w, name) {
					globs[w] = append(lines, fmt.Sprintf("%s %s %s\n", w, name, e.Hash))
				}
			}
		}
	}
	h := sha256.New()
	for _, w := range watched {
		if lines, ok := globs[w]; ok {
			for _, l := range lines {
				fmt.Fprint(h, l)
			}
			continue
		}
		e, err := t.FindEntry(w)
		if err != nil {
			fmt.Fprintf(h, "%s -\n", w)
			continue
		}
		fmt.Fprintf(h, "%s %s\n", w, e.Hash)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var checkouts sync.WaitGroup

func Checkout(ctx context.Context, dir string, src AppSource, ref string, cred *Credentials, progress io.Writer) (*Commit, error) {
	am, err := cred.auth(src)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(parent, "."+filepath.Base(dir)+".clone-")
	if err != nil {
		return nil, err
	}
	c, err := owned(ctx, &checkouts, func() (*Commit, error) {
		return checkout(ctx, stage, src, ref, am, progress)
	}, func() { _ = os.RemoveAll(stage) })
	if err != nil {
		if ctx.Err() != nil {
			return nil, gitErr(ctx.Err())
		}
		return nil, err
	}
	if err := place(stage, dir); err != nil {
		_ = os.RemoveAll(stage)
		return nil, err
	}
	return c, nil
}

func owned[T any](ctx context.Context, wg *sync.WaitGroup, work func() (T, error), drop func()) (T, error) {
	type result struct {
		value T
		err   error
	}
	var mu sync.Mutex
	abandoned := false
	done := make(chan result, 1)
	wg.Go(func() {
		v, err := work()
		mu.Lock()
		lost := err != nil || abandoned
		done <- result{v, err}
		mu.Unlock()
		if lost {
			drop()
		}
	})
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
	}
	mu.Lock()
	abandoned = true
	finished := false
	select {
	case r := <-done:
		finished = r.err == nil
	default:
	}
	mu.Unlock()
	if finished {
		drop()
	}
	var zero T
	return zero, ctx.Err()
}

func place(stage, dir string) error {
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(stage, dir)
}

func checkout(ctx context.Context, dir string, src AppSource, ref string, am transport.AuthMethod, progress io.Writer) (*Commit, error) {
	var repo *git.Repository
	var err error
	if strings.HasPrefix(ref, "refs/") {
		repo, err = fetchRef(ctx, dir, src.URL, plumbing.ReferenceName(ref), am, progress)
	} else {
		repo, err = cloneRef(ctx, dir, src, ref, am, progress)
	}
	if err != nil {
		return nil, gitErr(err)
	}
	if src.Submodules {
		if err := checkLinks(dir); err != nil {
			return nil, err
		}
		if err := updateSubmodules(ctx, repo, src.URL, am, submoduleDepth); err != nil {
			return nil, gitErr(err)
		}
	}
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	c, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	msg, _, _ := strings.Cut(strings.TrimSpace(c.Message), "\n")
	tree, err := watchTree(c, src.watched())
	if err != nil {
		return nil, err
	}
	if err := removeGitDirs(dir); err != nil {
		return nil, err
	}
	if err := checkLinks(dir); err != nil {
		return nil, err
	}
	if err := readableTree(dir); err != nil {
		return nil, err
	}
	return &Commit{SHA: c.Hash.String(), Message: textx.Clip(msg, 200), Full: c.Message, Author: c.Author.Name, Ref: ref, Tree: tree}, nil
}

func cloneRef(ctx context.Context, dir string, src AppSource, ref string, am transport.AuthMethod, progress io.Writer) (*git.Repository, error) {
	names := []plumbing.ReferenceName{plumbing.NewBranchReferenceName(ref), plumbing.NewTagReferenceName(ref)}
	if src.Trigger == "tag" {
		slices.Reverse(names)
	}
	var err error
	for i, name := range names {
		if i > 0 {
			if err := os.RemoveAll(dir); err != nil {
				return nil, err
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, err
			}
		}
		var repo *git.Repository
		repo, err = git.PlainCloneContext(ctx, dir, false, &git.CloneOptions{
			URL: src.URL, Auth: am, ReferenceName: name, SingleBranch: true, Depth: 1, Tags: git.NoTags, RecurseSubmodules: git.NoRecurseSubmodules, Progress: progress,
		})
		if err == nil {
			return repo, nil
		}
		if !errors.Is(gitErr(err), errRefNotFound) {
			return nil, err
		}
	}
	return nil, err
}

func removeGitDirs(dir string) error {
	var found []string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Name() == ".git" {
			found = append(found, p)
			if e.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range found {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}

func fetchRef(ctx context.Context, dir, url string, ref plumbing.ReferenceName, am transport.AuthMethod, progress io.Writer) (*git.Repository, error) {
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		return nil, err
	}
	if _, err := repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{url}}); err != nil {
		return nil, err
	}
	local := plumbing.NewBranchReferenceName("preview")
	err = repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin", Auth: am, Depth: 1, Tags: git.NoTags, Progress: progress,
		RefSpecs: []config.RefSpec{config.RefSpec("+" + ref.String() + ":" + local.String())},
	})
	if err != nil {
		return nil, err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: local}); err != nil {
		return nil, err
	}
	return repo, nil
}

const submoduleDepth = 5

var refsTimeout = 30 * time.Second

func SetRefsTimeout(d time.Duration) {
	if d > 0 {
		refsTimeout = d
	}
}

func updateSubmodule(ctx context.Context, sm *git.Submodule, opts *git.SubmoduleUpdateOptions) error {
	return sm.UpdateContext(ctx, opts)
}

func updateSubmodules(ctx context.Context, repo *git.Repository, remote string, am transport.AuthMethod, depth int) error {
	if depth == 0 {
		return nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	subs, err := wt.Submodules()
	if err != nil {
		return err
	}
	host, _ := repoPath(remote)
	for _, sm := range subs {
		cfg := sm.Config()
		auth, err := submoduleAuth(cfg.URL, host, am)
		if err != nil {
			return fmt.Errorf("submodule %s: %w", cfg.Path, err)
		}
		if err := updateSubmodule(ctx, sm, &git.SubmoduleUpdateOptions{Init: true, Auth: auth, Depth: 1}); err != nil {
			if err := resetSubmodule(repo, wt.Filesystem.Root(), cfg.Name, cfg.Path); err != nil {
				return fmt.Errorf("submodule %s: %w", cfg.Path, err)
			}
			if err := updateSubmodule(ctx, sm, &git.SubmoduleUpdateOptions{Init: true, Auth: auth}); err != nil {
				return fmt.Errorf("submodule %s: %w", cfg.Path, err)
			}
		}
		r, err := sm.Repository()
		if err != nil {
			return fmt.Errorf("submodule %s: %w", cfg.Path, err)
		}
		next := cfg.URL
		if relativeURL(next) {
			next = remote
		}
		if err := updateSubmodules(ctx, r, next, auth, depth-1); err != nil {
			return err
		}
	}
	return nil
}

func resetSubmodule(repo *git.Repository, root, name, path string) error {
	if !filepath.IsLocal(filepath.FromSlash(name)) || !filepath.IsLocal(filepath.FromSlash(path)) {
		return fmt.Errorf("submodule name %q or path %q leaves the repository", name, path)
	}
	st, ok := repo.Storer.(*filesystem.Storage)
	if !ok {
		return errors.New("unexpected repository storage")
	}
	if err := removeWithin(st.Filesystem().Root(), filepath.Join("modules", filepath.FromSlash(name)), false); err != nil {
		return err
	}
	return removeWithin(root, filepath.FromSlash(path), true)
}

func removeWithin(dir, name string, recreate bool) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	if err := r.RemoveAll(name); err != nil {
		return err
	}
	if recreate {
		return r.MkdirAll(name, 0o755)
	}
	return nil
}

func relativeURL(u string) bool {
	return strings.HasPrefix(u, "./") || strings.HasPrefix(u, "../")
}

func submoduleAuth(raw, host string, am transport.AuthMethod) (transport.AuthMethod, error) {
	if relativeURL(raw) {
		return am, nil
	}
	ssh, err := checkURL(raw)
	if err != nil {
		return nil, errors.New("only ssh, https and relative submodule URLs are allowed")
	}
	h, _ := repoPath(raw)
	if !strings.EqualFold(h, host) {
		if ssh {
			return nil, fmt.Errorf("%s is on another host; use an https URL for public submodules", raw)
		}
		return nil, nil
	}
	if _, isSSH := am.(*gitssh.PublicKeys); isSSH != ssh {
		return nil, nil
	}
	return am, nil
}

const maxLinkHops = 64

func checkLinks(dir string) error {
	root := filepath.Clean(dir)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		ok, err := linkInside(root, p)
		if err != nil {
			return err
		}
		if !ok {
			rel, _ := filepath.Rel(root, p)
			return fmt.Errorf("symlink %s points outside the repository", filepath.ToSlash(rel))
		}
		return nil
	})
}

func pathParts(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == os.PathSeparator })
}

func linkInside(root, link string) (bool, error) {
	rel, err := filepath.Rel(root, filepath.Dir(link))
	if err != nil {
		return false, err
	}
	done := pathParts(rel)
	if rel == "." {
		done = nil
	}
	todo := []string{filepath.Base(link)}
	hops := 0
	for len(todo) > 0 {
		part := todo[0]
		todo = todo[1:]
		switch part {
		case ".":
			continue
		case "..":
			if len(done) == 0 {
				return false, nil
			}
			done = done[:len(done)-1]
			continue
		}
		next := filepath.Join(root, filepath.Join(done...), part)
		fi, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			done = append(done, part)
			continue
		}
		if err != nil {
			return false, err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			done = append(done, part)
			continue
		}
		if hops++; hops > maxLinkHops {
			return false, nil
		}
		target, err := os.Readlink(next)
		if err != nil {
			return false, err
		}
		if filepath.IsAbs(target) {
			target = filepath.Clean(target)
			if !inside(root, target) {
				return false, nil
			}
			inner, err := filepath.Rel(root, target)
			if err != nil {
				return false, err
			}
			done, target = nil, inner
		}
		todo = append(pathParts(target), todo...)
	}
	return true, nil
}

func ResolveTag(ctx context.Context, src AppSource, cred *Credentials) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, refsTimeout)
	defer cancel()
	refs, err := ListRefs(ctx, src, cred)
	if err != nil {
		return "", err
	}
	t := latestTag(refs.Tags, src.Branch)
	if t == "" {
		return "", fmt.Errorf("no tag matches %s", src.Branch)
	}
	return t, nil
}

var (
	errRefNotFound    = errors.New("the branch or tag was not found")
	errHostKeyChanged = errors.New("the SSH host key changed")
)

func gitErr(err error) error {
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired), errors.Is(err, transport.ErrAuthorizationFailed):
		return errors.New("access denied: check the deploy key or token permissions")
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return errors.New("repository not found or no access")
	case errors.Is(err, transport.ErrEmptyRemoteRepository):
		return errors.New("the repository is empty")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("the git server did not answer in time")
	}
	var nf git.NoMatchingRefSpecError
	if errors.As(err, &nf) {
		return errRefNotFound
	}
	msg := err.Error()
	if strings.Contains(msg, "unable to authenticate") || strings.Contains(msg, "handshake failed") && strings.Contains(msg, "no supported methods") {
		return errors.New("access denied: add the deploy key to the repository")
	}
	if strings.Contains(msg, "couldn't find remote ref") || strings.Contains(msg, "reference not found") {
		return errRefNotFound
	}
	return err
}

func maskForms(secret string) []string {
	forms := []string{secret, url.QueryEscape(secret), url.PathEscape(secret), base64.StdEncoding.EncodeToString([]byte(secret))}
	if strings.ContainsAny(secret, "\r\n") {
		for line := range strings.Lines(secret) {
			forms = append(forms, strings.TrimSpace(line))
		}
	}
	return forms
}

func maskSecrets(secrets []string) func([]byte) []byte {
	seen := map[string]bool{}
	for _, s := range secrets {
		if len(s) < 4 {
			continue
		}
		for _, f := range maskForms(s) {
			if len(f) >= 4 {
				seen[f] = true
			}
		}
	}
	forms := slices.SortedFunc(maps.Keys(seen), func(a, b string) int {
		return cmp.Or(len(b)-len(a), strings.Compare(a, b))
	})
	list := make([][]byte, len(forms))
	for i, f := range forms {
		list[i] = []byte(f)
	}
	return func(b []byte) []byte {
		for _, s := range list {
			b = bytes.ReplaceAll(b, s, []byte("••••••"))
		}
		return b
	}
}
