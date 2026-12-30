package stacks

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/google/uuid"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/osuser"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

type Runtimes interface {
	All(ctx context.Context) ([]engine.Runtime, []engine.Probe)
}

type Deps struct {
	Engines    Runtimes
	Store      *store.Store
	Box        *secrets.Box
	Registries func(ctx context.Context) ([]compose.RegistryAuth, error)
	Root       string
	Tool       *compose.Tool
	Snapshot   func(ctx context.Context, out io.Writer, runtime, project string, volumes []string) error
	KeyPair    func(ctx context.Context, id string) (string, []byte, error)
	Hasher     Hasher
}

type Service struct {
	checks map[string]appliedCheck
	chown  compose.ChownFunc
	deps   Deps
	mu     sync.Mutex
	runner *jobs.Runner
	live   struct {
		sync.Mutex
		at  time.Time
		prs projectSet
	}
}

const liveFor = 3 * time.Second

func NewService(deps Deps) *Service {
	s := &Service{deps: deps}
	if os.Geteuid() == 0 {
		s.chown = compose.Lchown
	}
	return s
}

func (s *Service) Root() string { return s.deps.Root }

func (s *Service) ComposeVersion(ctx context.Context) string {
	if s.deps.Tool == nil {
		return ""
	}
	return s.deps.Tool.Version(ctx)
}

type project struct {
	runtime    string
	name       string
	dir        string
	file       string
	files      []string
	envFiles   []string
	created    int64
	oneoff     bool
	hashes     map[string][]string
	containers []StackContainer
	services   map[string][]StackContainer
}

