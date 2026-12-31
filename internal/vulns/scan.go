package vulns

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

func containerKey(runtime, name string) string {
	return "ctr:" + runtime + ":" + name
}

type target struct {
	key, kind, name     string
	runtime, image, iid string
	containerID, path   string
	php, exposed        bool
	size                int64
	started             time.Time
	sites               []VulnSiteRef
	hostStamp           string
	kernel              string
	kernelVersion       string
}

func (s *Service) inventory(ctx context.Context, images bool) ([]target, error) {
	var out []target
	var list []sites.Site
	if s.d.Sites != nil {
		var err error
		if list, err = s.d.Sites(ctx); err != nil {
			return nil, err
		}
	}
	public := map[string]bool{}
	for _, site := range list {
		public[site.ID] = site.Spec.Private == ""
	}
	if s.d.Containers != nil {
		ctrs, err := s.d.Containers(ctx)
		if err != nil {
			return nil, err
		}
		for _, c := range ctrs {
			if c.State != "running" {
				continue
			}
			refs := make([]VulnSiteRef, 0, len(c.Sites))
			exposed := c.HostNetwork || slices.ContainsFunc(c.Ports, publishedBeyondLoopback)
			for _, r := range c.Sites {
				refs = append(refs, VulnSiteRef{ID: r.ID, Name: r.Name})
				exposed = exposed || public[r.ID]
			}
			tg := target{
				key: containerKey(c.Runtime, c.Name), kind: KindContainer, name: c.Name, runtime: c.Runtime, image: c.Image, iid: c.ImageID,
				containerID: c.ID, sites: refs, exposed: exposed,
			}
			if c.StartedAt != nil {
				tg.started = *c.StartedAt
			}
			out = append(out, tg)
		}
	}
	for _, site := range list {
		if site.Dir == "" {
			continue
		}
		if fi, err := os.Stat(site.Dir); err != nil || !fi.IsDir() {
			continue
		}
		out = append(out, target{
			key: "site:" + site.ID, kind: KindSite, name: site.Name, path: site.Dir, php: usesPHP(site), exposed: public[site.ID],
			sites: []VulnSiteRef{{ID: site.ID, Name: site.Name}},
		})
	}
	if images && s.d.Images != nil {
		list, err := s.d.Images(ctx)
		if err != nil {
			return nil, err
		}
		for _, im := range list {
			if im.System || len(im.Tags) == 0 ||
				slices.ContainsFunc(im.Containers, func(r containers.ContainerRef) bool { return r.State == "running" }) {
				continue
			}
			out = append(out, target{key: "img:" + im.Runtime + ":" + im.ID, kind: KindImage, name: im.Tags[0], runtime: im.Runtime, image: im.Tags[0], iid: im.ID, size: im.Size, sites: []VulnSiteRef{}})
		}
	}
	set, err := s.Sources(ctx)
	if err != nil {
		return nil, err
	}
	if set.Host && s.d.Host != nil {
		out = append(out, hostTarget(s.d.Host(ctx)))
	}
	return out, nil
}

func publishedBeyondLoopback(p containers.ContainerPortItem) bool {
	if p.Public == 0 {
		return false
	}
	ip := net.ParseIP(p.IP)
	return ip == nil || !ip.IsLoopback()
}

func usesPHP(site sites.Site) bool {
	return slices.ContainsFunc(site.Spec.Locations, func(l sites.Location) bool { return l.Action == "fastcgi" })
}

