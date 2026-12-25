package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/distribution/reference"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/registries"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/sites"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Apps interface {
	List(ctx context.Context) ([]apps.App, error)
	CheckImport(ctx context.Context, in apps.ImportApp) error
	Import(ctx context.Context, in apps.ImportApp) (*apps.ImportedApp, error)
	Deploy(ctx context.Context, id string, req apps.ReleaseRequest) (string, error)
	ImportGitHubApp(ctx context.Context, plain []byte) (bool, error)
}

type Registries interface {
	List(ctx context.Context) ([]registries.Registry, error)
	Create(ctx context.Context, spec registries.Spec) (*registries.Registry, error)
}

type Volumes interface {
	ListVolumesWarn(ctx context.Context) ([]containers.VolumeItem, []string, error)
}

type MigrateApp struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Builder     string        `json:"builder"`
	Source      string        `json:"source,omitempty" doc:"Repository or image"`
	Domain      string        `json:"domain,omitempty"`
	Certificate string        `json:"certificate,omitempty" doc:"Name of the certificate that moves with it"`
	Paused      bool          `json:"paused,omitempty"`
	Blocker     string        `json:"blocker,omitempty" doc:"Why the app cannot move here; nothing is renamed on its own"`
	Imported    bool          `json:"imported,omitempty" doc:"The app was moved here already"`
	Notes       []string      `json:"notes"`
	Items       []string      `json:"items" doc:"Volumes and folders that hold its data"`
	Data        []MigrateData `json:"data" doc:"Snapshots in the keys that hold its items, newest first"`
}

type MigrateAppChoice struct {
	ID     string        `json:"id" format:"uuid" doc:"App id from getMigrationInventory"`
	Data   []MigratePick `json:"data,omitempty" maxItems:"40" doc:"One snapshot per item of the app; items left out start empty"`
	Deploy bool          `json:"deploy,omitempty" doc:"Build and start the first release after the move"`
}

const (
	githubSetting = "apps.github_app"
	dataKind      = "data"
)

func appSpecOf(row db.App) apps.AppSpec {
	var sp apps.AppSpec
	_ = json.Unmarshal([]byte(row.Spec), &sp)
	return sp
}

func (f *foreign) app(id string) (db.App, bool) {
	i := slices.IndexFunc(f.apps, func(a db.App) bool { return a.ID == id })
	if i < 0 {
		return db.App{}, false
	}
	return f.apps[i], true
}

func (s *Service) sharedFolder(name string) string {
	return filepath.Join(s.deps.AppsDir, name, "shared")
}

func (s *Service) appItems(row db.App, latest []backups.ForeignLatest, appsDir string) (items []string, folder string) {
	sp := appSpecOf(row)
	rt := cmp.Or(sp.Run.Runtime, "docker")
	if !sp.Compose() {
		for _, v := range sp.Run.Volumes {
			items = append(items, backups.SourceVolume+":"+rt+"/"+apps.VolumeName(row.Name, v.Name))
		}
		return items, ""
	}
	prefix := backups.SourceVolume + ":" + rt + "/" + apps.ComposeProject(row.Name) + "_"
	for _, l := range latest {
		for _, it := range l.Items {
			if strings.HasPrefix(it.Key, prefix) && !slices.Contains(items, it.Key) {
				items = append(items, it.Key)
			}
		}
	}
	slices.Sort(items)
	if filepath.Clean(appsDir) == filepath.Clean(s.deps.AppsDir) {
		folder = s.sharedFolder(row.Name)
	}
	return items, folder
}

func volumeData(latest []backups.ForeignLatest, key string) []MigrateData {
	var out []MigrateData
	for _, l := range latest {
		if slices.ContainsFunc(l.Items, func(it backups.BackupItem) bool { return it.Key == key }) {
			out = append(out, MigrateData{Source: l.Source, Set: l.Set, Storage: l.Storage, Snapshot: l.Snapshot, Time: l.Time, Item: key})
		}
	}
	return out
}