func splitList(v string) []string {
	var out []string
	for f := range strings.SplitSeq(v, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func (pr *project) setup() (StackSetup, error) {
	if pr.dir == "" || len(pr.files) == 0 || !filepath.IsAbs(pr.dir) {
		return StackSetup{}, invalid("name", "the project has no compose file labels")
	}
	st := StackSetup{Files: []string{}, EnvFiles: []string{}, Profiles: []string{}}
	for _, f := range pr.files {
		rel, ok := localPath(pr.dir, f)
		if !ok {
			return StackSetup{}, invalid("name", "compose file %s is outside the project directory %s", f, pr.dir)
		}
		st.Files = append(st.Files, rel)
	}
	for _, f := range pr.envFiles {
		rel, ok := localPath(pr.dir, f)
		if !ok {
			return StackSetup{}, invalid("name", "env file %s is outside the project directory %s", f, pr.dir)
		}
		st.EnvFiles = append(st.EnvFiles, rel)
	}
	if slices.Equal(st.EnvFiles, []string{defaultEnv}) {
		st.EnvFiles = []string{}
	}
	if len(st.Files)+len(st.envPaths()) > maxFiles {
		return StackSetup{}, invalid("name", "the project uses more than %d files", maxFiles)
	}
	return st, nil
}

func (s *Service) runtime(ctx context.Context, kind string) (engine.Runtime, error) {
	list, _ := s.deps.Engines.All(ctx)
	for _, rt := range list {
		if kind == "" || rt.Name() == kind {
			if kind == "" && len(list) > 1 {
				return nil, invalid("runtime", "choose a runtime: several are available")
			}
			return rt, nil
		}
	}
	if kind == "" {
		return nil, invalid("runtime", "no container runtime available")
	}
	return nil, invalid("runtime", "runtime %s is not available", kind)
}

const listWait = 6 * time.Second

type projectSet map[string]*project

func projectKey(runtime, name, dir string) string { return runtime + "/" + name + "/" + dir }

func projectOf(row db.Stack) string { return cmp.Or(row.Project, row.Name) }

func (ps projectSet) dirs(runtime, name string) []string {
	var out []string
	for _, pr := range ps {
		if pr.runtime == runtime && pr.name == name {
			out = append(out, pr.dir)
		}
	}
	slices.Sort(out)
	return out
}

func (ps projectSet) of(runtime, name, dir string) *project {
	if pr := ps[projectKey(runtime, name, dir)]; pr != nil {
		return pr
	}
	if dirs := ps.dirs(runtime, name); len(dirs) == 1 && dirs[0] == "" {
		return ps[projectKey(runtime, name, "")]
	}
	return nil
}

func (ps projectSet) forRow(row db.Stack) *project {
	return ps.of(row.Runtime, projectOf(row), row.Dir)
}

func (ps projectSet) others(runtime, name, dir string) []string {
	return slices.DeleteFunc(ps.dirs(runtime, name), func(d string) bool { return d == dir || d == "" })
}

func (s *Service) projects(ctx context.Context) (projectSet, error) {
	list, _ := s.deps.Engines.All(ctx)
	out := projectSet{}
	var errs []error
	for _, rt := range list {
		p, ok := rt.(engine.APIProvider)
		if !ok {
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, listWait)
		res, err := p.API().ContainerList(lctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", LabelProject)})
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rt.Name(), err))
			continue
		}
		for _, c := range res.Items {
			if c.Labels[LabelApp] != "" {
				continue
			}
			name := c.Labels[LabelProject]
			dir := ""
			if d := c.Labels[LabelWorkdir]; d != "" {
				dir = filepath.Clean(d)
			}
			key := projectKey(rt.Name(), name, dir)
			pr := out[key]
			if pr == nil {
				pr = &project{runtime: rt.Name(), name: name, dir: dir, hashes: map[string][]string{}, services: map[string][]StackContainer{}}
				out[key] = pr
			}
			if dir != "" {
				oneoff := c.Labels[LabelOneoff] == "True"
				if pr.created == 0 || pr.oneoff && !oneoff || oneoff == pr.oneoff && c.Created > pr.created {
					pr.created, pr.oneoff = c.Created, oneoff
					pr.files, pr.envFiles = splitList(c.Labels[LabelConfigFiles]), splitList(c.Labels[LabelEnvFiles])
					pr.file = ""
					if len(pr.files) > 0 {
						pr.file = pr.files[0]
					}
				}
			}
			sc := StackContainer{ID: c.ID, State: string(c.State), Image: c.Image, oneoff: c.Labels[LabelOneoff] == "True"}
			if c.NetworkSettings != nil {
				sc.nets = slices.Sorted(maps.Keys(c.NetworkSettings.Networks))
			}
			if len(c.Names) > 0 {
				sc.Name = strings.TrimPrefix(c.Names[0], "/")
			}
			if c.Health != nil {
				sc.Health = string(c.Health.Status)
			}
			if sc.Health == "" {
				switch {
				case strings.Contains(c.Status, "(healthy)"):
					sc.Health = "healthy"
				case strings.Contains(c.Status, "(unhealthy)"):
					sc.Health = "unhealthy"
				case strings.Contains(c.Status, "(health: starting)"), strings.Contains(c.Status, "(starting)"):
					sc.Health = "starting"
				}
			}
			if sc.Health == "none" {
				sc.Health = ""
			}
			svc := c.Labels[LabelService]
			if h := c.Labels[LabelConfigHash]; h != "" && c.Labels[LabelOneoff] != "True" {
				pr.hashes[svc] = append(pr.hashes[svc], h)
			}
			pr.services[svc] = append(pr.services[svc], sc)
			pr.containers = append(pr.containers, sc)
		}
	}
	if len(list) > 0 && len(errs) == len(list) {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func serviceState(cs []StackContainer) string {
	if len(cs) == 0 {
		return "missing"
	}
	running := 0
	for _, c := range cs {
		if c.State == "running" {
			running++
		}
	}
	switch running {
	case len(cs):
		return "running"
	case 0:
		return "stopped"
	}
	return "partial"
}

func summarize(sum *StackSummary, names []string, pr *project) []StackServiceItem {
	items := make([]StackServiceItem, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
		var cs []StackContainer
		if pr != nil {
			cs = pr.services[n]
		}
		items = append(items, StackServiceItem{Name: n, State: serviceState(cs), Containers: nonNil(cs)})
	}
	if pr != nil {
		for _, n := range slices.Sorted(maps.Keys(pr.services)) {
			if !seen[n] {
				items = append(items, StackServiceItem{Name: n, State: "orphan", Containers: pr.services[n]})
			}
		}
	}
	sum.Services = len(names)
	sum.Running = 0
	anyContainer := false
	anyRunning := false
	for _, it := range items {
		if it.State == "running" && seen[it.Name] {
			sum.Running++
		}
		for _, c := range it.Containers {
			anyContainer = true
			if c.State == "running" {
				anyRunning = true
			}
		}
	}
	switch {
	case !anyContainer:
		sum.State = "down"
	case sum.Running == sum.Services && sum.Services > 0:
		sum.State = "running"
	case anyRunning:
		sum.State = "partial"
	default:
		sum.State = "stopped"
	}
	return items
}

func nonNil(cs []StackContainer) []StackContainer {
	if cs == nil {
		return []StackContainer{}
	}
	return cs
}

func (s *Service) List(ctx context.Context) ([]StackSummary, error) {
	rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	prs, err := s.projects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]StackSummary, 0, len(rows)+len(prs))
	owned := map[*project]bool{}
	for _, row := range rows {
		d := s.detail(ctx, row, prs)
		out = append(out, d.StackSummary)
		if pr := prs.forRow(row); pr != nil {
			owned[pr] = true
		}
	}
	for _, pr := range prs {
		if owned[pr] {
			continue
		}
		shared := prs.others(pr.runtime, pr.name, pr.dir)
		for _, r := range rows {
			if r.Runtime == pr.runtime && projectOf(r) == pr.name && r.Dir != pr.dir && !slices.Contains(shared, r.Dir) {
				shared = append(shared, r.Dir)
			}
		}
		slices.Sort(shared)
		sum := StackSummary{Name: pr.name, Project: pr.name, SharedWith: shared, Runtime: pr.runtime, Dir: pr.dir, File: pr.file, Source: "external"}
		if pr.dir != "" && pr.file != "" {
			if rel, err := filepath.Rel(pr.dir, pr.file); err == nil && !strings.HasPrefix(rel, "..") {
				sum.File = rel
			}
		}
		summarize(&sum, slices.Sorted(maps.Keys(pr.services)), pr)
		out = append(out, sum)
	}
	slices.SortFunc(out, func(a, b StackSummary) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Runtime, b.Runtime), cmp.Compare(a.Dir, b.Dir))
	})
	return out, nil
}

