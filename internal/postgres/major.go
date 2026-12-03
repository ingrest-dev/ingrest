package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	JobMajorUpgrade  = "postgres.major_upgrade"
	JobMajorRollback = "postgres.major_rollback"
	upgradeSlack     = 256 << 20
)

type PgPrevious struct {
	Major  int    `json:"major"`
	Image  string `json:"image"`
	Volume string `json:"volume" doc:"Volume with the data from before the major upgrade"`
}

type PgMajorCheck struct {
	From       int      `json:"from"`
	To         int      `json:"to"`
	Image      string   `json:"image"`
	DataSize   int64    `json:"data_size" doc:"Bytes in the data directory"`
	Free       int64    `json:"free" doc:"Free bytes on the volume file system"`
	Needed     int64    `json:"needed" doc:"Free bytes the upgrade needs: a full copy of the data plus slack"`
	Extensions []string `json:"extensions"`
	Pitr       bool     `json:"pitr" doc:"Point-in-time recovery is on; a new base backup is taken after the upgrade"`
	Problems   []string `json:"problems" doc:"Reasons the upgrade cannot start"`
}

type MajorParams struct {
	ID    string `json:"id"`
	Major int    `json:"major"`
}

func prevVolume(name string, major int) string {
	return ContainerName(name) + ".pg" + strconv.Itoa(major)
}

func dirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total, err
}

func (s *Service) majorTarget(r db.PgInstance, major int) (string, error) {
	if r.Kind != KindManaged {
		return "", ErrManaged
	}
	if major <= int(r.Major) {
		return "", invalid("major", "pick a newer major than %d", r.Major)
	}
	image, ok := CurrentImage(major)
	if !ok {
		return "", invalid("major", "PostgreSQL %d is not supported; supported: %v", major, Majors())
	}
	if r.PrevVolume != "" {
		return "", invalid("major", "keep or roll back the previous upgrade first (volume %s)", r.PrevVolume)
	}
	return image, nil
}

func (s *Service) CheckMajor(ctx context.Context, id string, major int) (*PgMajorCheck, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	image, err := s.majorTarget(r, major)
	if err != nil {
		return nil, err
	}
	out := &PgMajorCheck{From: int(r.Major), To: major, Image: image, Extensions: []string{}, Problems: []string{}}
	cli, err := s.client(ctx, r)
	if err != nil {
		return nil, err
	}
	path, err := volumePath(ctx, cli, ContainerName(r.Name))
	if err != nil {
		out.Problems = append(out.Problems, err.Error())
		return out, nil
	}
	if out.DataSize, err = dirSize(path); err != nil {
		out.Problems = append(out.Problems, err.Error())
	}
	out.Free = hostres.FreeBytes(path)
	out.Needed = out.DataSize + out.DataSize/10 + upgradeSlack
	if out.Free < out.Needed {
		out.Problems = append(out.Problems, fmt.Sprintf("not enough disk space: %d MiB free, %d MiB needed", out.Free>>20, out.Needed>>20))
	}
	if p, err := s.appliedRow(ctx, r.ID); err == nil && p.Enabled == 1 {
		out.Pitr = true
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		out.Problems = append(out.Problems, "the instance must be running for the check: "+err.Error())
		return out, nil
	}
	defer closeConn(conn)
	dbs, err := databases(ctx, conn)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, name := range dbs {
		dconn, err := s.connect(ctx, r, name)
		if err != nil {
			continue
		}
		rows, err := dconn.Query(ctx, "SELECT extname FROM pg_extension WHERE extname <> 'plpgsql' ORDER BY 1")
		if err == nil {
			names, _ := pgx.CollectRows(rows, pgx.RowTo[string])
			for _, n := range names {
				if !seen[n] {
					seen[n] = true
					out.Extensions = append(out.Extensions, n)
				}
			}
		}
		closeConn(dconn)
	}
	return out, nil
}