type appState struct {
	apps  []apps.App
	sites []sites.Site
	vols  []containers.VolumeItem
	warns []string
}

func (s *Service) appState(ctx context.Context) (appState, error) {
	var st appState
	var err error
	if st.apps, err = s.deps.Apps.List(ctx); err != nil {
		return st, err
	}
	if st.sites, err = s.deps.Sites.List(ctx); err != nil {
		return st, err
	}
	st.vols, st.warns, err = s.deps.Volumes.ListVolumesWarn(ctx)
	return st, err
}

func appBlocker(st appState, row db.App, items []string, ids map[string]string) (string, bool) {
	for _, a := range st.apps {
		if a.ID == row.ID || a.ID == ids["app:"+row.ID] {
			return "", true
		}
	}
	for _, a := range st.apps {
		if a.Name == row.Name {
			return "an app named " + row.Name + " exists here", false
		}
	}
	sp := appSpecOf(row)
	if sp.Run.Domain != "" || sp.Static() {
		for _, l := range st.sites {
			if l.Name == row.Name {
				return "a site named " + row.Name + " exists here", false
			}
			if sp.Run.Domain != "" && slices.Contains(l.Spec.Domains, sp.Run.Domain) {
				return fmt.Sprintf("the site %s here serves %s", l.Name, sp.Run.Domain), false
			}
		}
	}
	type vol struct{ rt, name string }
	var want []vol
	for _, key := range items {
		rt, name, _ := strings.Cut(strings.TrimPrefix(key, backups.SourceVolume+":"), "/")
		want = append(want, vol{rt, name})
	}
	if sp.Compose() {
		want = append(want, vol{cmp.Or(sp.Run.Runtime, "docker"), apps.ComposeProject(row.Name) + "_"})
	}
	for _, w := range want {
		if i := slices.IndexFunc(st.warns, func(s string) bool { return strings.HasPrefix(s, w.rt+": ") }); i >= 0 {
			return "the volumes of " + w.rt + " cannot be read here: " + strings.TrimPrefix(st.warns[i], w.rt+": "), false
		}
		for _, v := range st.vols {
			taken := v.Name == w.name || strings.HasSuffix(w.name, "_") && strings.HasPrefix(v.Name, w.name)
			if v.Runtime == w.rt && taken && ids[dataKind+":"+backups.SourceVolume+":"+v.Runtime+"/"+v.Name] != row.ID {
				return "volume " + v.Name + " exists here", false
			}
		}
	}
	return "", false
}

func pickName(p MigratePick) string {
	name := strings.TrimPrefix(strings.TrimPrefix(p.Item, backups.SourceVolume+":"), backups.SourcePath+":")
	if p.Subpath != "" {
		name = filepath.Join(name, p.Subpath)
	}
	return name
}

func keptNote(restored []string) []string {
	if len(restored) == 0 {
		return nil
	}
	return []string{"restored here and kept: " + strings.Join(restored, ", ") + "; moving the app again restores them again"}
}

func outsideNote(sp apps.AppSpec) []string {
	if sp.Run.ExtVolumes != nil && sp.Run.ExtNetworks != nil || !sp.Compose() || sp.Run.HostAccess {
		return nil
	}
	return []string{"volumes and networks outside the app that its compose file uses must be allowed by name in the app settings, or the deploy stops"}
}