func (s *Service) detail(ctx context.Context, row db.Stack, prs projectSet) StackDetail {
	at := row.UpdatedAt
	st := setupOf(row)
	d := StackDetail{StackSummary: StackSummary{ID: row.ID, Name: row.Name, Project: projectOf(row), SharedWith: s.sharedWith(ctx, row, prs), Runtime: row.Runtime, Dir: row.Dir, File: st.main(), Source: row.Source, Managed: true, UpdatedAt: &at}, Setup: &st}
	d.Shared = row.Project != "" || len(d.SharedWith) > 0
	pr := prs.forRow(row)
	var names []string
	images := map[string]string{}
	f, err := s.readBundle(row)
	if err == nil {
		var p *types.Project
		p, err = loadBundle(ctx, projectOf(row), row.Dir, st, f)
		if err == nil {
			for n, svc := range p.Services {
				names = append(names, n)
				images[n] = serviceImage(svc)
			}
			slices.Sort(names)
		}
	}
	if err != nil {
		d.Error = err.Error()
		if pr != nil {
			names = slices.Sorted(maps.Keys(pr.services))
		}
	}
	if last, err := s.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: row.ID, Limit: 1}); err == nil && len(last) == 1 {
		d.Unapplied = last[0].Status != "applied"
	}
	d.Items = summarize(&d.StackSummary, names, pr)
	for i := range d.Items {
		d.Items[i].Image = images[d.Items[i].Name]
		if d.Items[i].Image == "" && len(d.Items[i].Containers) > 0 {
			d.Items[i].Image = d.Items[i].Containers[0].Image
		}
	}
	return d
}

func (s *Service) sharedWith(ctx context.Context, row db.Stack, prs projectSet) []string {
	dirs := prs.others(row.Runtime, projectOf(row), row.Dir)
	if rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode); err == nil {
		for _, r := range rows {
			if r.ID != row.ID && r.Runtime == row.Runtime && projectOf(r) == projectOf(row) && r.Dir != row.Dir && !slices.Contains(dirs, r.Dir) {
				dirs = append(dirs, r.Dir)
			}
		}
	}
	slices.Sort(dirs)
	return dirs
}

func (s *Service) row(ctx context.Context, id string) (db.Stack, error) {
	row, err := s.deps.Store.Q.GetStack(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ErrNotFound
	}
	return row, err
}

func (s *Service) Get(ctx context.Context, id string) (*StackDetail, error) {
	if _, err := s.row(ctx, id); err != nil {
		return nil, err
	}
	prs, err := s.projects(ctx)
	if err != nil {
		return nil, err
	}
	s.syncWith(ctx, id, prs)
	row, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	d := s.detail(ctx, row, prs)
	return &d, nil
}

func (s *Service) Files(ctx context.Context, id string) (*StackFiles, error) {
	row, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	b, err := s.readBundle(row)
	if err != nil {
		return nil, err
	}
	return &StackFiles{StackBundle: b, Setup: setupOf(row), Hash: b.hash()}, nil
}

func (s *Service) lastVersion(ctx context.Context, id string) (*StackVersion, error) {
	list, err := s.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: id, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return s.Version(ctx, id, list[0].ID)
}

func (s *Service) Plan(ctx context.Context, id string, next StackBundle) (*StackPlan, error) {
	row, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := setupOf(row).check(next); err != nil {
		return nil, err
	}
	cur, err := s.readBundle(row)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s.plan(ctx, row, cur, next), nil
}

