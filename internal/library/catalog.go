package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/await"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/systasks"
)

const (
	CatalogBuiltin = "builtin"
	CatalogLocal   = "local"

	IndexFile     = "index.json"
	SignatureFile = "index.json.minisig"
	maxManifest   = 256 << 10
)

//go:embed builtin
var builtinFS embed.FS

type IndexEntry struct {
	Slug    string `json:"slug"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type Index struct {
	Version int          `json:"version"`
	Apps    []IndexEntry `json:"apps"`
}

type LibraryCatalog struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Kind      string     `json:"kind" enum:"builtin,git,local"`
	URL       string     `json:"url,omitempty"`
	Branch    string     `json:"branch,omitempty"`
	PublicKey string     `json:"public_key,omitempty"`
	Commit    string     `json:"commit,omitempty"`
	SyncedAt  *time.Time `json:"synced_at,omitempty"`
	Error     string     `json:"error,omitempty"`
	Apps      int        `json:"apps"`
}

type LibraryCatalogInput struct {
	Name      string `json:"name" minLength:"1" maxLength:"60"`
	URL       string `json:"url" maxLength:"512" doc:"HTTPS URL of a public git repository with index.json, index.json.minisig and apps/<slug>/app.yaml"`
	Branch    string `json:"branch,omitempty" maxLength:"200" doc:"Default branch when empty"`
	PublicKey string `json:"public_key" maxLength:"512" doc:"minisign public key that signs index.json"`
}

type LibraryApp struct {
	Catalog     string          `json:"catalog"`
	CatalogName string          `json:"catalog_name"`
	Manifest    LibraryManifest `json:"manifest"`
	Params      []LibraryParam  `json:"params"`
	Installed   int             `json:"installed" doc:"Installs of this app"`
}

func loadBuiltin() (map[string]*LibraryManifest, error) {
	out := map[string]*LibraryManifest{}
	entries, err := fs.ReadDir(builtinFS, "builtin")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m, _, err := dirManifest(builtinFS, "builtin", e.Name())
		if err != nil {
			return nil, err
		}
		out[m.Slug] = m
	}
	return out, nil
}

func (s *Service) manifestRaw(ctx context.Context, catalog, slug string) (string, error) {
	if catalog == CatalogBuiltin {
		if _, ok := s.builtin[slug]; !ok {
			return "", ErrNotFound
		}
		raw, err := builtinFS.ReadFile(path.Join("builtin", slug, "app.yaml"))
		return string(raw), err
	}
	r, err := s.deps.Store.Q.GetLibraryApp(ctx, db.GetLibraryAppParams{CatalogID: catalog, Slug: slug})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return r.Manifest, err
}

func catalogView(r db.LibraryCatalog, apps int) LibraryCatalog {
	c := LibraryCatalog{ID: r.ID, Name: r.Name, Kind: "git", URL: r.Url, Branch: r.Branch, PublicKey: r.PublicKey, Commit: r.CommitSha, Error: r.Error, Apps: apps}
	if r.SyncedAt.Valid {
		t := r.SyncedAt.Time
		c.SyncedAt = &t
	}
	return c
}

func (s *Service) Catalogs(ctx context.Context) ([]LibraryCatalog, error) {
	rows, err := s.deps.Store.Q.ListLibraryCatalogs(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	apps, err := s.deps.Store.Q.ListLibraryApps(ctx)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, a := range apps {
		count[a.CatalogID]++
	}
	out := []LibraryCatalog{
		{ID: CatalogBuiltin, Name: "Ingrest", Kind: "builtin", Apps: len(s.builtin)},
		{ID: CatalogLocal, Name: "Local", Kind: "local", Apps: count[CatalogLocal]},
	}
	for _, r := range rows {
		out = append(out, catalogView(r, count[r.ID]))
	}
	return out, nil
}

func (in *LibraryCatalogInput) normalize() error {
	in.Name, in.URL, in.Branch, in.PublicKey = strings.TrimSpace(in.Name), strings.TrimSpace(in.URL), strings.TrimSpace(in.Branch), strings.TrimSpace(in.PublicKey)
	if in.Name == "" {
		return invalid("name", "required")
	}
	u, err := url.Parse(in.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return invalid("url", "use the https URL of a public git repository")
	}
	if in.Branch != "" && (strings.ContainsAny(in.Branch, " ~^:?*[\\") || strings.Contains(in.Branch, "..")) {
		return invalid("branch", "invalid branch name")
	}
	if _, err := minisign.ParsePublicKey(in.PublicKey); err != nil {
		return invalid("public_key", "%s", err.Error())
	}
	return nil
}

func (s *Service) CreateCatalog(ctx context.Context, in LibraryCatalogInput) (*LibraryCatalog, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	id := uuid.Must(uuid.NewV7()).String()
	if err := s.deps.Store.Q.InsertLibraryCatalog(ctx, db.InsertLibraryCatalogParams{ID: id, NodeID: store.LocalNode, Name: in.Name, Url: in.URL, Branch: in.Branch, PublicKey: in.PublicKey, CreatedAt: store.Now()}); err != nil {
		if store.IsUniqueViolation(err) {
			return nil, invalid("url", "this repository is already added")
		}
		return nil, err
	}
	s.changed("catalog")
	return s.catalog(ctx, id)
}

func (s *Service) catalog(ctx context.Context, id string) (*LibraryCatalog, error) {
	list, err := s.Catalogs(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		if c.ID == id {
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (s *Service) UpdateCatalog(ctx context.Context, id string, in LibraryCatalogInput) (*LibraryCatalog, error) {
	r, err := s.deps.Store.Q.GetLibraryCatalog(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := in.normalize(); err != nil {
		return nil, err
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if r, err = q.GetLibraryCatalog(ctx, id); err != nil {
			return err
		}
		if err := q.UpdateLibraryCatalog(ctx, db.UpdateLibraryCatalogParams{Name: in.Name, Url: in.URL, Branch: in.Branch, PublicKey: in.PublicKey, ID: r.ID}); err != nil {
			return err
		}
		if in.URL == r.Url && in.PublicKey == r.PublicKey && in.Branch == r.Branch {
			return nil
		}
		if err := q.DeleteLibraryCatalogApps(ctx, id); err != nil {
			return err
		}
		return q.SetLibraryCatalogSync(ctx, db.SetLibraryCatalogSyncParams{ID: id})
	})
	if store.IsUniqueViolation(err) {
		return nil, invalid("url", "this repository is already added")
	}
	if err != nil {
		return nil, err
	}
	s.changed("catalog")
	return s.catalog(ctx, id)
}

func (s *Service) DeleteCatalog(ctx context.Context, id string) (string, error) {
	r, err := s.deps.Store.Q.GetLibraryCatalog(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := q.DeleteLibraryCatalogApps(ctx, id); err != nil {
			return err
		}
		return q.DeleteLibraryCatalog(ctx, id)
	})
	if err == nil {
		s.changed("catalog")
	}
	return r.Name, err
}

const catalogSyncEvery = 6 * time.Hour

func (s *Service) SyncTask() systasks.Task {
	return systasks.Task{Key: "library.catalogs", Every: catalogSyncEvery, First: 15 * time.Minute, Pausable: true, Run: func(ctx context.Context, _ bool) error {
		return s.SyncCatalogs(ctx)
	}}
}

func (s *Service) SyncCatalogs(ctx context.Context) error {
	rows, err := s.deps.Store.Q.ListLibraryCatalogs(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		c, err := s.SyncCatalog(ctx, r.ID)
		switch {
		case errors.Is(err, ErrChanged):
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
		case c.Error != "":
			errs = append(errs, fmt.Errorf("%s: %s", r.Name, c.Error))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) SyncCatalog(ctx context.Context, id string) (*LibraryCatalog, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	r, err := s.deps.Store.Q.GetLibraryCatalog(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	commit, apps, serr := s.fetch(ctx, r)
	now := store.Now()
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		cur, err := q.GetLibraryCatalog(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Url != r.Url || cur.Branch != r.Branch || cur.PublicKey != r.PublicKey {
			return ErrChanged
		}
		if serr != nil {
			return q.SetLibraryCatalogSync(ctx, db.SetLibraryCatalogSyncParams{CommitSha: r.CommitSha, SyncedAt: r.SyncedAt, Error: serr.Error(), ID: id})
		}
		if err := q.DeleteLibraryCatalogApps(ctx, id); err != nil {
			return err
		}
		for _, a := range apps {
			if err := q.UpsertLibraryApp(ctx, db.UpsertLibraryAppParams{CatalogID: id, Slug: a.m.Slug, Version: a.m.Version, Manifest: string(a.raw), UpdatedAt: now}); err != nil {
				return err
			}
		}
		return q.SetLibraryCatalogSync(ctx, db.SetLibraryCatalogSyncParams{CommitSha: commit, SyncedAt: sql.NullTime{Time: now, Valid: true}, ID: id})
	})
	if err != nil {
		return nil, err
	}
	s.changed("catalog")
	return s.catalog(ctx, id)
}

type fetched struct {
	m   *LibraryManifest
	raw []byte
}

func (s *Service) fetchCatalog(ctx context.Context, r db.LibraryCatalog) (string, []fetched, error) {
	pk, err := minisign.ParsePublicKey(r.PublicKey)
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	opts := &git.CloneOptions{URL: r.Url, Depth: 1, SingleBranch: true, Tags: git.NoTags}
	if r.Branch != "" {
		opts.ReferenceName = plumbing.NewBranchReferenceName(r.Branch)
	}
	type result struct {
		commit string
		apps   []fetched
	}
	res, err := await.Do(ctx, func() (result, error) {
		dir, err := os.MkdirTemp(s.deps.Data, "catalog-")
		if err != nil {
			return result{}, err
		}
		defer os.RemoveAll(dir)
		repo, err := git.PlainCloneContext(ctx, dir, false, opts)
		if err != nil {
			return result{}, fmt.Errorf("clone: %w", err)
		}
		head, err := repo.Head()
		if err != nil {
			return result{}, err
		}
		commit, apps, err := s.readCatalogDir(ctx, dir, pk, head.Hash().String())
		return result{commit, apps}, err
	})
	if err != nil {
		return "", nil, err
	}
	return res.commit, res.apps, nil
}

func (s *Service) readCatalogDir(ctx context.Context, dir string, pk *minisign.PublicKey, commit string) (string, []fetched, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = root.Close() }()
	idx, err := readLimited(root, IndexFile, 1<<20)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", IndexFile, err)
	}
	sig, err := readLimited(root, SignatureFile, 4096)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", SignatureFile, err)
	}
	if err := pk.Verify(idx, string(sig)); err != nil {
		return "", nil, fmt.Errorf("index signature: %w", err)
	}
	var index Index
	if err := json.Unmarshal(idx, &index); err != nil {
		return "", nil, fmt.Errorf("%s: %w", IndexFile, err)
	}
	if index.Version != 1 {
		return "", nil, fmt.Errorf("unsupported index version %d", index.Version)
	}
	var out []fetched
	seen := map[string]bool{}
	for _, e := range index.Apps {
		if !slugRe.MatchString(e.Slug) || seen[e.Slug] {
			return "", nil, fmt.Errorf("index: bad or duplicate slug %q", e.Slug)
		}
		seen[e.Slug] = true
		raw, err := readLimited(root, filepath.Join("apps", e.Slug, "app.yaml"), maxManifest)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", e.Slug, err)
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != strings.ToLower(e.SHA256) {
			return "", nil, fmt.Errorf("%s: app.yaml does not match the signed index", e.Slug)
		}
		m, err := ParseManifest(raw)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", e.Slug, err)
		}
		if m.Slug != e.Slug || m.Version != e.Version {
			return "", nil, fmt.Errorf("%s: slug or version differs from the index", e.Slug)
		}
		if err := m.Validate(ctx, true); err != nil {
			return "", nil, fmt.Errorf("%s: %w", e.Slug, err)
		}
		out = append(out, fetched{m: m, raw: raw})
	}
	return commit, out, nil
}

func readLimited(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, errors.New("not a regular file or too large")
	}
	buf := make([]byte, fi.Size())
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func dirManifest(fsys fs.FS, dir, name string) (*LibraryManifest, []byte, error) {
	raw, err := fs.ReadFile(fsys, path.Join(dir, name, "app.yaml"))
	if err != nil {
		return nil, nil, err
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name, err)
	}
	if m.Slug != name {
		return nil, nil, fmt.Errorf("%s: slug %s differs from the directory name", name, m.Slug)
	}
	return m, raw, nil
}

func BuildIndex(dir string) ([]byte, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "apps"))
	if err != nil {
		return nil, err
	}
	idx := Index{Version: 1, Apps: []IndexEntry{}}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m, raw, err := dirManifest(os.DirFS(filepath.Clean(dir)), "apps", e.Name())
		if err != nil {
			return nil, err
		}
		if err := m.Validate(context.Background(), true); err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		sum := sha256.Sum256(raw)
		idx.Apps = append(idx.Apps, IndexEntry{Slug: m.Slug, Version: m.Version, SHA256: hex.EncodeToString(sum[:])})
	}
	sort.Slice(idx.Apps, func(i, j int) bool { return idx.Apps[i].Slug < idx.Apps[j].Slug })
	return json.MarshalIndent(idx, "", "  ")
}

func (s *Service) manifest(ctx context.Context, catalog, slug string) (*LibraryManifest, string, error) {
	if catalog == CatalogBuiltin {
		m, ok := s.builtin[slug]
		if !ok {
			return nil, "", ErrNotFound
		}
		cp := *m
		return &cp, "Ingrest", nil
	}
	r, err := s.deps.Store.Q.GetLibraryApp(ctx, db.GetLibraryAppParams{CatalogID: catalog, Slug: slug})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	m, err := ParseManifest([]byte(r.Manifest))
	if err != nil {
		return nil, "", err
	}
	name := "Local"
	if catalog != CatalogLocal {
		c, err := s.deps.Store.Q.GetLibraryCatalog(ctx, catalog)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, "", err
		}
		if err == nil {
			name = c.Name
		}
	}
	return m, name, nil
}

func (s *Service) Apps(ctx context.Context) ([]LibraryApp, error) {
	installs, err := s.deps.Store.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, i := range installs {
		count[i.CatalogID+"/"+i.Slug]++
	}
	var out []LibraryApp
	for _, m := range s.builtin {
		out = append(out, LibraryApp{Catalog: CatalogBuiltin, CatalogName: "Ingrest", Manifest: *m, Params: m.ParamList(), Installed: count[CatalogBuiltin+"/"+m.Slug]})
	}
	rows, err := s.deps.Store.Q.ListLibraryApps(ctx)
	if err != nil {
		return nil, err
	}
	cats, err := s.deps.Store.Q.ListLibraryCatalogs(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	names := map[string]string{CatalogLocal: "Local"}
	for _, c := range cats {
		names[c.ID] = c.Name
	}
	for _, r := range rows {
		name, ok := names[r.CatalogID]
		if !ok {
			continue
		}
		m, err := ParseManifest([]byte(r.Manifest))
		if err != nil {
			if _, seen := s.broken.LoadOrStore(r.CatalogID+"/"+r.Slug+"@"+r.Version, true); !seen {
				slog.Warn("library app skipped: its stored app.yaml does not parse", "catalog", name, "slug", r.Slug, "err", err)
			}
			continue
		}
		out = append(out, LibraryApp{Catalog: r.CatalogID, CatalogName: name, Manifest: *m, Params: m.ParamList(), Installed: count[r.CatalogID+"/"+m.Slug]})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Manifest.Name != out[j].Manifest.Name {
			return strings.ToLower(out[i].Manifest.Name) < strings.ToLower(out[j].Manifest.Name)
		}
		return out[i].Catalog < out[j].Catalog
	})
	return out, nil
}

func (s *Service) SaveLocalApp(ctx context.Context, raw string, replace bool) (*LibraryApp, error) {
	if len(raw) > maxManifest {
		return nil, invalid("manifest", "app.yaml is larger than 256 KiB")
	}
	m, err := ParseManifest([]byte(raw))
	if err != nil {
		return nil, err
	}
	if err := m.Validate(ctx, false); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !replace {
		_, err := s.deps.Store.Q.GetLibraryApp(ctx, db.GetLibraryAppParams{CatalogID: CatalogLocal, Slug: m.Slug})
		if err == nil {
			return nil, invalid("slug", "a local app %s exists", m.Slug)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if err := s.deps.Store.Q.UpsertLibraryApp(ctx, db.UpsertLibraryAppParams{CatalogID: CatalogLocal, Slug: m.Slug, Version: m.Version, Manifest: raw, UpdatedAt: store.Now()}); err != nil {
		return nil, err
	}
	s.changed("app")
	return &LibraryApp{Catalog: CatalogLocal, CatalogName: "Local", Manifest: *m, Params: m.ParamList()}, nil
}

func (s *Service) LocalManifest(ctx context.Context, slug string) (string, error) {
	r, err := s.deps.Store.Q.GetLibraryApp(ctx, db.GetLibraryAppParams{CatalogID: CatalogLocal, Slug: slug})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return r.Manifest, err
}

func (s *Service) DeleteLocalApp(ctx context.Context, slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.LocalManifest(ctx, slug); err != nil {
		return err
	}
	installs, err := s.deps.Store.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(installs, func(i db.LibraryInstall) bool { return i.CatalogID == CatalogLocal && i.Slug == slug }) {
		return fmt.Errorf("%w: the app is installed; uninstall it first", ErrInUse)
	}
	if err := s.deps.Store.Q.DeleteLibraryApp(ctx, db.DeleteLibraryAppParams{CatalogID: CatalogLocal, Slug: slug}); err != nil {
		return err
	}
	s.changed("app")
	return nil
}
