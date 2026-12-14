//go:build vm

package vm

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/postgres"
)

type pgInstance struct {
	h    *Host
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (h *Host) pgByName(t *testing.T, name string) pgInstance {
	t.Helper()
	var list struct {
		Items []pgInstance `json:"items"`
	}
	h.API(t, "GET", "/postgres", nil, &list)
	for _, i := range list.Items {
		if i.Name == name {
			i.h = h
			return i
		}
	}
	t.Fatalf("no instance %s", name)
	return pgInstance{}
}

func (h *Host) dropPgLater(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		var list struct {
			Items []pgInstance `json:"items"`
		}
		h.API(t, "GET", "/postgres", nil, &list)
		for _, i := range list.Items {
			if i.Name != name {
				continue
			}
			status, data, err := h.Request("DELETE", "/postgres/"+i.ID+"?volume=true", nil)
			if err != nil || status >= 300 {
				t.Errorf("delete instance %s: %d %v %s", name, status, err, data)
				continue
			}
			var started struct {
				JobID string `json:"job_id"`
			}
			if json.Unmarshal(data, &started) == nil && started.JobID != "" {
				h.WaitJob(t, started.JobID)
			}
		}
	})
}

func (h *Host) newPg(t *testing.T, name string, major int) pgInstance {
	t.Helper()
	body := map[string]any{"name": name}
	if major != 0 {
		body["major"] = major
	}
	h.Job(t, "POST", "/postgres", body)
	h.dropPgLater(t, name)
	return h.pgByName(t, name)
}

func (p pgInstance) sql(t *testing.T, database, query string) string {
	t.Helper()
	p.h.WriteFile(t, "/root/vm.sql", query)
	return strings.TrimSpace(p.h.Run(t, fmt.Sprintf("docker exec -i -u postgres ingrest-pg-%s psql -v ON_ERROR_STOP=1 -tA -d %s < /root/vm.sql", p.Name, database)))
}