func (s *Service) inventoryApps(ctx context.Context, f *foreign, latest []backups.ForeignLatest, appsDir string, ids map[string]string) ([]MigrateApp, []string) {
	out := []MigrateApp{}
	if len(f.apps) == 0 {
		return out, nil
	}
	var notes []string
	st, err := s.appState(ctx)
	if err != nil {
		return out, []string{"apps here could not be listed (" + err.Error() + "): apps are not offered"}
	}
	if filepath.Clean(appsDir) != filepath.Clean(s.deps.AppsDir) {
		notes = append(notes, fmt.Sprintf("the other server keeps compose app folders in %s, this one in %s: their shared folders do not move here", appsDir, s.deps.AppsDir))
	}
	for _, row := range f.apps {
		sp := appSpecOf(row)
		ma := MigrateApp{ID: row.ID, Name: row.Name, Builder: sp.Build.Builder, Source: cmp.Or(sp.Source.URL, sp.Build.Image), Domain: sp.Run.Domain, Paused: row.Paused != 0, Notes: []string{}, Items: []string{}, Data: []MigrateData{}}
		if c, ok := f.certs[f.appCert(row)]; ok {
			ma.Certificate = c.Name
		}
		items, folder := s.appItems(row, latest, appsDir)
		ma.Blocker, ma.Imported = appBlocker(st, row, items, ids)
		for _, key := range items {
			ma.Items = append(ma.Items, key)
			ma.Data = append(ma.Data, volumeData(latest, key)...)
		}
		if folder != "" {
			ma.Items = append(ma.Items, backups.SourcePath+":"+folder)
			ma.Data = append(ma.Data, dataFor(latest, folder)...)
		}
		slices.SortStableFunc(ma.Data, func(a, b MigrateData) int { return b.Time.Compare(a.Time) })
		if row.SiteID != "" {
			ma.Notes = append(ma.Notes, "its site is made again by the first deploy: Shield and hand edits of the site on the other server stay there")
		}
		if sp.Source.Auth == apps.AuthGitHubApp {
			ma.Notes = append(ma.Notes, "it pulls through the GitHub App: the App of the other panel moves when this panel has none; its webhook still goes to the other panel")
		}
		ma.Notes = append(ma.Notes, outsideNote(sp)...)
		if strings.HasPrefix(sp.Run.Network, "ingrest-pg-") {
			ma.Notes = append(ma.Notes, "it joins "+sp.Run.Network+": move a database of "+strings.TrimPrefix(sp.Run.Network, "ingrest-pg-")+" with it unless that instance is here")
		}
		out = append(out, ma)
	}
	return out, notes
}

func (f *foreign) appCert(row db.App) string {
	sp := appSpecOf(row)
	if sp.Run.Certificate != "" {
		return sp.Run.Certificate
	}
	if i := slices.IndexFunc(f.sites, func(x db.Site) bool { return x.ID == row.SiteID }); i >= 0 {
		return specOf(f.sites[i]).cert()
	}
	return ""
}

func (s *Service) checkAppChoices(f *foreign, appsDir string, in []MigrateAppChoice) error {
	seen := map[string]bool{}
	for i, c := range in {
		field := fmt.Sprintf("apps[%d]", i)
		if seen[c.ID] {
			return invalid(field+".id", "chosen twice")
		}
		seen[c.ID] = true
		row, ok := f.app(c.ID)
		if !ok {
			return invalid(field+".id", "not an app of the backup")
		}
		items, folder := s.appItems(row, nil, appsDir)
		picked := map[string]bool{}
		for j, p := range c.Data {
			pf := fmt.Sprintf("%s.data[%d]", field, j)
			key := p.Item
			switch {
			case strings.HasPrefix(p.Item, backups.SourceVolume+":"):
				compose := appSpecOf(row).Compose() && strings.HasPrefix(p.Item, backups.SourceVolume+":"+cmp.Or(appSpecOf(row).Run.Runtime, "docker")+"/"+apps.ComposeProject(row.Name)+"_")
				if p.Subpath != "" || !slices.Contains(items, p.Item) && !compose {
					return invalid(pf+".item", "not a volume of %s", row.Name)
				}
			case strings.HasPrefix(p.Item, backups.SourcePath+":"):
				if folder == "" {
					return invalid(pf+".item", "%s has no folder that moves here", row.Name)
				}
				if err := checkPick(folder, p); err != nil {
					return invalid(pf, "%s", err.Error())
				}
				key = folder
			default:
				return invalid(pf+".item", "a volume or the shared folder of the app")
			}
			if picked[key] {
				return invalid(pf+".item", "chosen twice")
			}
			picked[key] = true
		}
	}
	return nil
}

