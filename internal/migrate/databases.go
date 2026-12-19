package migrate

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type PG interface {
	List(ctx context.Context) ([]postgres.PgInstance, error)
	Databases(ctx context.Context, id string) ([]postgres.PgDatabase, error)
	ImportRole(ctx context.Context, id, name, password string) (bool, error)
	DropRole(ctx context.Context, id, role string) error
	Credentials(ctx context.Context, id, role string) (string, *time.Time, error)
}

type MigrateDatabase struct {
	Key      string        `json:"key" doc:"Database item of the backup"`
	Name     string        `json:"name"`
	Instance string        `json:"instance" doc:"PostgreSQL instance name, the same on both servers"`
	Major    int           `json:"major" doc:"PostgreSQL major version on the other server"`
	Create   bool          `json:"create,omitempty" doc:"No instance with this name here: the move creates a managed one"`
	Role     string        `json:"role,omitempty" doc:"Role named like the database whose password the other panel keeps: it gets the same password here"`
	Exists   bool          `json:"exists,omitempty" doc:"A database with this name is on the instance here: only replace moves it, after a safety dump"`
	Imported bool          `json:"imported,omitempty" doc:"The database was moved here already"`
	Blocker  string        `json:"blocker,omitempty"`
	Notes    []string      `json:"notes"`
	Data     []MigrateData `json:"data" doc:"Sets in the keys whose newest snapshot holds the database, newest first"`
}

type MigrateDatabaseChoice struct {
	Key     string      `json:"key" minLength:"1" maxLength:"200" doc:"Database key from getMigrationInventory"`
	Data    MigratePick `json:"data" doc:"Snapshot whose dump is restored; item is the database key"`
	Replace bool        `json:"replace,omitempty" doc:"Replace a database of the same name here; a safety dump is taken first"`
}

func dbKey(key string) (instance, database string, ok bool) {
	rest, ok := strings.CutPrefix(key, backups.SourcePG+":")
	if !ok {
		return "", "", false
	}
	instance, database, ok = strings.Cut(rest, "/")
	return instance, database, ok && instance != "" && database != ""
}

func (f *foreign) managedPG(key string) (db.PgInstance, string, bool) {
	id, name, ok := dbKey(key)
	if !ok {
		return db.PgInstance{}, "", false
	}
	row, ok := f.pgs[id]
	return row, name, ok && row.Kind == postgres.KindManaged
}