func (s *Service) scanTarget(ctx context.Context, t *trivy, tg target) (int, error) {
	var (
		rep *report
		err error
	)
	keep := t.temp(".keep.json.gz")
	defer os.Remove(keep)
	switch {
	case tg.kind == KindHost:
		rep, err = t.scanHost(ctx, tg, keep)
	case tg.kind == KindImage:
		rep, err = s.scanImage(ctx, t, tg.runtime, tg.iid, tg.size, keep)
	case tg.kind == KindContainer && strings.Contains(tg.runtime, "@"):
		rep, err = s.scanExport(ctx, t, tg.containerID, keep)
	case tg.kind == KindContainer:
		var root string
		root, err = s.d.RootFS(ctx, tg.containerID)
		switch {
		case errors.Is(err, containers.ErrNoRootFS):
			rep, err = s.scanExport(ctx, t, tg.containerID, keep)
		case err == nil:
			rep, err = t.scan(ctx, "rootfs", root, keep)
		}
	default:
		rep, err = t.scan(ctx, "fs", tg.path, keep)
	}
	if err != nil {
		if ctx.Err() == nil {
			last := context.WithoutCancel(ctx)
			if s.saveTarget(last, tg, nil, err) == nil && overLimit(err) && tg.kind != KindSite {
				_ = s.saveFingerprint(last, tg, nil)
			}
		}
		return 0, err
	}
	n, err := s.merge(ctx, tg, rep)
	if err != nil {
		return n, err
	}
	if err := s.saveFingerprint(ctx, tg, rep); err != nil {
		return n, err
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if err != nil {
		return n, err
	}
	if err := os.MkdirAll(s.dir("reports"), 0o700); err != nil {
		return n, err
	}
	return n, os.Rename(keep, s.reportPath(row.ID))
}

func (s *Service) recheckTarget(ctx context.Context, t *trivy, tg target, id string) error {
	rep, err := t.rescan(ctx, s.reportPath(id))
	if overLimit(err) {
		return errors.Join(err, s.d.Store.Q.SetVulnTargetError(ctx, db.SetVulnTargetErrorParams{Error: textx.Clip(err.Error(), 500), ID: id}))
	}
	if err != nil {
		return err
	}
	if _, err := s.merge(ctx, tg, rep); err != nil {
		return err
	}
	return s.touchTarget(ctx, id, tg)
}

func (s *Service) saveFingerprint(ctx context.Context, tg target, rep *report) error {
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if err != nil {
		return err
	}
	inputs := reportInputs(tg, rep)
	raw, _ := json.Marshal(inputs)
	return s.d.Store.Q.SetVulnTargetFingerprint(ctx, db.SetVulnTargetFingerprintParams{Fingerprint: fingerprint(tg, inputs), Inputs: string(raw), ID: row.ID})
}

func rowInputs(row db.VulnTarget) []string {
	var out []string
	_ = json.Unmarshal([]byte(row.Inputs), &out)
	return out
}

func (s *Service) touchTarget(ctx context.Context, id string, tg target) error {
	sitesRaw, _ := json.Marshal(tg.sites)
	return s.d.Store.Q.TouchVulnTarget(ctx, db.TouchVulnTargetParams{Name: tg.name, Sites: string(sitesRaw), Exposed: boolInt(tg.exposed), ID: id})
}

func (s *Service) saveTarget(ctx context.Context, tg target, rep *report, scanErr error) error {
	sitesRaw, _ := json.Marshal(tg.sites)
	osName, pkgs, msg := "", int64(0), ""
	if rep != nil {
		if o := rep.Metadata.OS; o != nil {
			osName = strings.TrimSpace(o.Family + " " + o.Name)
		}
		for _, r := range rep.Results {
			pkgs += int64(len(r.Packages))
		}
	}
	if scanErr != nil {
		msg = textx.Clip(scanErr.Error(), 500)
	}
	now := sql.NullTime{Time: store.Now(), Valid: true}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if errors.Is(err, sql.ErrNoRows) {
		return s.d.Store.Q.InsertVulnTarget(ctx, db.InsertVulnTargetParams{
			ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Key: tg.key, Kind: tg.kind,
			Name: tg.name, Runtime: tg.runtime, Image: tg.image, ImageID: tg.iid, Path: tg.path, Os: osName, Sites: string(sitesRaw), Packages: pkgs, Error: msg, Exposed: boolInt(tg.exposed),
			ScannedAt: now, CreatedAt: store.Now(),
		})
	}
	if err != nil {
		return err
	}
	if rep == nil {
		osName, pkgs = row.Os, row.Packages
	}
	return s.d.Store.Q.UpdateVulnTarget(ctx, db.UpdateVulnTargetParams{
		Name: tg.name, Runtime: tg.runtime, Image: tg.image, ImageID: tg.iid, Path: tg.path, Os: osName,
		Sites: string(sitesRaw), Packages: pkgs, Error: msg, Exposed: boolInt(tg.exposed), ScannedAt: now, ID: row.ID,
	})
}

func findingKey(vuln, pkg, version, path string) string {
	return vuln + "\x00" + pkg + "\x00" + version + "\x00" + path
}

func (s *Service) collect(tg target, rep *report) map[string]db.VulnFinding {
	out := map[string]db.VulnFinding{}
	for _, r := range rep.Results {
		pkgs := map[string]pkgInfo{}
		for _, p := range r.Packages {
			pkgs[p.Identifier.UID] = p
		}
		role := roleOf(tg, r.Type)
		for _, v := range r.Vulnerabilities {
			p := pkgs[v.PkgIdentifier.UID]
			path := v.PkgPath
			if path == "" && r.Class == "lang-pkgs" {
				path = r.Target
			}
			if tg.kind != KindSite && r.Class == "os-pkgs" {
				path = ""
			}
			score, vector := v.score()
			f := db.VulnFinding{
				VulnID: v.VulnerabilityID, Source: SourceTrivy, Pkg: textx.Clip(v.PkgName, 300), Version: textx.Clip(v.InstalledVersion, 300), PkgPath: textx.Clip(path, 300),
				Ecosystem: r.Type, Class: r.Class, Role: role, Severity: v.severity(), Cvss: score, CvssVector: vector,
				Title: textx.Clip(v.Title, 300), Description: textx.Clip(v.Description, maxText), FixedVersion: textx.Clip(v.FixedVersion, 200), Url: textx.Clip(webURL(v.PrimaryURL), 500),
			}
			if p.Dev {
				f.Dev = 1
			}
			if p.Relationship == "direct" {
				f.Direct = 1
			}
			if v.PublishedDate != nil {
				f.Published = sql.NullTime{Time: v.PublishedDate.UTC(), Valid: true}
			}
			k := findingKey(f.VulnID, f.Pkg, f.Version, f.PkgPath)
			if prev, ok := out[k]; ok && prev.Dev == 0 {
				continue
			}
			out[k] = f
		}
	}
	return out
}

func (s *Service) merge(ctx context.Context, tg target, rep *report) (int, error) {
	if err := s.saveTarget(ctx, tg, rep, nil); err != nil {
		return 0, err
	}
	row, err := s.d.Store.Q.GetVulnTargetByKey(ctx, db.GetVulnTargetByKeyParams{NodeID: store.LocalNode, Key: tg.key})
	if err != nil {
		return 0, err
	}
	cur := s.collect(tg, rep)
	return int(row.Packages), s.storeFindings(ctx, row.ID, cur, SourceTrivy, true)
}

func (s *Service) storeFindings(ctx context.Context, targetID string, cur map[string]db.VulnFinding, source string, closeMissing bool) error {
	total := len(cur)
	left := s.leaveOut(cur)
	own := partialNote + " from " + source
	return s.d.Store.Tx(ctx, func(q *db.Queries) error {
		row, err := q.GetVulnTarget(ctx, targetID)
		if err != nil {
			return err
		}
		note := row.Error
		switch mine := strings.HasPrefix(note, own); {
		case len(left) > 0:
			if err := dropLeftOut(ctx, q, targetID, source, left); err != nil {
				return err
			}
			if note == "" || mine {
				note = fmt.Sprintf("%s: %d of %d are kept, the most severe and those with a fix first", own, len(cur), total)
			}
		case mine && closeMissing:
			note = ""
		}
		if note != row.Error {
			if err := q.SetVulnTargetError(ctx, db.SetVulnTargetErrorParams{Error: note, ID: targetID}); err != nil {
				return err
			}
		}
		return applyFindings(ctx, q, targetID, cur, source, closeMissing)
	})
}

const (
	maxFindings = 10000
	partialNote = "too many findings"
)

func partial(row db.VulnTarget) bool { return strings.HasPrefix(row.Error, partialNote) }

func (s *Service) leaveOut(cur map[string]db.VulnFinding) map[string]bool {
	if len(cur) <= s.maxFindings {
		return nil
	}
	s.ensureIntel()
	type item struct {
		key string
		kev bool
		f   db.VulnFinding
	}
	list := make([]item, 0, len(cur))
	for k, f := range cur {
		list = append(list, item{key: k, kev: s.intel.lookup(f.VulnID).KEV, f: f})
	}
	first := func(a, b bool) int {
		switch {
		case a == b:
			return 0
		case a:
			return -1
		}
		return 1
	}
	slices.SortFunc(list, func(a, b item) int {
		return cmp.Or(
			first(a.kev, b.kev), cmp.Compare(rank(a.f.Severity), rank(b.f.Severity)), first(a.f.FixedVersion != "", b.f.FixedVersion != ""),
			cmp.Compare(b.f.Cvss, a.f.Cvss), strings.Compare(a.key, b.key),
		)
	})
	left := map[string]bool{}
	for _, it := range list[s.maxFindings:] {
		left[it.key] = true
		delete(cur, it.key)
	}
	return left
}

func dropLeftOut(ctx context.Context, q *db.Queries, targetID, source string, left map[string]bool) error {
	rows, err := q.ListVulnFindingsByTarget(ctx, targetID)
	if err != nil {
		return err
	}
	var ids []string
	for _, r := range rows {
		if r.Source == source && left[findingKey(r.VulnID, r.Pkg, r.Version, r.PkgPath)] {
			ids = append(ids, r.ID)
		}
	}
	for chunk := range slices.Chunk(ids, 1000) {
		if err := q.DeleteVulnFindings(ctx, db.DeleteVulnFindingsParams{NodeID: store.LocalNode, Ids: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func applyFindings(ctx context.Context, q *db.Queries, targetID string, cur map[string]db.VulnFinding, source string, closeMissing bool) error {
	existing, err := q.ListVulnFindingsByTarget(ctx, targetID)
	if err != nil {
		return err
	}
	now := store.Now()
	have := map[string]db.VulnFinding{}
	for _, e := range existing {
		have[findingKey(e.VulnID, e.Pkg, e.Version, e.PkgPath)] = e
	}
	for k, f := range cur {
		e, ok := have[k]
		if !ok {
			err := q.InsertVulnFinding(ctx, db.InsertVulnFindingParams{
				ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, TargetID: targetID, VulnID: f.VulnID,
				Source: f.Source, Pkg: f.Pkg, Version: f.Version, PkgPath: f.PkgPath, Ecosystem: f.Ecosystem, Class: f.Class, Role: f.Role, Dev: f.Dev, Direct: f.Direct,
				Severity: f.Severity, Cvss: f.Cvss, CvssVector: f.CvssVector, Title: f.Title, Description: f.Description, FixedVersion: f.FixedVersion, Url: f.Url,
				Published: f.Published, Status: StatusOpen, FirstSeen: now, LastSeen: now,
			})
			if err != nil {
				return err
			}
			continue
		}
		if e.Source == SourceTrivy && source == SourceOSV {
			continue
		}
		status, fixedAt := e.Status, e.FixedAt
		if status == StatusFixed {
			status, fixedAt = StatusOpen, sql.NullTime{}
		}
		err := q.UpdateVulnFinding(ctx, db.UpdateVulnFindingParams{
			Source: f.Source, Ecosystem: f.Ecosystem, Class: f.Class, Role: f.Role, Dev: f.Dev, Direct: f.Direct,
			Severity: f.Severity, Cvss: f.Cvss, CvssVector: f.CvssVector, Title: f.Title, Description: f.Description, FixedVersion: f.FixedVersion, Url: f.Url,
			Published: f.Published, Status: status, LastSeen: now, FixedAt: fixedAt, ID: e.ID,
		})
		if err != nil {
			return err
		}
	}
	for k, e := range have {
		if !closeMissing {
			break
		}
		if _, ok := cur[k]; ok || e.Status != StatusOpen && e.Status != StatusIgnored {
			continue
		}
		if source == SourceTrivy && e.Source == SourceOSV {
			continue
		}
		if source == SourceOSV && e.Source != SourceOSV {
			continue
		}
		if err := q.SetVulnFindingStatus(ctx, db.SetVulnFindingStatusParams{Status: StatusFixed, FixedAt: sql.NullTime{Time: now, Valid: true}, ID: e.ID}); err != nil {
			return err
		}
	}
	return nil
}

func roleOf(tg target, ecosystem string) string {
	if tg.kind == KindSite && (ecosystem != "composer" || !tg.php) {
		return RoleBuild
	}
	return RoleRuntime
}