func (r *run) app(ctx context.Context, src DataSource, row db.App, c MigrateAppChoice) {
	o := MigrateOutcome{Kind: "app", Name: row.Name}
	skip := func(why string) {
		o.Action, o.Error = "skipped", why
		r.add(o)
	}
	st, err := r.s.appState(ctx)
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return
	}
	items, _ := r.s.appItems(row, nil, r.st.Config.Paths.Apps)
	for _, p := range c.Data {
		if strings.HasPrefix(p.Item, backups.SourceVolume+":") && !slices.Contains(items, p.Item) {
			items = append(items, p.Item)
		}
	}
	if why, done := appBlocker(st, row, items, r.ids); done {
		o.ID, o.Action = cmp.Or(r.ids["app:"+row.ID], row.ID), "reused"
		o.Notes = []string{"moved here already: its data and settings stay as they are"}
		r.add(o)
		return
	} else if why != "" {
		skip(why)
		return
	}
	in, err := r.appSecrets(row)
	if err == nil {
		err = r.s.deps.Apps.CheckImport(ctx, in)
	}
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return
	}
	var restored []string
	for _, p := range c.Data {
		if !r.appData(ctx, src, row, p) {
			o.Notes = keptNote(restored)
			skip("its data was not restored")
			return
		}
		restored = append(restored, pickName(p))
	}
	notes := r.appDeps(ctx, row, &in)
	imp, err := r.s.deps.Apps.Import(ctx, in)
	if err != nil {
		o.Action, o.Error, o.Notes = "failed", err.Error(), keptNote(restored)
		r.add(o)
		return
	}
	o.ID, o.Action, o.Notes = imp.App.ID, "imported", slices.Concat(notes, imp.Notes, outsideNote(in.Spec))
	if t := in.Spec.Source.Trigger; t != "manual" && !in.Spec.Prebuilt() || in.Spec.Prebuilt() && t == "webhook" {
		o.Notes = append(o.Notes, "point the repository webhook to this panel: "+apps.WebhookPath+imp.App.ID)
	}
	if row.SiteID != "" {
		o.Notes = append(o.Notes, "its site is made by the first deploy: set its Shield mode and hand edits again")
	}
	o.Notes = append(o.Notes, r.mapID("app", row.ID, imp.App.ID)...)
	o.Notes = append(o.Notes, r.dropLinks(dataKind, row.ID)...)
	r.add(o)
	if !c.Deploy || in.Paused {
		return
	}
	d := MigrateOutcome{Kind: "deploy", Name: row.Name}
	if d.ID, err = r.s.deps.Apps.Deploy(ctx, imp.App.ID, apps.ReleaseRequest{Trigger: "create", Actor: r.actor}); err != nil {
		d.Action, d.Error = "failed", err.Error()
	} else {
		d.Action = "started"
	}
	r.add(d)
}

func (r *run) appData(ctx context.Context, src DataSource, row db.App, p MigratePick) bool {
	o := MigrateOutcome{Kind: "data", Name: row.Name + ": " + pickName(p)}
	if strings.HasPrefix(p.Item, backups.SourcePath+":") {
		folder := r.s.sharedFolder(row.Name)
		if err := checkPick(folder, p); err != nil || filepath.Join(r.st.Config.Paths.Apps, row.Name, "shared") != folder {
			o.Action, o.Error = "failed", "the shared folder of the app must come from "+folder
			r.add(o)
			return false
		}
	}
	if !r.restorePick(ctx, src, p, &o, "what was here is kept in safety snapshot ") {
		return false
	}
	if strings.HasPrefix(p.Item, backups.SourceVolume+":") {
		o.Notes = append(o.Notes, r.mapID(dataKind, p.Item, row.ID)...)
	}
	r.add(o)
	return true
}