func (s *Service) databases(ctx context.Context, f *foreign, latest []backups.ForeignLatest, ids map[string]string) ([]MigrateDatabase, []string) {
	out := []MigrateDatabase{}
	var notes []string
	found := map[string][]MigrateData{}
	external := map[string]bool{}
	for _, l := range latest {
		if l.ItemsErr != "" {
			notes = append(notes, fmt.Sprintf("the contents of set %s on %s could not be read (%s): its databases are not offered", l.Set, l.Storage, l.ItemsErr))
		}
		for _, it := range l.Items {
			if it.Kind != backups.SourcePG {
				continue
			}
			id, _, ok := dbKey(it.Key)
			if row, has := f.pgs[id]; ok && has && row.Kind != postgres.KindManaged {
				external[row.Name] = true
				continue
			}
			if _, _, ok := f.managedPG(it.Key); ok {
				found[it.Key] = append(found[it.Key], MigrateData{Source: l.Source, Set: l.Set, Storage: l.Storage, Snapshot: l.Snapshot, Time: l.Time, Item: it.Key})
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(external)) {
		notes = append(notes, "databases of the external server "+name+" stay there: apps moved here can keep using it")
	}
	if len(found) == 0 {
		return out, notes
	}
	local, err := s.deps.PG.List(ctx)
	if err != nil {
		return out, append(notes, "PostgreSQL here did not answer ("+err.Error()+"): databases are not offered")
	}
	dbs := map[string][]postgres.PgDatabase{}
	dbErr := map[string]error{}
	for _, key := range slices.Sorted(maps.Keys(found)) {
		row, name, _ := f.managedPG(key)
		data := found[key]
		slices.SortStableFunc(data, func(a, b MigrateData) int { return b.Time.Compare(a.Time) })
		md := MigrateDatabase{Key: key, Name: name, Instance: row.Name, Major: int(row.Major), Notes: []string{}, Data: data}
		if f.movesRole(row.ID, name) {
			md.Role = name
		}
		i := slices.IndexFunc(local, func(x postgres.PgInstance) bool { return x.Name == row.Name })
		switch {
		case i < 0:
			md.Create = true
			major, note := targetMajor(int(row.Major))
			md.Notes = append(md.Notes, note...)
			md.Notes = append(md.Notes, olderNote(major, int(row.Major))...)
		case local[i].Kind != postgres.KindManaged:
			md.Blocker = "an external server named " + row.Name + " is connected here"
		default:
			l := local[i]
			md.Notes = append(md.Notes, olderNote(l.Major, int(row.Major))...)
			if _, done := dbs[l.ID]; !done && dbErr[l.ID] == nil {
				dbs[l.ID], dbErr[l.ID] = s.deps.PG.Databases(ctx, l.ID)
			}
			if err := dbErr[l.ID]; err != nil {
				md.Notes = append(md.Notes, "PostgreSQL "+l.Name+" here did not answer ("+err.Error()+"): the move checks the database again")
				break
			}
			if slices.ContainsFunc(dbs[l.ID], func(d postgres.PgDatabase) bool { return d.Name == name }) {
				md.Imported = ids["db:"+key] == l.ID+"/"+name
				md.Exists = !md.Imported
			}
		}
		out = append(out, md)
	}
	offered := map[string][]string{}
	for _, md := range out {
		row, _, _ := f.managedPG(md.Key)
		offered[row.ID] = append(offered[row.ID], md.Name)
	}
	for _, id := range slices.Sorted(maps.Keys(offered)) {
		var other []string
		for _, sec := range f.pgRoles[id] {
			if !postgres.InternalRole(sec.Role) && !slices.Contains(offered[id], sec.Role) {
				other = append(other, sec.Role)
			}
		}
		if len(other) > 0 {
			notes = append(notes, fmt.Sprintf("roles %s of PostgreSQL %s on the other server do not move with its databases: create them here if apps use them", strings.Join(other, ", "), f.pgs[id].Name))
		}
	}
	return out, notes
}

func (f *foreign) movesRole(instance, role string) bool {
	return !postgres.InternalRole(role) && slices.ContainsFunc(f.pgRoles[instance], func(x db.PgSecret) bool { return x.Role == role })
}

func targetMajor(major int) (int, []string) {
	if _, ok := postgres.CurrentImage(major); ok {
		return major, nil
	}
	return postgres.DefaultMajor(), []string{fmt.Sprintf("PostgreSQL %d is not offered here: the new instance runs PostgreSQL %d", major, postgres.DefaultMajor())}
}

func olderNote(here, from int) []string {
	if here == 0 || here >= from {
		return nil
	}
	return []string{fmt.Sprintf("the instance here runs PostgreSQL %d, the dump comes from %d: parts that need %d fail the restore", here, from, from)}
}

func (r *run) instance(ctx context.Context, row db.PgInstance) (string, bool) {
	if id, ok := r.pgMap[row.ID]; ok {
		return id, true
	}
	if r.pgTried[row.ID] {
		return "", false
	}
	r.pgTried[row.ID] = true
	o := MigrateOutcome{Kind: "pg_instance", Name: row.Name}
	local, err := r.s.deps.PG.List(ctx)
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return "", false
	}
	if i := slices.IndexFunc(local, func(x postgres.PgInstance) bool { return x.Name == row.Name }); i >= 0 {
		if local[i].Kind != postgres.KindManaged {
			o.Action, o.Error = "skipped", "an external server named "+row.Name+" is connected here"
			r.add(o)
			return "", false
		}
		o.ID, o.Action = local[i].ID, "reused"
		r.pgMajor[row.ID] = local[i].Major
	} else {
		major, notes := targetMajor(int(row.Major))
		o.Notes = append(o.Notes, notes...)
		r.pgMajor[row.ID] = major
		inst, err := r.s.deps.CreatePG(ctx, r.log, row.Name, major)
		if inst != nil {
			o.ID = inst.ID
		}
		if err != nil {
			o.Action, o.Error = "failed", err.Error()
			r.add(o)
			return "", false
		}
		o.Action = "imported"
		if inst.Port != int(row.Port) {
			o.Notes = append(o.Notes, fmt.Sprintf("it listens on 127.0.0.1:%d here (%d on the other server); apps on its network use ingrest-pg-%s:5432 as before", inst.Port, row.Port, row.Name))
		}
	}
	r.add(o)
	r.pgMap[row.ID] = o.ID
	return o.ID, true
}

func (r *run) role(ctx context.Context, row db.PgInstance, local, name string) bool {
	key := row.ID + "/" + name
	if r.roleDone[key] || !r.f.movesRole(row.ID, name) {
		return false
	}
	r.roleDone[key] = true
	i := slices.IndexFunc(r.f.pgRoles[row.ID], func(x db.PgSecret) bool { return x.Role == name })
	sec := r.f.pgRoles[row.ID][i]
	o := MigrateOutcome{Kind: "pg_role", Name: row.Name + "/" + name}
	raw, err := r.box.Open(sec.Password, "pg-role:"+row.ID+":"+name)
	if err != nil {
		o.Action, o.Error = "failed", "its password cannot be opened with the backup's master key: "+err.Error()
		r.add(o)
		return false
	}
	created, err := r.s.deps.PG.ImportRole(ctx, local, name, string(raw))
	switch {
	case err != nil:
		o.Action, o.Error = "failed", err.Error()
	case created:
		o.Action = "imported"
	default:
		o.Action = "reused"
		if pw, _, err := r.s.deps.PG.Credentials(ctx, local, name); err != nil || pw != string(raw) {
			o.Notes = append(o.Notes, "the role exists here with another password: apps moved from the other server need the password of this server")
		}
	}
	r.add(o)
	return created
}

func (r *run) database(ctx context.Context, src DataSource, c MigrateDatabaseChoice) {
	row, name, ok := r.f.managedPG(c.Key)
	if !ok {
		r.add(MigrateOutcome{Kind: "database", Name: c.Key, Action: "failed", Error: "not a database of a managed instance in the backup"})
		return
	}
	o := MigrateOutcome{Kind: "database", Name: row.Name + "/" + name}
	local, ok := r.instance(ctx, row)
	if !ok {
		o.Action, o.Error = "skipped", "its instance did not move"
		r.add(o)
		return
	}
	list, err := r.s.deps.PG.Databases(ctx, local)
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		r.add(o)
		return
	}
	if slices.ContainsFunc(list, func(d postgres.PgDatabase) bool { return d.Name == name }) {
		if r.ids["db:"+c.Key] == local+"/"+name && !c.Replace {
			o.ID, o.Action = local+"/"+name, "reused"
			o.Notes = []string{"moved here already: its data stays as it is"}
			r.add(o)
			return
		}
		if !c.Replace {
			o.Action, o.Error = "skipped", "database "+name+" exists on "+row.Name+" here: choose replace to move it"
			r.add(o)
			return
		}
	}
	created := r.role(ctx, row, local, name)
	in := backups.ForeignInPlace{Source: c.Data.Source, Snapshot: c.Data.Snapshot, Items: []string{c.Key}, Instances: map[string]string{c.Key: local}}
	d, err := src.RestoreInPlace(ctx, r.log, in, r.runID, r.actor)
	if err != nil {
		o.Action, o.Error = "failed", err.Error()
		if created {
			if derr := r.s.deps.PG.DropRole(context.WithoutCancel(ctx), local, name); derr != nil {
				o.Notes = append(o.Notes, "role "+name+" made for it stays: "+derr.Error())
			} else {
				o.Notes = append(o.Notes, "role "+name+" made for it was removed again")
			}
		}
		r.add(o)
		return
	}
	o.ID, o.Action = local+"/"+name, "imported"
	o.Notes = append(o.Notes, olderNote(r.pgMajor[row.ID], int(row.Major))...)
	for _, res := range d.Results {
		if res.Owner != "" && res.Owner != name {
			o.Notes = append(o.Notes, "owned by "+res.Owner+" here: no role "+name+" moved with it")
		}
		if res.Safety != "" {
			o.Notes = append(o.Notes, "the database that was here is kept in safety dump "+res.Safety)
		}
	}
	o.Notes = append(o.Notes, r.mapID("db", c.Key, local+"/"+name)...)
	r.add(o)
}