func (s *Service) plan(ctx context.Context, row db.Stack, cur, next StackBundle) *StackPlan {
	st := setupOf(row)
	next = next.normalized()
	plan := &StackPlan{Valid: true, Services: []StackServiceChange{}, Images: []string{}, Warnings: []string{}, Owners: []StackVolumeOwner{}, Base: cur.hash()}
	for i, f := range next.Files {
		var old string
		if i < len(cur.Files) {
			old = cur.Files[i].Content
		}
		a, b := old, f.Content
		if f.Kind == KindEnv {
			a, b = maskEnv(a), maskEnv(b)
		}
		d, n := diffText(f.Path, a, b)
		plan.Diff += d
		plan.Changes += n
	}
	np, err := loadBundle(ctx, projectOf(row), row.Dir, st, next)
	if err != nil {
		plan.Valid = false
		plan.Error = err.Error()
		if fe, ok := errors.AsType[*fielderr.Error](err); ok {
			plan.Field, plan.Error = fe.Field, fe.Msg
		}
		return plan
	}
	pp, _ := loadBundle(ctx, projectOf(row), row.Dir, st, cur)
	plan.Services = diffServices(pp, np)
	plan.Images = projectImages(np)
	plan.Warnings = projectWarnings(np)
	if s.ownsVolumes(row) {
		var warnings []string
		plan.Owners, warnings = volumeOwners(np, row.Dir, st.paths())
		plan.Warnings = append(plan.Warnings, warnings...)
	}
	return plan
}

var traverseOnly os.FileMode = 0o711

func (s *Service) chownRootless(row db.Stack) error {
	name := engine.UserOf(row.Runtime)
	if name == "" {
		return nil
	}
	a, err := osuser.Lookup(name)
	if err != nil {
		return err
	}
	if filepath.Dir(row.Dir) == filepath.Clean(s.deps.Root) {
		if err := os.Chmod(s.deps.Root, traverseOnly); err != nil {
			return err
		}
	}
	return os.Lchown(row.Dir, int(a.UID), int(a.GID))
}

func (s *Service) record(ctx context.Context, q *db.Queries, stackID string, b StackBundle, actor, note, status string) (string, error) {
	id := uuid.Must(uuid.NewV7()).String()
	now := store.Now()
	if err := q.InsertStackVersion(ctx, db.InsertStackVersionParams{ID: id, StackID: stackID, Actor: actor, Note: note, Status: status, CreatedAt: now}); err != nil {
		return "", err
	}
	for i, f := range b.Files {
		row := db.InsertStackVersionFileParams{VersionID: id, Position: int64(i), Path: f.Path, Kind: f.Kind}
		switch {
		case f.Kind == KindCompose:
			row.Content = f.Content
		case f.Content != "":
			sealed, err := s.deps.Box.Seal([]byte(f.Content), "stack-env:"+stackID)
			if err != nil {
				return "", err
			}
			row.Sealed = sealed
		}
		if err := q.InsertStackVersionFile(ctx, row); err != nil {
			return "", err
		}
	}
	if err := q.TouchStack(ctx, db.TouchStackParams{UpdatedAt: now, ID: stackID}); err != nil {
		return "", err
	}
	return id, q.PruneStackVersions(ctx, db.PruneStackVersionsParams{StackID: stackID, Keep: keepVersions})
}

func (s *Service) Create(ctx context.Context, in StackCreate, actor string) (*StackDetail, string, error) {
	if !nameRe.MatchString(in.Name) {
		return nil, "", invalid("name", "use lowercase letters, digits, - and _")
	}
	if strings.HasPrefix(in.Name, appProjectPrefix) {
		return nil, "", invalid("name", "names starting with %s belong to compose apps in Deploy", appProjectPrefix)
	}
	if in.Git != nil {
		return nil, "", invalid("git", "stacks no longer deploy from git: create an app with the Compose builder in Deploy")
	}
	rt, err := s.runtime(ctx, in.Runtime)
	if err != nil {
		return nil, "", err
	}
	kind := rt.Name()
	row := db.Stack{ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Name: in.Name, Runtime: kind, Dir: filepath.Join(s.deps.Root, in.Name), Source: "manual"}
	row.Files, row.EnvFiles, row.Profiles = encodeSetup(StackSetup{Files: []string{defaultFile}})
	f := Files{Compose: normalizeText(in.Compose), Env: normalizeText(in.Env)}
	if _, err := loadProject(ctx, projectOf(row), row.Dir, f); err != nil {
		return nil, "", err
	}
	b := Simple(f)
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return nil, "", err
	}
	for _, r := range rows {
		if r.Name == in.Name || projectOf(r) == in.Name {
			return nil, "", fmt.Errorf("%w: %s", ErrExists, in.Name)
		}
	}
	prs, err := s.projects(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, pr := range prs {
		if pr.name == in.Name {
			return nil, "", invalid("name", "compose project %s already runs on %s; import it instead", pr.name, pr.runtime)
		}
	}
	if entries, err := os.ReadDir(row.Dir); err == nil && len(entries) > 0 {
		return nil, "", invalid("name", "directory %s already exists and is not empty", row.Dir)
	}
	if err := s.writeBundle(row, b); err != nil {
		return nil, "", err
	}
	if err := s.chownTree(row, nil); err != nil {
		return nil, "", err
	}
	now := store.Now()
	row.CreatedAt, row.UpdatedAt = now, now
	status := "saved"
	if in.Deploy {
		status = "pending"
	}
	var vid string
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := insertStack(ctx, q, row); err != nil {
			return err
		}
		var err error
		vid, err = s.record(ctx, q, row.ID, b, actor, "created", status)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	d := s.detail(ctx, row, prs)
	return &d, vid, nil
}