func (r *run) appSecrets(row db.App) (apps.ImportApp, error) {
	in := apps.ImportApp{ID: row.ID, Name: row.Name, Spec: appSpecOf(row), HostKey: row.HostKey, Paused: row.Paused != 0}
	var err error
	if in.Env, err = secrets.OpenList[apps.EnvVar](r.box, row.Env, "app-env:"+row.ID); err != nil {
		return in, fmt.Errorf("its variables cannot be opened with the backup's master key: %w", err)
	}
	open := func(b []byte, label string) (string, error) {
		if len(b) == 0 {
			return "", nil
		}
		raw, err := r.box.Open(b, label)
		return string(raw), err
	}
	if in.Token, err = open(row.Token, "app-token:"+row.ID); err != nil {
		return in, fmt.Errorf("its access token cannot be opened: %w", err)
	}
	if in.WebhookSecret, err = open(row.WebhookSecret, "app-webhook:"+row.ID); err != nil {
		return in, fmt.Errorf("its webhook secret cannot be opened: %w", err)
	}
	if in.PreviewPassword, err = open(row.PreviewPassword, "app-preview-password:"+row.ID); err != nil {
		return in, fmt.Errorf("its preview password cannot be opened: %w", err)
	}
	if row.KeyID.Valid {
		if k, ok := r.f.keys[row.KeyID.String]; ok {
			priv, err := r.box.Open(k.PrivateKey, "app-key:"+k.ID)
			if err != nil {
				return in, fmt.Errorf("its deploy key cannot be opened: %w", err)
			}
			in.Key = &apps.ImportKey{ID: k.ID, Public: k.PublicKey, Private: priv}
		}
	}
	return in, nil
}

func (r *run) appDeps(ctx context.Context, row db.App, in *apps.ImportApp) []string {
	sp := appSpecOf(row)
	var notes []string
	certID := func(old, missing string) string {
		if old == "" {
			return ""
		}
		if id, ok := r.certificate(ctx, old); ok {
			return id
		}
		notes = append(notes, missing)
		return ""
	}
	in.Spec.Run.Certificate = certID(sp.Run.Certificate, "its certificate did not move: the first deploy issues one")
	if sp.Preview != nil {
		pv := *sp.Preview
		pv.Certificate = certID(sp.Preview.Certificate, "its preview certificate did not move: previews are served over HTTP until one is set")
		in.Spec.Preview = &pv
	}
	if id := r.f.appCert(row); id != "" && sp.Run.Certificate == "" {
		if _, ok := r.certificate(ctx, id); !ok {
			notes = append(notes, "the certificate of its site did not move: the first deploy issues one")
		}
	}
	if sp.Prebuilt() {
		r.registry(ctx, sp.Build.Image)
	}
	if sp.Source.Auth == apps.AuthGitHubApp {
		notes = append(notes, r.githubApp(ctx)...)
	}
	return notes
}