func (p pgInstance) waitSQL(t *testing.T, database, query, want string) {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	var got string
	for time.Now().Before(end) {
		out, err := p.h.Try(fmt.Sprintf("docker exec -u postgres ingrest-pg-%s psql -tA -d %s -c %q", p.Name, database, query))
		got = strings.TrimSpace(out)
		if err == nil && got == want {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("%s on %s: %q, want %q", query, p.Name, got, want)
}

func TestPostgresRestore(t *testing.T) {
	h := Shared(t)
	p := h.newPg(t, "rs", 0)
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key, title text); insert into items values (1, 'kept');")

	h.Job(t, "POST", "/postgres/"+p.ID+"/dumps", map[string]any{"database": "shop"})
	var dumps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", "/postgres/"+p.ID+"/dumps", nil, &dumps)
	if len(dumps.Items) == 0 {
		t.Fatal("no dump")
	}

	p.sql(t, "shop", "update items set title = 'changed'; insert into items values (2, 'later');")
	h.Job(t, "POST", "/postgres/"+p.ID+"/restore", map[string]any{"database": "shop", "mode": "clean", "dump": dumps.Items[0].ID})
	if got := p.sql(t, "shop", "select count(*), min(title) from items"); got != "1|kept" {
		t.Fatalf("after clean restore: %q", got)
	}
	if got := p.sql(t, "postgres", "select count(*) from pg_database where datname like 'ingrest_tmp%'"); got != "0" {
		t.Fatalf("temporary databases left: %s", got)
	}
	if got := p.sql(t, "postgres", "select datallowconn from pg_database where datname = 'shop'"); got != "t" {
		t.Fatalf("restored database refuses connections: %s", got)
	}

	h.Job(t, "POST", "/postgres/"+p.ID+"/restore", map[string]any{"database": "copy", "mode": "new", "dump": dumps.Items[0].ID})
	if got := p.sql(t, "copy", "select title from items"); got != "kept" {
		t.Fatalf("restore into a new database: %q", got)
	}

	h.WriteFile(t, "/root/broken.sql", "this is not a dump\x00\x01")
	var started struct {
		JobID string `json:"job_id"`
	}
	status, data, err := h.Request("POST", "/postgres/"+p.ID+"/restore", map[string]any{"database": "shop", "mode": "clean", "path": "/root/broken.sql"})
	if err != nil {
		t.Fatal(err)
	}
	if status < 300 {
		if err := json.Unmarshal(data, &started); err != nil {
			t.Fatal(err)
		}
		if got := h.jobStatus(t, started.JobID); got != "failed" {
			t.Fatalf("broken dump: job %s", got)
		}
	}
	p.waitSQL(t, "shop", "select title from items", "kept")
}

func TestPostgresPITR(t *testing.T) {
	h := Shared(t)
	p := h.newPg(t, "wal", 0)
	var storage struct {
		ID string `json:"id"`
	}
	h.Run(t, "mkdir -p /srv/vm-pitr")
	h.API(t, "POST", "/backups/storages", map[string]any{"name": "pitr", "kind": "local", "path": "/srv/vm-pitr"}, &storage)

	var set map[string]any
	h.API(t, "PUT", "/postgres/"+p.ID+"/pitr", map[string]any{"enabled": true, "storage": storage.ID}, &set)
	if id, _ := set["job_id"].(string); id != "" {
		h.WaitJob(t, id)
	}
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key, title text); insert into items values (1, 'before');")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)

	h.archived(t, p, "insert into items values (2, 'in window')")
	time.Sleep(2 * time.Second)
	target := strings.TrimSpace(h.Run(t, "date -u +%Y-%m-%dT%H:%M:%SZ"))
	time.Sleep(2 * time.Second)
	h.archived(t, p, "insert into items values (3, 'after')")

	var state map[string]any
	h.API(t, "GET", "/postgres/"+p.ID+"/pitr", nil, &state)
	if text, _ := state["last_error"].(string); text != "" {
		t.Fatalf("archiving: %s", text)
	}
	if window, _ := json.Marshal(state["window"]); !strings.Contains(string(window), "to") {
		t.Fatalf("no restore window: %v", state)
	}

	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "new", "name": "walcopy", "time": target})
	h.dropPgLater(t, "walcopy")
	copied := h.pgByName(t, "walcopy")
	copied.waitSQL(t, "shop", "select count(*) from items", "2")
	if got := copied.sql(t, "shop", "select max(title) from items where id = 2"); got != "in window" {
		t.Fatalf("restored row: %q", got)
	}

	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace", "time": target})
	p.waitSQL(t, "shop", "select count(*) from items", "2")

	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	p.waitSQL(t, "shop", "select count(*) >= 2 from items", "t")
	var off map[string]any
	h.API(t, "PUT", "/postgres/"+p.ID+"/pitr", map[string]any{"enabled": false, "storage": storage.ID}, &off)
	if id, _ := off["job_id"].(string); id != "" {
		h.WaitJob(t, id)
	}
}

func (h *Host) pitrInstance(t *testing.T, name string) (pgInstance, string) {
	t.Helper()
	return h.pitrInstanceOf(t, name, 0)
}

func (h *Host) pitrInstanceOf(t *testing.T, name string, major int) (pgInstance, string) {
	t.Helper()
	dir := "/srv/vm-pitr-" + name
	var storage struct {
		ID string `json:"id"`
	}
	h.Run(t, "mkdir -p "+dir)
	h.API(t, "POST", "/backups/storages", map[string]any{"name": name, "kind": "local", "path": dir}, &storage)
	t.Cleanup(func() {
		_, _ = h.Try("rm -rf " + dir)
		_, _, _ = h.Request("DELETE", "/backups/storages/"+storage.ID, nil)
	})
	p := h.newPg(t, name, major)
	var set map[string]any
	h.API(t, "PUT", "/postgres/"+p.ID+"/pitr", map[string]any{"enabled": true, "storage": storage.ID}, &set)
	if id, _ := set["job_id"].(string); id != "" {
		h.WaitJob(t, id)
	}
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key, title text); insert into items values (1, 'first');")
	return p, dir
}