func (s *Service) Save(ctx context.Context, id string, in StackApply, actor string) (string, string, error) {
	s.syncOne(ctx, id)
	s.mu.Lock()
	defer s.mu.Unlock()
	row, err := s.row(ctx, id)
	if err != nil {
		return "", "", err
	}
	if err := s.checkJoint(ctx, row); err != nil {
		return "", "", err
	}
	st := setupOf(row)
	cur, err := s.readBundle(row)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if in.Base != "" && in.Base != cur.hash() {
		return "", "", ErrConflict
	}
	if err := st.check(in.StackBundle); err != nil {
		return "", "", err
	}
	next := in.normalized()
	if _, err := loadBundle(ctx, projectOf(row), row.Dir, st, next); err != nil {
		return "", "", err
	}
	if next.hash() == cur.hash() {
		return row.Name, "", nil
	}
	if err := s.writeBundle(row, next); err != nil {
		return "", "", err
	}
	var vid string
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		var err error
		vid, err = s.record(ctx, q, row.ID, next, actor, in.Note, "pending")
		return err
	})
	if err != nil {
		if rerr := s.writeBundle(row, cur); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return "", "", err
	}
	return row.Name, vid, nil
}

func (s *Service) Import(ctx context.Context, in StackImport, actor string) (*StackDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prs, err := s.projects(ctx)
	if err != nil {
		return nil, err
	}
	pr, err := pickProject(prs, in)
	if err != nil {
		return nil, err
	}
	if !nameRe.MatchString(pr.name) {
		return nil, invalid("name", "project name %s is not supported", pr.name)
	}
	stack := cmp.Or(in.StackName, pr.name)
	if !nameRe.MatchString(stack) || strings.HasPrefix(stack, appProjectPrefix) {
		return nil, invalid("stack_name", "use lowercase letters, digits, - and _")
	}
	rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	others := prs.others(pr.runtime, pr.name, pr.dir)
	for _, r := range rows {
		if r.Name == stack || prs.forRow(r) == pr || stack != pr.name && projectOf(r) == stack {
			return nil, fmt.Errorf("%w: %s", ErrExists, stack)
		}
		if r.Runtime == pr.runtime && projectOf(r) == pr.name && r.Dir != pr.dir && !slices.Contains(others, r.Dir) {
			others = append(others, r.Dir)
		}
	}
	switch {
	case len(others) > 0 && stack == pr.name:
		return nil, invalid("stack_name", "compose project %s also runs from %s: give the stack a name of its own, it becomes its project name when you separate it", pr.name, strings.Join(others, ", "))
	case len(others) > 0 && len(prs.dirs(pr.runtime, stack)) > 0:
		return nil, invalid("stack_name", "compose project %s already runs on %s: pick another stack name", stack, pr.runtime)
	case len(others) == 0 && stack != pr.name:
		return nil, invalid("stack_name", "only a directory of a shared compose project takes a stack name of its own")
	}
	st, err := pr.setup()
	if err != nil {
		return nil, err
	}
	now := store.Now()
	row := db.Stack{ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Name: stack, Runtime: pr.runtime, Dir: pr.dir, Source: "import", CreatedAt: now, UpdatedAt: now}
	if len(others) > 0 {
		row.Project = pr.name
	}
	row.Files, row.EnvFiles, row.Profiles = encodeSetup(st)
	f, err := s.readBundle(row)
	if err != nil {
		return nil, invalid("name", "read the stack files: %v", err)
	}
	if st.Profiles, err = activeProfiles(ctx, row, st, f, pr); err != nil {
		return nil, err
	}
	row.Files, row.EnvFiles, row.Profiles = encodeSetup(st)
	if _, err := loadBundle(ctx, projectOf(row), row.Dir, st, f); err != nil {
		return nil, err
	}
	err = s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := insertStack(ctx, q, row); err != nil {
			return err
		}
		_, err := s.record(ctx, q, row.ID, f, actor, "imported", "applied")
		return err
	})
	if err != nil {
		return nil, err
	}
	d := s.detail(ctx, row, prs)
	return &d, nil
}

func pickProject(prs projectSet, in StackImport) (*project, error) {
	if in.Dir != "" {
		if pr := prs[projectKey(in.Runtime, in.Name, filepath.Clean(in.Dir))]; pr != nil {
			return pr, nil
		}
		return nil, ErrNotFound
	}
	dirs := prs.dirs(in.Runtime, in.Name)
	switch len(dirs) {
	case 0:
		return nil, ErrNotFound
	case 1:
		return prs[projectKey(in.Runtime, in.Name, dirs[0])], nil
	}
	return nil, invalid("dir", "compose project %s runs from several directories (%s); pick one", in.Name, strings.Join(dirs, ", "))
}