func (r *run) registry(ctx context.Context, image string) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return
	}
	host := reference.Domain(named)
	for _, fr := range r.f.regs {
		if !(registries.Auth{Host: fr.Host}).Serves(host) {
			continue
		}
		if _, ok := r.regMap[fr.ID]; ok {
			return
		}
		o := MigrateOutcome{Kind: "registry", Name: fr.Name}
		local, err := r.s.deps.Registries.List(ctx)
		if err != nil {
			o.Action, o.Error = "failed", err.Error()
			r.add(o)
			return
		}
		sameHost := func(x registries.Registry) bool { return (registries.Auth{Host: x.Host}).Serves(fr.Host) }
		if i := slices.IndexFunc(local, func(x registries.Registry) bool { return sameHost(x) && x.Username == fr.Username }); i >= 0 {
			r.regMap[fr.ID], o.ID, o.Action = local[i].ID, local[i].ID, "reused"
			r.add(o)
			return
		}
		spec := registries.Spec{Name: freeRegistryName(local, fr.Name), Host: fr.Host, Username: fr.Username}
		if spec.Name != fr.Name {
			o.Notes = append(o.Notes, "the name "+fr.Name+" is taken here: this one is "+spec.Name)
		}
		if slices.ContainsFunc(local, sameHost) {
			o.Notes = append(o.Notes, "this server has another login for "+fr.Host+": check which one its pulls use")
		}
		if len(fr.Password) > 0 {
			raw, err := r.box.Open(fr.Password, "registry:"+fr.ID)
			if err != nil {
				o.Action, o.Error = "failed", "its password cannot be opened with the backup's master key: "+err.Error()
				r.add(o)
				return
			}
			pw := string(raw)
			spec.Password = &pw
		}
		reg, err := r.s.deps.Registries.Create(ctx, spec)
		if err != nil {
			o.Action, o.Error = "failed", err.Error()
			r.add(o)
			return
		}
		r.regMap[fr.ID], o.ID, o.Action = reg.ID, reg.ID, "imported"
		r.add(o)
		return
	}
}

func freeRegistryName(local []registries.Registry, name string) string {
	taken := func(n string) bool {
		return slices.ContainsFunc(local, func(x registries.Registry) bool { return x.Name == n })
	}
	out := name
	for i := 2; taken(out); i++ {
		out = textx.Cut(name, 56) + "-" + strconv.Itoa(i)
	}
	return out
}

func (r *run) githubApp(ctx context.Context) []string {
	if r.ghDone {
		return nil
	}
	r.ghDone = true
	if r.f.github == "" {
		return []string{"the other panel has no GitHub App: connect one here"}
	}
	o := MigrateOutcome{Kind: "github_app", Name: "GitHub App"}
	sealed, err := base64.StdEncoding.DecodeString(r.f.github)
	var plain []byte
	if err == nil {
		plain, err = r.box.Open(sealed, "apps-github-app")
	}
	if err != nil {
		o.Action, o.Error = "failed", "its settings cannot be opened with the backup's master key: "+err.Error()
		r.add(o)
		return nil
	}
	moved, err := r.s.deps.Apps.ImportGitHubApp(ctx, plain)
	switch {
	case err != nil:
		o.Action, o.Error = "failed", err.Error()
	case moved:
		o.Action, o.Notes = "imported", []string{"its webhook URL still points at the other panel: change it in the App settings on GitHub"}
	default:
		o.Action, o.Notes = "reused", []string{"this panel has its own GitHub App: install it on the repositories of the moved apps"}
	}
	r.add(o)
	return nil
}

func loadApps(ctx context.Context, st *store.Store, f *foreign) error {
	rows, err := st.Q.ListApps(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	byID := map[string]string{}
	for _, a := range rows {
		byID[a.ID] = a.Name
	}
	for _, a := range rows {
		switch {
		case a.ParentID != "" && a.SiteID != "":
			f.owned[a.SiteID] = "belongs to a preview of the app " + byID[a.ParentID]
		case a.SiteID != "":
			f.owned[a.SiteID] = "belongs to the app " + a.Name + ": the app makes it again when it moves"
		}
		if a.ParentID != "" {
			continue
		}
		f.apps = append(f.apps, a)
		if a.KeyID.Valid {
			k, err := st.Q.GetAppKey(ctx, a.KeyID.String)
			if err == nil {
				f.keys[k.ID] = k
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
	}
	installs, err := st.Q.ListLibraryInstalls(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, in := range installs {
		if in.SiteID != "" {
			f.owned[in.SiteID] = "belongs to the library app " + in.Name + ": install it here from the library and restore its data"
		}
	}
	if f.regs, err = st.Q.ListRegistries(ctx); err != nil {
		return err
	}
	if f.github, err = st.Q.GetSetting(ctx, githubSetting); errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return err
}
