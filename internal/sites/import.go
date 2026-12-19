package sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var ErrImported = errors.New("the site was imported already")

type ImportSite struct {
	ID        string
	Name      string
	Type      Type
	Enabled   bool
	Spec      json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
	File      *SiteFile
}

type Imported struct {
	ID     string
	Notes  []string
	Result *Result
}

func (s *Service) Import(ctx context.Context, in ImportSite, saveDir string, opts Options) (*Imported, error) {
	if err := Reserved(in.Name); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(list, func(x Site) bool { return x.Name == in.Name }); i >= 0 {
		if list[i].ID == in.ID {
			return &Imported{ID: in.ID}, ErrImported
		}
		return nil, ErrNameTaken
	}
	r, err := s.renderer(ctx)
	if err != nil {
		return nil, err
	}
	out := &Imported{ID: in.ID}
	if slices.ContainsFunc(list, func(x Site) bool { return x.ID == in.ID }) || uuid.Validate(in.ID) != nil {
		out.ID = uuid.Must(uuid.NewV7()).String()
		out.Notes = append(out.Notes, "the site id is taken on this server: the site gets a new one")
	}
	site := Site{ID: out.ID, NodeID: store.LocalNode, Name: in.Name, Type: in.Type, Enabled: in.Enabled, CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt}
	if err := json.Unmarshal(in.Spec, &site.Spec); err != nil {
		return nil, fmt.Errorf("site %s: %w", in.Name, err)
	}
	var file *SiteFile
	if in.File != nil {
		up := upgradeFile(db.SiteFile{SiteID: site.ID, Conf: in.File.Conf, Base: in.File.Base, Gen: in.File.Gen, GenFrom: in.File.GenFrom})
		file = &SiteFile{Conf: up.Conf, Base: up.Base, Gen: up.Gen, GenFrom: up.GenFrom}
		if spec, _, ok, err := legacyRoutes(in.Spec, file.Conf, func(sp Spec, l legacyLocation) string {
			x := site
			x.Spec = sp
			return r.legacyText(x, l)
		}); err != nil {
			return nil, fmt.Errorf("site %s: %w", in.Name, err)
		} else if ok {
			site.Spec = spec
		}
		next := wrapFile(*file, shellRoutes(site))
		file = &next
	}
	notes, err := s.fitHost(ctx, &site)
	if err != nil {
		return nil, err
	}
	out.Notes = append(out.Notes, notes...)
	if err := s.prepare(ctx, &site, nil); err != nil {
		return nil, err
	}
	if file != nil && file.Conf != nginxconf.StripMarkers(file.Base) {
		site = s.adoptSite(ctx, r, append(slices.Clone(list), site), site, file.Conf)
	}
	spec, err := json.Marshal(site.Spec)
	if err != nil {
		return nil, err
	}
	apply := func(files map[string]SiteFile) (*Result, error) {
		o := opts
		o.files = files
		o.held = site.Name
		return s.changeLocked(ctx, o, "import site "+site.Name, func(list []Site) ([]Site, *Site, error) {
			return append(list, site), &site, nil
		}, func(q *db.Queries) error {
			return q.InsertSite(ctx, db.InsertSiteParams{
				ID: site.ID, NodeID: store.LocalNode, Name: site.Name, Type: string(site.Type), Enabled: boolInt(site.Enabled),
				Spec: string(spec), CreatedAt: site.CreatedAt, UpdatedAt: site.UpdatedAt,
			})
		})
	}
	files := maps.Clone(r.Sync.files)
	if file != nil {
		files[site.ID] = *file
	}
	out.Result, err = apply(files)
	if err == nil || file == nil || opts.DryRun || ctx.Err() != nil {
		return out, err
	}
	first := err
	saved := filepath.Join(saveDir, site.Name+".conf")
	if err := s.saveConf(saved, file.Conf); err != nil {
		return nil, errors.Join(first, err)
	}
	delete(files, site.ID)
	if out.Result, err = apply(files); err != nil {
		return nil, errors.Join(first, fmt.Errorf("with a fresh configuration file: %w", err))
	}
	out.Notes = append(out.Notes, fmt.Sprintf("the configuration file from the other server did not fit here (%v): the site got a fresh one, the old file is in %s", first, saved))
	return out, nil
}

func (s *Service) saveConf(path, conf string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, []byte(conf), 0o600)
}

func (s *Service) fitHost(ctx context.Context, site *Site) ([]string, error) {
	v := s.validator(ctx)
	sp := &site.Spec
	var notes []string
	if len(sp.Listen) > 0 {
		var kept, gone []string
		for _, a := range sp.Listen {
			if addr, err := netip.ParseAddr(a); err == nil && localAddr(addr) {
				kept = append(kept, a)
			} else {
				gone = append(gone, a)
			}
		}
		if len(kept) == 0 {
			return nil, fmt.Errorf("the site listens only on %v, which this server does not have", gone)
		}
		if len(gone) > 0 {
			sp.Listen = kept
			notes = append(notes, fmt.Sprintf("listen addresses this server does not have were dropped: %v", gone))
		}
	}
	if sp.TLS != nil && sp.TLS.HTTP3 && v.quic != nil && !*v.quic {
		sp.TLS.HTTP3 = false
		notes = append(notes, "HTTP/3 was turned off: QUIC is off in this server's web server settings")
	}
	if v.modules != nil {
		var gone []string
		sp.Algorithms = slices.DeleteFunc(sp.Algorithms, func(a string) bool {
			off := a != "gzip" && !slices.Contains(v.modules, a)
			if off {
				gone = append(gone, a)
			}
			return off
		})
		if len(gone) > 0 {
			notes = append(notes, fmt.Sprintf("compression %v was dropped: the web server module is off here", gone))
		}
	}
	if v.zones != nil {
		zone := func(c *Cache, where string) {
			if c != nil && c.Zone != "" && !slices.Contains(v.zones, c.Zone) {
				notes = append(notes, fmt.Sprintf("%s used the cache zone %s, which this server lacks: it uses the default zone", where, c.Zone))
				c.Zone = ""
			}
		}
		zone(sp.Cache, "the site")
		for i := range sp.Locations {
			zone(sp.Locations[i].Cache, "route "+sp.Locations[i].Path)
		}
	}
	if sp.Private != "" && s.mesh != nil && len(s.mesh(sp.Private)) == 0 {
		notes = append(notes, fmt.Sprintf("the private interface %s has no address here: the site is not served until it has one", sp.Private))
	}
	return notes, nil
}