func (s *Service) Versions(ctx context.Context, id string) ([]StackVersionItem, error) {
	if _, err := s.row(ctx, id); err != nil {
		return nil, err
	}
	s.syncOne(ctx, id)
	rows, err := s.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: id, Limit: keepVersions})
	if err != nil {
		return nil, err
	}
	out := make([]StackVersionItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, StackVersionItem{ID: r.ID, Actor: r.Actor, Note: r.Note, Status: r.Status, CreatedAt: r.CreatedAt})
	}
	return out, nil
}

func (s *Service) Version(ctx context.Context, id, vid string) (*StackVersion, error) {
	r, err := s.deps.Store.Q.GetStackVersion(ctx, db.GetStackVersionParams{ID: vid, StackID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	files, err := s.deps.Store.Q.ListStackVersionFiles(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	v := &StackVersion{StackVersionItem: StackVersionItem{ID: r.ID, Actor: r.Actor, Note: r.Note, Status: r.Status, CreatedAt: r.CreatedAt}, StackBundle: StackBundle{Files: make([]StackFile, 0, len(files))}}
	for _, f := range files {
		sf := StackFile{Path: f.Path, Kind: f.Kind, Content: f.Content}
		if len(f.Sealed) > 0 {
			env, err := s.deps.Box.Open(f.Sealed, "stack-env:"+id)
			if err != nil {
				return nil, err
			}
			sf.Content = string(env)
		}
		v.Files = append(v.Files, sf)
	}
	return v, nil
}

func (s *Service) compose(ctx context.Context, row db.Stack, out io.Writer, args ...string) error {
	rt, err := s.runtime(ctx, row.Runtime)
	if err != nil {
		return err
	}
	var auths []compose.RegistryAuth
	if s.deps.Registries != nil {
		if auths, err = s.deps.Registries(ctx); err != nil {
			return err
		}
	}
	cred, err := compose.Cred(row.Runtime)
	if err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "up" {
		compose.DropInterrupted(ctx, out, rt, projectOf(row), row.Dir, s.stopGraces(ctx, row))
	}
	return s.deps.Tool.Run(ctx, s.invocation(row, rt.Socket(), auths, cred, args, out))
}

func (s *Service) stopGraces(ctx context.Context, row db.Stack) map[string]time.Duration {
	stops := map[string]time.Duration{}
	if p, _, ok := s.validOnDisk(ctx, row); ok {
		for name, sv := range p.Services {
			if sv.StopGracePeriod != nil {
				stops[name] = time.Duration(*sv.StopGracePeriod)
			}
		}
	}
	return stops
}

func (s *Service) invocation(row db.Stack, socket string, auths []compose.RegistryAuth, cred *syscall.Credential, args []string, out io.Writer) compose.Invocation {
	st := setupOf(row)
	return compose.Invocation{Project: projectOf(row), Dir: row.Dir, File: st.main(), More: st.Files[1:], EnvFiles: st.EnvFiles, Profiles: st.Profiles, Socket: socket, Auths: auths, Args: args, Out: out, Cred: cred}
}

func insertStack(ctx context.Context, q *db.Queries, row db.Stack) error {
	return q.InsertStack(ctx, db.InsertStackParams{ID: row.ID, NodeID: row.NodeID, Name: row.Name, Project: row.Project, Runtime: row.Runtime, Dir: row.Dir, Files: row.Files, EnvFiles: row.EnvFiles, Profiles: row.Profiles, Source: row.Source, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt})
}

func (s *Service) setStatus(id, status string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.deps.Store.Q.SetStackVersionStatus(ctx, db.SetStackVersionStatusParams{Status: status, ID: id})
}

func (s *Service) RunApply(ctx context.Context, out io.Writer, p JobParams) error {
	row, err := s.fresh(ctx, p.StackID)
	if err != nil {
		return err
	}
	vid := p.VersionID
	if vid == "" {
		vid = s.unappliedOnDisk(ctx, row)
	}
	err = s.checkJoint(ctx, row)
	if err == nil && p.Snapshot && s.deps.Snapshot != nil {
		err = s.deps.Snapshot(ctx, out, row.Runtime, projectOf(row), s.volumeNames(ctx, row))
	}
	if err == nil {
		s.prepareVolumes(ctx, out, row)
		var stopped *compose.Stopped
		if stopped, err = s.settleMounts(ctx, out, row, p.Mounts); err == nil {
			err = s.compose(ctx, row, out, "up", "--detach", "--remove-orphans", "--pull", "missing")
		}
		if err != nil {
			stopped.Restart(ctx, func(paths []string) error {
				return realMounts(row.Dir, slices.DeleteFunc(paths, func(p string) bool {
					rel, err := filepath.Rel(row.Dir, p)
					return err != nil || !filepath.IsLocal(rel)
				}))
			})
		}
	}
	if vid != "" {
		status := "applied"
		switch {
		case err != nil:
			status = "failed"
		case !s.isNewest(ctx, row.ID, vid):
			status = "saved"
		}
		if serr := s.setStatus(vid, status); serr != nil {
			err = errors.Join(err, serr)
		}
	}
	return err
}

func (s *Service) settleMounts(ctx context.Context, out io.Writer, row db.Stack, paths []string) (*compose.Stopped, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	if err := realMounts(row.Dir, paths); err != nil {
		return nil, err
	}
	rt, err := s.runtime(ctx, row.Runtime)
	if err != nil {
		return nil, err
	}
	stopped, err := compose.StopWriters(ctx, out, rt, projectOf(row), paths)
	if err != nil || !stopped.Any() {
		return stopped, err
	}
	return stopped, realMounts(row.Dir, paths)
}

func realMounts(dir string, paths []string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, p := range paths {
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		link, err := compose.LinkIn(root, rel)
		if err != nil {
			return err
		}
		if link != "" {
			return fmt.Errorf("%s is a symlink: containers of the stack may have replaced it, put a real file or directory there and apply again", filepath.Join(dir, link))
		}
	}
	return nil
}

func (s *Service) fresh(ctx context.Context, id string) (db.Stack, error) {
	s.syncOne(ctx, id)
	return s.row(ctx, id)
}

func (s *Service) isNewest(ctx context.Context, stackID, vid string) bool {
	last, err := s.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: stackID, Limit: 1})
	return err == nil && len(last) == 1 && last[0].ID == vid
}

func (s *Service) unappliedOnDisk(ctx context.Context, row db.Stack) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, err := s.deps.Store.Q.ListStackVersions(ctx, db.ListStackVersionsParams{StackID: row.ID, Limit: 1})
	if err != nil || len(last) == 0 || last[0].Status == "applied" {
		return ""
	}
	v, err := s.Version(ctx, row.ID, last[0].ID)
	if err != nil {
		return ""
	}
	cur, err := s.readBundle(row)
	if err != nil || cur.hash() != v.hash() {
		return ""
	}
	return v.ID
}