func (h *Host) archived(t *testing.T, p pgInstance, query string) {
	t.Helper()
	p.sql(t, "shop", query)
	wal := p.sql(t, "postgres", "select pg_walfile_name(pg_switch_wal() - 1)")
	p.waitSQL(t, "postgres", "select coalesce(last_archived_wal, '') >= '"+wal+"' from pg_stat_archiver", "t")
}

func TestPostgresRestoreAfterLostBackup(t *testing.T) {
	h := Shared(t)
	p, dir := h.pitrInstance(t, "lost")
	h.archived(t, p, "insert into items values (2, 'kept')")
	time.Sleep(2 * time.Second)
	target := strings.TrimSpace(h.Run(t, "date -u +%Y-%m-%dT%H:%M:%SZ"))
	time.Sleep(2 * time.Second)
	h.archived(t, p, "insert into items values (3, 'abandoned')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace", "time": target})
	p.waitSQL(t, "shop", "select count(*) from items", "2")

	h.Run(t, "cd "+dir+" && d=$(find . -type d -path '*/pitr/"+p.ID+"/basebackups_005') && cd $d && rm -rf $(ls -t | grep -v json | head -1) $(ls -t | grep json | head -1)")
	h.archived(t, p, "insert into items values (4, 'after the restore')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	p.waitSQL(t, "shop", "select string_agg(id::text, ',' order by id) from items", "1,2,4")
}

func TestPostgresRestoreKeepsUnarchivedWAL(t *testing.T) {
	h := Shared(t)
	p, dir := h.pitrInstance(t, "tail")
	wal := strings.TrimSpace(h.Run(t, "find "+dir+" -type d -name wal_005 | head -n 1"))
	if wal == "" {
		t.Fatal("no WAL folder in the storage")
	}
	h.Run(t, "chattr +i "+wal)
	t.Cleanup(func() { _, _ = h.Try("chattr -i " + wal) })
	p.sql(t, "shop", "insert into items select g, 'unarchived' from generate_series(100, 150) g")
	p.sql(t, "postgres", "select pg_switch_wal()")
	p.sql(t, "shop", "insert into items values (151, 'current segment')")
	var job struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace", "accept_gap": true}, &job)
	status, errText, log := h.JobResult(t, job.JobID)
	if status != "succeeded" {
		t.Fatalf("restore %s: %s\n%s", status, errText, log)
	}
	if !strings.Contains(log, "did not reach the archive from the replaced data") {
		t.Errorf("no WAL copied from the replaced data:\n%s", log)
	}
	h.Run(t, "chattr -i "+wal)
	p.waitSQL(t, "shop", "select count(*) from items where id between 100 and 151", "52")
}

func TestPostgresRestoreKilledAfterPromotion(t *testing.T) {
	h := Shared(t)
	p, dir := h.pitrInstance(t, "fork")
	h.archived(t, p, "insert into items values (2, 'in window')")
	time.Sleep(2 * time.Second)
	target := strings.TrimSpace(h.Run(t, "date -u +%Y-%m-%dT%H:%M:%SZ"))
	time.Sleep(2 * time.Second)
	h.archived(t, p, "insert into items values (3, 'live')")

	var job struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace", "time": target}, &job)
	h.Run(t, "for i in $(seq 1 1200); do find "+dir+" -name '00000002.history*' | grep -q . && break; sleep 0.05; done; "+
		"docker exec -u postgres ingrest-pg-fork psql -c 'select pg_switch_wal()'; "+
		"for i in $(seq 1 100); do find "+dir+" -name '00000002000*' | grep -q . && break; sleep 0.05; done; "+
		"systemctl kill -s KILL ingrest; systemctl stop ingrest; systemctl start ingrest")
	h.waitAPI(t, time.Minute)
	p.waitSQL(t, "shop", "select count(*) from items", "3")
	if out := h.Run(t, "find "+dir+" -name '00000002000*' | wc -l"); strings.TrimSpace(out) == "0" {
		t.Skip("the panel died before the abandoned timeline reached the archive")
	}

	h.archived(t, p, "insert into items values (4, 'after the rollback')")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "inplace"})
	p.waitSQL(t, "shop", "select string_agg(id::text, ',' order by id) from items", "1,2,3,4")
}