func databases(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE datallowconn ORDER BY 1")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

const stripAutoScript = `strip_auto() {
  i=0
  while [ $i -lt 100 ] && ! gosu postgres postgres -D "$NEW" -C max_connections >"$WORK/conf-check" 2>&1; do
    i=$((i+1))
    line=$(sed -n 's/.*in file ".*postgresql\.auto\.conf" line \([0-9][0-9]*\).*/\1/p' "$WORK/conf-check" | head -n 1)
    [ -n "$line" ] || return 0
    [ -f "$NEW/postgresql.auto.conf.pg$OLDMAJOR" ] || cp "$NEW/postgresql.auto.conf" "$NEW/postgresql.auto.conf.pg$OLDMAJOR"
    echo "WARNING: PostgreSQL $NEWMAJOR does not accept this line of postgresql.auto.conf, it is removed: $(sed -n "${line}p" "$NEW/postgresql.auto.conf")"
    sed -i "${line}d" "$NEW/postgresql.auto.conf"
  done
}
`

const upgradeScript = `set -eu
WORK=/pg/work
` + stripAutoScript + `OLD="/pg/old/$OLDREL"
NEW="/pg/new/$NEWREL"
mkdir -p "$NEW"
chown -R postgres:postgres /pg/new
chmod 700 "$NEW"
chown postgres:postgres /pg/work
CS=$(/local/bin/pg_controldata "$OLD" | awk -F: '/checksum version/ {gsub(/ /, "", $2); print $2}')
if [ "$CS" = "0" ]; then FLAGS="--no-data-checksums"; else FLAGS="--data-checksums"; fi
if [ "$NEWMAJOR" -lt 18 ] && [ "$CS" = "0" ]; then FLAGS=""; fi
echo "Initializing the PostgreSQL $NEWMAJOR cluster (data checksums: ${CS:-0})"
gosu postgres initdb -D "$NEW" -U "$PGUSER" --encoding=UTF8 --locale-provider=icu --icu-locale=und $FLAGS >/dev/null
cd /pg/work
echo "Running pg_upgrade --check"
gosu postgres pg_upgrade -b /local/bin -B /usr/local/bin -d "$OLD" -D "$NEW" -U "$PGUSER" --check
echo "Running pg_upgrade"
gosu postgres pg_upgrade -b /local/bin -B /usr/local/bin -d "$OLD" -D "$NEW" -U "$PGUSER" --copy
cp "$OLD/pg_hba.conf" "$NEW/pg_hba.conf"
if [ -f "$OLD/postgresql.auto.conf" ]; then cp "$OLD/postgresql.auto.conf" "$NEW/postgresql.auto.conf"; fi
chown postgres:postgres "$NEW/pg_hba.conf" "$NEW/postgresql.auto.conf"
strip_auto
if [ -f "$OLD/postgresql.conf" ]; then
  cp "$NEW/postgresql.conf" /pg/work/postgresql.conf.clean
  cp "$OLD/postgresql.conf" "$NEW/postgresql.conf"
  chown postgres:postgres "$NEW/postgresql.conf"
  if ! gosu postgres postgres -D "$NEW" -C max_connections >/pg/work/conf-check 2>&1; then
    echo "WARNING: postgresql.conf does not fit PostgreSQL $NEWMAJOR, using the default file; the old one is postgresql.conf.pg$OLDMAJOR"
    grep -E 'LOG:|FATAL:' /pg/work/conf-check || true
    mv "$NEW/postgresql.conf" "$NEW/postgresql.conf.pg$OLDMAJOR"
    cp /pg/work/postgresql.conf.clean "$NEW/postgresql.conf"
    chown postgres:postgres "$NEW/postgresql.conf"
  fi
fi
`

func (s *Service) runUpgradeHelper(ctx context.Context, cli *client.Client, r db.PgInstance, image string, major int, workVol string, log Logger) error {
	oldName := ContainerName(r.Name)
	src, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &container.Config{Image: r.Image, Cmd: []string{"true"}, Labels: map[string]string{labelSystem: "true", labelComp: "postgres-tool", labelPG: r.ID}}})
	if err != nil {
		return fmt.Errorf("old binaries: %w", err)
	}
	defer func() {
		engine.ForceRemove(ctx, cli, src.ID, true)
	}()
	cfg := &container.Config{
		Image:      image,
		User:       "root",
		Entrypoint: []string{"sh", "-c", upgradeScript},
		Env: []string{
			"PGUSER=" + r.Username, "LANG=C.UTF-8", "NEWMAJOR=" + strconv.Itoa(major), "OLDMAJOR=" + strconv.Itoa(int(r.Major)),
			"OLDREL=" + pgdataRel(int(r.Major)), "NEWREL=" + pgdataRel(major),
		},
		Labels: map[string]string{labelSystem: "true", labelComp: "postgres-tool", labelPG: r.ID},
	}
	hc := &container.HostConfig{
		NetworkMode: "none",
		ShmSize:     256 << 20,
		Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: oldName, Target: "/pg/old"},
			{Type: mount.TypeVolume, Source: workVol, Target: "/pg/new"},
			{Type: mount.TypeTmpfs, Target: "/pg/work"},
		},
	}
	helper, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc})
	if err != nil {
		return fmt.Errorf("upgrade container: %w", err)
	}
	defer func() {
		engine.ForceRemove(ctx, cli, helper.ID, true)
	}()
	log.Logf("Copying the PostgreSQL %d binaries", r.Major)
	tar, err := cli.CopyFromContainer(ctx, src.ID, client.CopyFromContainerOptions{SourcePath: "/usr/local"})
	if err != nil {
		return fmt.Errorf("copy old binaries: %w", err)
	}
	_, err = cli.CopyToContainer(ctx, helper.ID, client.CopyToContainerOptions{DestinationPath: "/", Content: tar.Content})
	_ = tar.Content.Close()
	if err != nil {
		return fmt.Errorf("copy old binaries: %w", err)
	}
	if _, err := cli.ContainerStart(ctx, helper.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start upgrade container: %w", err)
	}
	logs, err := cli.ContainerLogs(ctx, helper.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return err
	}
	_, _ = stdcopy.StdCopy(log, log, logs)
	_ = logs.Close()
	wait := cli.ContainerWait(ctx, helper.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case res := <-wait.Result:
		if res.StatusCode != 0 {
			return fmt.Errorf("pg_upgrade failed with status %d", res.StatusCode)
		}
		return nil
	case err := <-wait.Error:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) RunMajorUpgrade(ctx context.Context, log Logger, p MajorParams) (err error) {
	r, err := s.row(ctx, p.ID)
	if err != nil {
		return err
	}
	if err := s.startable(ctx, p.ID); err != nil {
		return err
	}
	if r, err = s.settle(ctx, log, r); err != nil {
		return err
	}
	image, err := s.majorTarget(r, p.Major)
	if err != nil {
		return err
	}
	if err := s.noReplicas(ctx, r.ID, "a major upgrade"); err != nil {
		return err
	}
	if err := s.writable(ctx, r.ID); err != nil {
		return err
	}
	check, err := s.CheckMajor(ctx, r.ID, p.Major)
	if err != nil {
		return err
	}
	if len(check.Problems) > 0 {
		return errors.New(strings.Join(check.Problems, "; "))
	}
	log.Logf("Upgrading %s from PostgreSQL %d to %d (%d MiB of data, %d MiB free)", r.Name, r.Major, p.Major, check.DataSize>>20, check.Free>>20)
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	if err := pull(ctx, cli, r.Image, log); err != nil {
		return err
	}
	if err := pull(ctx, cli, image, log); err != nil {
		return err
	}
	done := s.holdPooler(ctx, log, r)
	defer func() { done(err == nil) }()
	return s.swapMajor(ctx, cli, r, image, p.Major, log)
}