func (s *Service) RunPull(ctx context.Context, out io.Writer, p JobParams) error {
	row, err := s.fresh(ctx, p.StackID)
	if err != nil {
		return err
	}
	return s.compose(ctx, row, out, "pull", "--ignore-buildable")
}

func (s *Service) RunDown(ctx context.Context, out io.Writer, p JobParams) error {
	row, err := s.fresh(ctx, p.StackID)
	if err != nil {
		return err
	}
	if err := s.checkJoint(ctx, row); err != nil {
		return err
	}
	return s.down(ctx, row, out, p.Volumes)
}

func (s *Service) down(ctx context.Context, row db.Stack, out io.Writer, volumes bool) error {
	args := []string{"down", "--remove-orphans"}
	if volumes {
		args = append(args, "--volumes")
	}
	return s.compose(ctx, row, out, args...)
}

func (s *Service) volumeNames(ctx context.Context, row db.Stack) []string {
	out := []string{}
	b, err := s.readBundle(row)
	if err != nil {
		return out
	}
	p, err := loadBundle(ctx, projectOf(row), row.Dir, setupOf(row), b)
	if err != nil {
		return out
	}
	for _, v := range p.Volumes {
		if !bool(v.External) && v.Name != "" {
			out = append(out, v.Name)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Service) recentProjects(ctx context.Context) (projectSet, error) {
	s.live.Lock()
	defer s.live.Unlock()
	if s.live.at.IsZero() || time.Since(s.live.at) > liveFor {
		prs, err := s.projects(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		s.live.prs, s.live.at = prs, time.Now()
	}
	return s.live.prs, nil
}

func (s *Service) jointDirs(ctx context.Context, row db.Stack) ([]string, bool) {
	prs, err := s.projects(ctx)
	return s.jointIn(ctx, row, prs, err)
}

func (s *Service) jointIn(ctx context.Context, row db.Stack, prs projectSet, err error) ([]string, bool) {
	if err != nil {
		return nil, row.Project != ""
	}
	dirs := s.sharedWith(ctx, row, prs)
	return dirs, row.Project != "" || len(dirs) > 0
}

func jointErr(row db.Stack, dirs []string) error {
	if len(dirs) == 0 {
		return fielderr.New(ErrJoint, "project", "stack %s still runs under compose project %s: separate it to give it a project of its own", row.Name, projectOf(row))
	}
	if row.Project == "" {
		return fielderr.New(ErrJoint, "project", "compose project %s also runs from %s: give the compose files there their own name:", projectOf(row), strings.Join(dirs, ", "))
	}
	return fielderr.New(ErrJoint, "project", "compose project %s also runs from %s: separate stack %s to give it a project of its own", projectOf(row), strings.Join(dirs, ", "), row.Name)
}

func (s *Service) checkJoint(ctx context.Context, row db.Stack) error {
	if dirs, joint := s.jointDirs(ctx, row); joint {
		return jointErr(row, dirs)
	}
	return nil
}

func (s *Service) CheckStop(ctx context.Context, id string, forget, volumes, purge bool) error {
	row, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	if forget && !volumes && !purge {
		return nil
	}
	return s.checkJoint(ctx, row)
}

func (s *Service) RunDelete(ctx context.Context, out io.Writer, p JobParams) error {
	row, err := s.fresh(ctx, p.StackID)
	if err != nil {
		return err
	}
	if dirs, joint := s.jointDirs(ctx, row); joint {
		if p.Volumes || p.Purge {
			return jointErr(row, dirs)
		}
		_, _ = fmt.Fprintf(out, "stack %s runs under compose project %s, shared with other directories: its containers keep running, the panel only forgets the stack\n", row.Name, projectOf(row))
	} else if _, err := os.Stat(filepath.Join(row.Dir, setupOf(row).main())); err == nil {
		if err := s.down(ctx, row, out, p.Volumes); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Purge && row.Source == "manual" && filepath.Dir(row.Dir) == filepath.Clean(s.deps.Root) {
		_, _ = fmt.Fprintf(out, "removing %s", row.Dir)
		if err := os.RemoveAll(row.Dir); err != nil {
			return err
		}
	}
	if err := s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if err := q.DeleteStackVersions(ctx, row.ID); err != nil {
			return err
		}
		return q.DeleteStack(ctx, row.ID)
	}); err != nil {
		return err
	}
	delete(s.checks, row.ID)
	return nil
}

func (s *Service) Stack(ctx context.Context, id string) (db.Stack, error) { return s.row(ctx, id) }

type ProjectRef struct {
	Runtime string
	Project string
	Dir     string
}

func (s *Service) byProject(ctx context.Context, ref ProjectRef) (db.Stack, bool) {
	rows, err := s.deps.Store.Q.ListStacks(ctx, store.LocalNode)
	if err != nil {
		return db.Stack{}, false
	}
	var found []db.Stack
	for _, r := range rows {
		if r.Runtime == ref.Runtime && projectOf(r) == ref.Project && (ref.Dir == "" || filepath.Clean(ref.Dir) == r.Dir) {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		return db.Stack{}, false
	}
	return found[0], true
}

func (s *Service) ProjectID(ctx context.Context, ref ProjectRef) (string, bool) {
	row, ok := s.byProject(ctx, ref)
	return row.ID, ok
}

func (s *Service) Managed(ctx context.Context, ref ProjectRef) error {
	row, ok := s.byProject(ctx, ref)
	if !ok {
		return ErrNotFound
	}
	prs, err := s.recentProjects(ctx)
	if dirs, joint := s.jointIn(ctx, row, prs, err); joint {
		return jointErr(row, dirs)
	}
	return nil
}

func (s *Service) Exec(ctx context.Context, out io.Writer, id, service, command string) error {
	row, err := s.fresh(ctx, id)
	if err != nil {
		return err
	}
	if err := s.checkJoint(ctx, row); err != nil {
		return err
	}
	return s.compose(ctx, row, out, "exec", "-T", service, "/bin/sh", "-c", command)
}

func (s *Service) UpdateService(ctx context.Context, out io.Writer, ref ProjectRef, service string) error {
	row, ok := s.byProject(ctx, ref)
	if !ok {
		return ErrNotFound
	}
	if service == "" {
		return invalid("service", "the container has no compose service label")
	}
	s.syncOne(ctx, row.ID)
	row, err := s.row(ctx, row.ID)
	if err != nil {
		return err
	}
	if err := s.allApplied(ctx, row.ID); err != nil {
		return err
	}
	if err := s.checkJoint(ctx, row); err != nil {
		return err
	}
	s.prepareVolumes(ctx, out, row)
	return s.compose(ctx, row, out, "up", "--detach", "--no-deps", "--pull", "never", service)
}

func (s *Service) Hold(ctx context.Context, id string) (func(), error) {
	if s.runner == nil {
		return func() {}, nil
	}
	return s.runner.Hold(ctx, "stack:"+id)
}

func (s *Service) submit(ctx context.Context, kind, id, name string, p JobParams, actor string) (string, error) {
	if s.runner == nil {
		return "", errors.New("the job runner is not ready")
	}
	j, err := s.runner.Submit(ctx, jobs.Spec{Kind: kind, Target: name, LockKey: "stack:" + id, Params: p, Actor: actor})
	if err != nil {
		return "", err
	}
	return j.ID, nil
}