func TestPostgresKilledDuringDatabaseSwap(t *testing.T) {
	h := Shared(t)
	p := h.newPg(t, "gate", 0)
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key); insert into items values (1);")
	h.Job(t, "POST", "/postgres/"+p.ID+"/dumps", map[string]any{"database": "shop"})
	p.sql(t, "postgres", "alter database shop allow_connections false")
	h.Run(t, "systemctl kill -s KILL ingrest; systemctl stop ingrest")
	h.Run(t, `python3 -c "import sqlite3; c = sqlite3.connect('/opt/ingrest/data/ingrest.db'); c.execute('update pg_instances set intent = ? where name = ?', ('{\"op\":\"db_swap\",\"database\":\"shop\"}', 'gate')); c.commit()"`)
	h.Run(t, "systemctl start ingrest")
	h.waitAPI(t, time.Minute)
	p.waitSQL(t, "postgres", "select datallowconn from pg_database where datname = 'shop'", "t")
}

func TestPostgresMajorUpgrade(t *testing.T) {
	h := Shared(t)
	var info struct {
		Majors []int `json:"majors"`
	}
	h.API(t, "GET", "/postgres", nil, &info)
	if len(info.Majors) < 2 {
		t.Skipf("majors: %v", info.Majors)
	}
	old, next := slices.Min(info.Majors), slices.Max(info.Majors)
	p, _ := h.pitrInstanceOf(t, "maj", old)
	p.sql(t, "shop", `create extension pg_trgm;
create index items_trgm on items using gin (title gin_trgm_ops);
create index items_fts on items using gin (to_tsvector('simple', title));
create role app login password 'app-pass-12345';
grant select, insert on items to app;`)
	h.Job(t, "PUT", "/postgres/"+p.ID+"/pooler", map[string]any{"pool_mode": "session"})
	pooled := func(step, query, want string) {
		t.Helper()
		var pl struct {
			Host  string `json:"host"`
			State string `json:"state"`
		}
		h.API(t, "GET", "/postgres/"+p.ID+"/pooler", nil, &pl)
		cmd := fmt.Sprintf("docker exec -e PGPASSWORD=app-pass-12345 ingrest-pg-%s psql -h %s -p %d -U app -d shop -tAc %q", p.Name, pl.Host, postgres.PoolerPort, query)
		end := time.Now().Add(60 * time.Second)
		var got string
		for time.Now().Before(end) {
			out, err := h.Try(cmd)
			got = strings.TrimSpace(out)
			if err == nil && got == want {
				return
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("%s: through the pooler (%s): %q, want %q", step, pl.State, got, want)
	}
	version := func(step string, major int) {
		t.Helper()
		if got := p.sql(t, "shop", "show server_version_num"); !strings.HasPrefix(got, strconv.Itoa(major)) {
			t.Fatalf("%s: server version %s, want %d", step, got, major)
		}
	}
	pooled("before", "select title from items where id = 1", "first")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	h.archived(t, p, "insert into items values (2, 'before upgrade')")
	time.Sleep(2 * time.Second)
	before := strings.TrimSpace(h.Run(t, "date -u +%Y-%m-%dT%H:%M:%SZ"))
	time.Sleep(2 * time.Second)
	h.archived(t, p, "insert into items values (3, 'last on old')")

	var check struct {
		Problems []string `json:"problems"`
		Notes    []string `json:"notes"`
	}
	h.API(t, "GET", fmt.Sprintf("/postgres/%s/major-upgrade?major=%d", p.ID, next), nil, &check)
	if len(check.Problems) > 0 {
		t.Fatalf("check: %q", check.Problems)
	}
	if next >= 19 && old < 19 && !slices.ContainsFunc(check.Notes, func(n string) bool { return strings.Contains(n, "rebuilt after the upgrade (2)") }) {
		t.Fatalf("notes: %q", check.Notes)
	}

	var started struct {
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/postgres/"+p.ID+"/major-upgrade", map[string]any{"major": next}, &started)
	status, errText, log := h.JobResult(t, started.JobID)
	if status != "succeeded" {
		t.Fatalf("upgrade %s: %s\n%s", status, errText, log)
	}
	order := []string{"Writing changed pages to disk before the stop", "Stopping ", "Pooler resumed", ": index ", "Collecting planner statistics", "Point-in-time recovery: earlier base backups"}
	for i := 1; i < len(order); i++ {
		if a, b := strings.Index(log, order[i-1]), strings.Index(log, order[i]); a < 0 || b < a {
			t.Fatalf("upgrade steps out of order: %q before %q\n%s", order[i-1], order[i], log)
		}
	}
	p.waitSQL(t, "shop", "select count(*) from items", "3")
	version("upgrade", next)
	pooled("after upgrade", "select count(*) from items where title % 'before upgrad'", "1")
	pooled("after upgrade, text search", "select count(*) from items where to_tsvector('simple', title) @@ 'upgrade'::tsquery", "1")
	type baseBackup struct {
		Major int `json:"major"`
	}
	var pitr struct {
		Backups   []baseBackup `json:"backups"`
		LastError string       `json:"last_error"`
	}
	h.API(t, "GET", "/postgres/"+p.ID+"/pitr", nil, &pitr)
	if pitr.LastError != "" || !slices.ContainsFunc(pitr.Backups, func(b baseBackup) bool { return b.Major == next }) {
		t.Fatalf("no base backup of %d after the upgrade: %+v", next, pitr)
	}
	h.archived(t, p, "insert into items values (4, 'on new major')")

	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "new", "name": "majold", "time": before})
	h.dropPgLater(t, "majold")
	copied := h.pgByName(t, "majold")
	copied.waitSQL(t, "shop", "select count(*) from items", "2")
	if got := copied.sql(t, "shop", "show server_version_num"); !strings.HasPrefix(got, strconv.Itoa(old)) {
		t.Fatalf("restore before the upgrade runs %s, want %d", got, old)
	}

	h.Job(t, "POST", "/postgres/"+p.ID+"/major-upgrade/rollback", nil)
	p.waitSQL(t, "shop", "select count(*) from items", "3")
	version("rollback", old)
	pooled("after rollback", "select count(*) from items", "3")

	h.Job(t, "POST", "/postgres/"+p.ID+"/major-upgrade", map[string]any{"major": next})
	p.waitSQL(t, "shop", "select count(*) from items", "3")
	version("second upgrade", next)
	h.API(t, "DELETE", "/postgres/"+p.ID+"/major-upgrade/previous", nil, nil)
	if _, err := h.Try(fmt.Sprintf("docker volume inspect ingrest-pg-%s.pg%d", p.Name, old)); err == nil {
		t.Fatal("the pre-upgrade volume stays after keep")
	}
	pooled("after keep", "select count(*) from items", "3")
}

func TestPostgresPITRRclone(t *testing.T) {
	h := Shared(t)
	p := h.newPg(t, "walr", 0)
	dav := strings.Join([]string{"127.0.0.1", "18090"}, ":")
	probe := map[string]any{"name": "dav", "kind": "rclone", "provider": "webdav", "path": "pg", "options": map[string]any{"url": "http://" + dav, "vendor": "other"}}
	var tested struct {
		Error string `json:"error"`
	}
	h.API(t, "POST", "/backups/storages/test", probe, &tested)
	if strings.Contains(tested.Error, "download") {
		t.Fatalf("the storage test timed out on the first rclone download: %s", tested.Error)
	}
	h.Run(t, "mkdir -p /srv/vm-dav && systemctl stop vm-dav 2>/dev/null; rm -rf /srv/vm-dav/pg; systemd-run --unit=vm-dav --collect $(ls /opt/ingrest/data/tools/rclone-* | grep -v [.]sum | head -n 1) serve webdav /srv/vm-dav --addr "+dav)
	t.Cleanup(func() { _, _ = h.Try("systemctl stop vm-dav") })
	h.Run(t, "for i in $(seq 1 50); do (exec 3<>/dev/tcp/127.0.0.1/18090) 2>/dev/null && exit 0; sleep 0.2; done; exit 1")
	var storage struct {
		ID string `json:"id"`
	}
	h.API(t, "POST", "/backups/storages", probe, &storage)

	var set map[string]any
	h.API(t, "PUT", "/postgres/"+p.ID+"/pitr", map[string]any{"enabled": true, "storage": storage.ID}, &set)
	if id, _ := set["job_id"].(string); id != "" {
		h.WaitJob(t, id)
	}
	p.sql(t, "postgres", "create database shop")
	p.sql(t, "shop", "create table items(id int primary key, title text); insert into items values (1, 'before');")
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/backup", nil)
	h.archived(t, p, "insert into items values (2, 'in window')")
	time.Sleep(2 * time.Second)
	target := strings.TrimSpace(h.Run(t, "date -u +%Y-%m-%dT%H:%M:%SZ"))
	time.Sleep(2 * time.Second)
	h.archived(t, p, "insert into items values (3, 'after')")

	push := func() {
		t.Helper()
		time.Sleep(walSettleDev + time.Second)
		h.runTask(t, "backups.rclone_push", 2*time.Minute)
	}
	remote := "/srv/vm-dav/pg/pitr/" + p.ID
	push()
	var state struct {
		Upload *struct {
			UploadedAt string `json:"uploaded_at"`
			Error      string `json:"error"`
			Local      bool   `json:"local"`
		} `json:"upload"`
	}
	h.API(t, "GET", "/postgres/"+p.ID+"/pitr", nil, &state)
	if state.Upload == nil || state.Upload.UploadedAt == "" || state.Upload.Error != "" || !state.Upload.Local {
		t.Fatalf("upload state %+v", state.Upload)
	}
	count := func() int {
		n, _ := strconv.Atoi(strings.TrimSpace(h.Run(t, "find "+remote+" -type f | wc -l")))
		return n
	}
	if n := count(); n < 4 || !strings.Contains(h.Run(t, "ls "+remote+"/basebackups_005"), "_backup_stop_sentinel.json") {
		t.Fatalf("remote has %d files:\n%s", n, h.Run(t, "find "+remote+" -type f"))
	}
	uploaded := count()

	h.Run(t, "systemctl stop ingrest && rm -rf /opt/ingrest/data/backups/walg-stage/"+storage.ID+" /opt/ingrest/data/backups/walg-ledger/"+storage.ID+" && systemctl start ingrest")
	h.waitAPI(t, time.Minute)
	h.API(t, "GET", "/postgres/"+p.ID+"/pitr", nil, &state)
	if state.Upload == nil || state.Upload.Local {
		t.Fatalf("a lost staging folder still counts as bound: %+v", state.Upload)
	}
	push()
	if n := count(); n < uploaded {
		t.Fatalf("an unbound staging folder deleted remote files: %d of %d", n, uploaded)
	}
	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/pull", nil)
	h.API(t, "GET", "/postgres/"+p.ID+"/pitr", nil, &state)
	if !state.Upload.Local {
		t.Fatalf("pull did not bind the folder: %+v", state.Upload)
	}

	h.Job(t, "POST", "/postgres/"+p.ID+"/pitr/restore", map[string]any{"mode": "new", "name": "walrcopy", "time": target})
	h.dropPgLater(t, "walrcopy")
	copied := h.pgByName(t, "walrcopy")
	copied.waitSQL(t, "shop", "select count(*) from items", "2")
	push()
	if n := count(); n < uploaded {
		t.Fatalf("push after the pull deleted remote files: %d of %d", n, uploaded)
	}
	var off map[string]any
	h.API(t, "PUT", "/postgres/"+p.ID+"/pitr", map[string]any{"enabled": false, "storage": storage.ID}, &off)
	if id, _ := off["job_id"].(string); id != "" {
		h.WaitJob(t, id)
	}
}