func (s *Service) helperVolumes(ctx context.Context, cli *client.Client, r db.PgInstance, names ...string) error {
	labels := map[string]string{labelSystem: "true", labelComp: "postgres", labelPG: r.ID}
	for _, v := range names {
		if err := removeOwned(ctx, cli, v, r.ID); err != nil {
			return fmt.Errorf("remove %s: %w", v, err)
		}
		if _, err := cli.VolumeCreate(context.WithoutCancel(ctx), client.VolumeCreateOptions{Name: v, Labels: labels}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) swapMajor(ctx context.Context, cli *client.Client, r db.PgInstance, image string, major int, log Logger) error {
	name := ContainerName(r.Name)
	work := name + ".next"
	prev := prevVolume(r.Name, int(r.Major))
	bg := context.WithoutCancel(ctx)
	s.removeHelpers(ctx, cli, r)
	if err := s.helperVolumes(ctx, cli, r, work, prev); err != nil {
		_ = removeOwned(bg, cli, work, r.ID)
		_ = removeOwned(bg, cli, prev, r.ID)
		return err
	}
	w, err := s.newSwap(ctx, cli, r, pgIntent{Op: opMajorUpgrade, Keep: prev, Incoming: work})
	if err != nil {
		_ = removeOwned(bg, cli, work, r.ID)
		_ = removeOwned(bg, cli, prev, r.ID)
		return err
	}
	old := r
	back := func(cause error) error {
		log.Logf("Upgrade failed: %v", cause)
		if err := s.undoSwap(bg, cli, w, name, old, log, fmt.Sprintf("Starting PostgreSQL %d again on the untouched data", old.Major)); err != nil {
			return errors.Join(cause, err)
		}
		return cause
	}
	if p, perr := s.appliedRow(ctx, r.ID); perr == nil && p.Enabled == 1 {
		if ferr := s.flushWAL(ctx, log, r); ferr != nil {
			log.Logf("warning: the newest WAL of PostgreSQL %d may not reach the archive: %v", r.Major, ferr)
		}
	}
	if err := w.phase(bg, phaseMoving); err != nil {
		return back(err)
	}
	started := s.now().UTC().Format(time.RFC3339)
	log.Logf("Stopping %s", name)
	if err := stopAndRemove(ctx, cli, name); err != nil {
		return back(err)
	}
	if uerr := s.migrate(ctx, cli, r, image, major, work, log); uerr != nil {
		return back(uerr)
	}
	log.Logf("Moving the PostgreSQL %d data to volume %s", r.Major, prev)
	if merr := w.stash(bg); merr != nil {
		return back(merr)
	}
	if merr := w.bringIn(); merr != nil {
		return back(merr)
	}
	r.Major, r.Image = int64(major), image
	if serr := s.createContainer(ctx, cli, r, log); serr != nil {
		return back(fmt.Errorf("PostgreSQL %d did not start: %w", major, serr))
	}
	if err := s.deps.Store.Tx(bg, func(q *db.Queries) error {
		if err := q.SetPgVersion(bg, db.SetPgVersionParams{Major: r.Major, Image: image, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
			return err
		}
		if err := q.SetPgPrevious(bg, db.SetPgPreviousParams{PrevMajor: old.Major, PrevImage: old.Image, PrevVolume: prev, PrevAt: started, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
			return err
		}
		return q.SetPgIntent(bg, db.SetPgIntentParams{ID: r.ID})
	}); err != nil {
		return back(err)
	}
	_, _ = cli.VolumeRemove(bg, work, client.VolumeRemoveOptions{Force: true})
	s.changed("upgradePgMajor", r.Name)
	s.afterMajor(ctx, r, int(old.Major), log)
	log.Logf("PostgreSQL %s is running on %d; the PostgreSQL %d data stays in volume %s until you keep the upgrade or roll back", r.Name, major, old.Major, prev)
	return nil
}

func (s *Service) afterMajor(ctx context.Context, r db.PgInstance, oldMajor int, log Logger) {
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		log.Logf("Post-upgrade steps skipped: %v", err)
		return
	}
	dbs, err := databases(ctx, conn)
	closeConn(conn)
	if err != nil {
		log.Logf("Post-upgrade steps skipped: %v", err)
		return
	}
	for _, name := range dbs {
		dconn, err := s.connect(ctx, r, name)
		if err != nil {
			log.Logf("%s: %v", name, err)
			continue
		}
		rows, err := dconn.Query(ctx, `SELECT e.extname FROM pg_extension e JOIN pg_available_extensions a ON a.name = e.extname WHERE a.default_version IS DISTINCT FROM e.extversion`)
		if err == nil {
			exts, _ := pgx.CollectRows(rows, pgx.RowTo[string])
			for _, e := range exts {
				if _, err := dconn.Exec(ctx, "ALTER EXTENSION "+pgx.Identifier{e}.Sanitize()+" UPDATE"); err != nil {
					log.Logf("%s: extension %s: %v", name, e, err)
				} else {
					log.Logf("%s: extension %s updated", name, e)
				}
			}
		}
		closeConn(dconn)
	}
	log.Logf("Collecting planner statistics")
	cmd := []string{"vacuumdb", "--all", "--analyze-in-stages"}
	if r.Major >= 18 {
		cmd = append(cmd, "--missing-stats-only")
	}
	if err := s.runTool(ctx, r, toolSpec{cmd: cmd}, io.Discard); err != nil {
		log.Logf("vacuumdb: %v", err)
	}
	log.Logf("Point-in-time recovery: earlier base backups belong to PostgreSQL %d", oldMajor)
	s.freshBaseBackup(ctx, r, log)
}

func (s *Service) freshBaseBackup(ctx context.Context, r db.PgInstance, log Logger) {
	sp, err := s.appliedRow(ctx, r.ID)
	if err != nil || sp.Enabled != 1 {
		return
	}
	s.dropPitrCache(r.ID)
	bg := context.WithoutCancel(ctx)
	w, st, err := s.walgOf(ctx, r, sp, log)
	if err == nil {
		err = s.baseBackup(ctx, log, r, sp, w, st)
	}
	if err != nil {
		log.Logf("warning: no new base backup for PostgreSQL %d: %v", r.Major, err)
		store.LogErr("record PITR error", s.deps.Store.Q.SetPgPitrError(bg, db.SetPgPitrErrorParams{LastError: fmt.Sprintf("no base backup of PostgreSQL %d: %v", r.Major, err), InstanceID: r.ID}))
	}
}

func (s *Service) RunMajorRollback(ctx context.Context, log Logger, id string) (err error) {
	r, err := s.settledRow(ctx, log, id)
	if err != nil {
		return err
	}
	if r.PrevVolume == "" || r.PrevImage == "" {
		return invalid("id", "there is no previous major version to roll back to")
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	done := s.holdPooler(ctx, log, r)
	defer func() { done(err == nil) }()
	return s.swapBack(ctx, cli, r, log)
}

func (s *Service) swapBack(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	name := ContainerName(r.Name)
	bg := context.WithoutCancel(ctx)
	prevPath, err := volumePath(ctx, cli, r.PrevVolume)
	if err != nil {
		return err
	}
	empty, err := emptyDir(prevPath)
	if err != nil {
		return err
	}
	if empty {
		return fmt.Errorf("volume %s is empty", r.PrevVolume)
	}
	side := name + ".roll"
	if err := s.helperVolumes(ctx, cli, r, side); err != nil {
		return err
	}
	w, err := s.newSwap(ctx, cli, r, pgIntent{Op: opMajorRollback, Keep: side, Incoming: r.PrevVolume, Return: true})
	if err != nil {
		_ = removeOwned(bg, cli, side, r.ID)
		return err
	}
	back := func(cause error) error {
		log.Logf("Rollback failed: %v", cause)
		if err := s.undoSwap(bg, cli, w, name, r, log, fmt.Sprintf("Starting PostgreSQL %d again", r.Major)); err != nil {
			return errors.Join(cause, err)
		}
		return cause
	}
	if err := w.phase(bg, phaseMoving); err != nil {
		return back(err)
	}
	log.Logf("Stopping %s (PostgreSQL %d)", name, r.Major)
	if err := stopAndRemove(ctx, cli, name); err != nil {
		return back(err)
	}
	log.Logf("Moving the PostgreSQL %d data to volume %s", r.Major, side)
	if err := w.stash(bg); err != nil {
		return back(err)
	}
	log.Logf("Bringing back the PostgreSQL %d data from %s", r.PrevMajor, r.PrevVolume)
	if err := w.bringIn(); err != nil {
		return back(err)
	}
	prev := r
	prev.Major, prev.Image = r.PrevMajor, r.PrevImage
	if err := s.createContainer(ctx, cli, prev, log); err != nil {
		return back(err)
	}
	if err := s.deps.Store.Tx(bg, func(q *db.Queries) error {
		if err := q.SetPgVersion(bg, db.SetPgVersionParams{Major: prev.Major, Image: prev.Image, UpdatedAt: store.Now(), ID: r.ID}); err != nil {
			return err
		}
		if err := q.SetPgPrevious(bg, db.SetPgPreviousParams{UpdatedAt: store.Now(), ID: r.ID}); err != nil {
			return err
		}
		if err := abandonUpgrade(bg, q, r, s.now()); err != nil {
			return err
		}
		return q.SetPgIntent(bg, db.SetPgIntentParams{ID: r.ID})
	}); err != nil {
		return back(err)
	}
	_ = removeOwned(bg, cli, side, r.ID)
	_ = removeOwned(bg, cli, r.PrevVolume, r.ID)
	s.dropPitrCache(r.ID)
	s.changed("rollbackPgMajor", r.Name)
	log.Logf("%s is back on PostgreSQL %d", r.Name, prev.Major)
	s.freshBaseBackup(ctx, prev, log)
	return nil
}

func abandonUpgrade(ctx context.Context, q *db.Queries, r db.PgInstance, now time.Time) error {
	if r.PrevAt == "" {
		return nil
	}
	from, err := time.Parse(time.RFC3339, r.PrevAt)
	if err != nil {
		return err
	}
	p, err := q.GetPgPitr(ctx, r.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := json.Marshal(append(parseRanges(p.Abandoned), pitrRange{From: from, To: now.UTC()}))
	if err != nil {
		return err
	}
	return q.SetPgPitrAbandoned(ctx, db.SetPgPitrAbandonedParams{Abandoned: string(raw), InstanceID: r.ID})
}

func (s *Service) KeepMajor(ctx context.Context, id string) (string, error) {
	release, err := s.exclusive(id)
	if err != nil {
		return "", err
	}
	defer release()
	r, err := s.row(ctx, id)
	if err != nil {
		return "", err
	}
	if r.Intent != "" {
		return "", ErrJobActive
	}
	if r.PrevVolume == "" {
		return r.Name, nil
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return "", err
	}
	if err := removeOwned(ctx, cli, r.PrevVolume, r.ID); err != nil {
		return "", err
	}
	if err := s.deps.Store.Q.SetPgPrevious(ctx, db.SetPgPreviousParams{UpdatedAt: store.Now(), ID: r.ID}); err != nil {
		return "", err
	}
	s.changed("keepPgMajor", r.Name)
	return r.Name, nil
}
