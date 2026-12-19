package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/hostres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

func dumpView(d db.PgDump) PgDump {
	v := PgDump{ID: d.ID, Database: d.Database, Format: d.Format, File: d.File, Size: d.Size, Status: d.Status, Reason: d.Reason, JobID: d.JobID, Actor: d.Actor, CreatedAt: d.CreatedAt}
	if d.FinishedAt.Valid {
		t := d.FinishedAt.Time
		v.FinishedAt = &t
	}
	if d.Reason == "drop" || d.Reason == "restore" {
		t := d.CreatedAt.Add(dropKeep)
		v.ExpiresAt = &t
	}
	return v
}

func (s *Service) Dumps(ctx context.Context, id string) ([]PgDump, error) {
	if _, err := s.row(ctx, id); err != nil {
		return nil, err
	}
	rows, err := s.deps.Store.Q.ListPgDumps(ctx, db.ListPgDumpsParams{InstanceID: id, Limit: 200})
	if err != nil {
		return nil, err
	}
	out := make([]PgDump, 0, len(rows))
	for _, d := range rows {
		out = append(out, dumpView(d))
	}
	return out, nil
}

func (s *Service) dumpRow(ctx context.Context, id string) (db.PgDump, error) {
	d, err := s.deps.Store.Q.GetPgDump(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	if _, err := s.row(ctx, d.InstanceID); err != nil {
		return d, err
	}
	return d, nil
}

func (s *Service) OpenDump(ctx context.Context, id string) (*os.File, PgDump, error) {
	d, err := s.dumpRow(ctx, id)
	if err != nil {
		return nil, PgDump{}, err
	}
	if d.Status != "succeeded" {
		return nil, PgDump{}, ErrNotFound
	}
	f, err := openRegular(s.dumpDir(d.InstanceID), d.File)
	if err != nil {
		return nil, PgDump{}, ErrNotFound
	}
	return f, dumpView(d), nil
}

func openRegular(dir, name string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	return f, nil
}

func dbConn(name string) string {
	return "dbname='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(name) + "'"
}

var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func dumpFileName(database, id string, at time.Time, ext string) string {
	return unsafeFileChars.ReplaceAllString(database, "_") + "-" + at.Format("20060102-150405") + "-" + id[len(id)-8:] + ext
}

func (s *Service) DeleteDump(ctx context.Context, id string) (PgDump, error) {
	d, err := s.dumpRow(ctx, id)
	if err != nil {
		return PgDump{}, err
	}
	if d.Status == "running" {
		return PgDump{}, fmt.Errorf("%w: the dump is still running", ErrBusy)
	}
	_ = os.Remove(filepath.Join(s.dumpDir(d.InstanceID), d.File))
	return dumpView(d), s.deps.Store.Q.DeletePgDump(ctx, id)
}

func (s *Service) PruneDumps(ctx context.Context) {
	rows, err := s.deps.Store.Q.ExpiredPgDumps(ctx, s.now().Add(-dropKeep).UTC())
	if err != nil {
		return
	}
	for _, d := range rows {
		_ = os.Remove(filepath.Join(s.dumpDir(d.InstanceID), d.File))
		_ = s.deps.Store.Q.DeletePgDump(ctx, d.ID)
	}
}

func (s *Service) FailStale(ctx context.Context) error {
	s.sweepDumpFiles(ctx)
	if err := s.deps.Store.Q.FailRunningPgDumps(ctx, sql.NullTime{Time: s.now().UTC(), Valid: true}); err != nil {
		return err
	}
	return s.recoverIntents(ctx)
}

func (s *Service) databaseExists(ctx context.Context, r db.PgInstance, name string) (owner string, err error) {
	if strings.ContainsRune(name, 0) {
		return "", fielderr.New(ErrMissing, "database", "database %q does not exist", name)
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return "", err
	}
	defer closeConn(conn)
	err = conn.QueryRow(ctx, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", name).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fielderr.New(ErrMissing, "database", "database %s does not exist", name)
	}
	return owner, err
}

type RestoreFacts struct {
	Exists     bool
	Owner      string
	CopyExists bool
	Role       bool
	User       string
}

func (s *Service) RestoreFacts(ctx context.Context, id, database, copyName string) (RestoreFacts, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return RestoreFacts{}, err
	}
	if err := s.writable(ctx, id); err != nil {
		return RestoreFacts{}, err
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return RestoreFacts{}, err
	}
	defer closeConn(conn)
	out := RestoreFacts{User: r.Username}
	err = conn.QueryRow(ctx, `SELECT
		COALESCE((SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1), ''),
		EXISTS (SELECT 1 FROM pg_database WHERE datname = $1),
		EXISTS (SELECT 1 FROM pg_database WHERE datname = $2),
		EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, database, copyName).Scan(&out.Owner, &out.Exists, &out.CopyExists, &out.Role)
	return out, err
}

func (s *Service) databaseSize(ctx context.Context, r db.PgInstance, name string) (int64, error) {
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return 0, err
	}
	defer closeConn(conn)
	var size int64
	err = conn.QueryRow(ctx, "SELECT CASE WHEN has_database_privilege(datname, 'CONNECT') THEN pg_database_size(datname) ELSE 0 END FROM pg_database WHERE datname = $1", name).Scan(&size)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, invalid("database", "database %s does not exist", name)
	}
	return size, err
}

func (s *Service) NewDump(ctx context.Context, id, database, format, reason, actor string) (*PgDump, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if format == "" {
		format = "custom"
	}
	if format != "custom" && format != "plain" {
		return nil, invalid("format", "custom or plain")
	}
	if _, err := s.databaseExists(ctx, r, database); err != nil {
		return nil, err
	}
	return s.insertDump(ctx, r, database, format, reason, actor)
}

func (s *Service) insertDump(ctx context.Context, r db.PgInstance, database, format, reason, actor string) (*PgDump, error) {
	ext := ".dump"
	if format == "plain" {
		ext = ".sql"
	}
	now := s.now().UTC()
	id := uuid.Must(uuid.NewV7()).String()
	d := db.InsertPgDumpParams{ID: id, InstanceID: r.ID, Database: database, Format: format, File: dumpFileName(database, id, now, ext), Status: "running", Reason: reason, Actor: actor, CreatedAt: now}
	if err := s.deps.Store.Q.InsertPgDump(ctx, d); err != nil {
		return nil, err
	}
	v := dumpView(db.PgDump{ID: d.ID, InstanceID: d.InstanceID, Database: d.Database, Format: d.Format, File: d.File, Status: d.Status, Reason: d.Reason, Actor: d.Actor, CreatedAt: d.CreatedAt})
	return &v, nil
}

func (s *Service) SetDumpJob(ctx context.Context, dumpID, jobID string) {
	store.LogErr("record dump job", s.deps.Store.Q.SetPgDumpJob(ctx, db.SetPgDumpJobParams{JobID: jobID, ID: dumpID}))
}

func (s *Service) FailDump(ctx context.Context, dumpID string) {
	store.LogErr("finish dump", s.deps.Store.Q.FinishPgDump(context.WithoutCancel(ctx), db.FinishPgDumpParams{Status: "failed", FinishedAt: sql.NullTime{Time: s.now().UTC(), Valid: true}, ID: dumpID}))
}

type DumpParams struct {
	DumpID string `json:"dump_id"`
}

func (s *Service) RunDump(ctx context.Context, log Logger, p DumpParams) error {
	d, err := s.dumpRow(ctx, p.DumpID)
	if err != nil {
		return err
	}
	err = s.dump(ctx, log, d, false)
	status := "succeeded"
	var size int64
	if err != nil {
		status = "failed"
		_ = os.Remove(filepath.Join(s.dumpDir(d.InstanceID), d.File))
	} else if st, serr := os.Lstat(filepath.Join(s.dumpDir(d.InstanceID), d.File)); serr == nil {
		size = st.Size()
	}
	store.LogErr("finish dump", s.deps.Store.Q.FinishPgDump(context.WithoutCancel(ctx), db.FinishPgDumpParams{Status: status, Size: size, FinishedAt: sql.NullTime{Time: s.now().UTC(), Valid: true}, ID: d.ID}))
	r, _ := s.row(context.WithoutCancel(ctx), d.InstanceID)
	s.changed("dumpPgDatabase", r.Name)
	return err
}

func dumpFlags(format string, raw bool) []string {
	switch {
	case format == "plain":
		return []string{"-Fp"}
	case raw:
		return []string{"-Fc", "-Z0"}
	}
	return []string{"-Fc"}
}

func (s *Service) dump(ctx context.Context, log Logger, d db.PgDump, raw bool) error {
	r, err := s.row(ctx, d.InstanceID)
	if err != nil {
		return err
	}
	if _, err := s.ensureDumpDir(r.ID); err != nil {
		return err
	}
	flags := dumpFlags(d.Format, raw)
	log.Logf("pg_dump %s %s → %s", strings.Join(flags, " "), d.Database, d.File)
	start := time.Now()
	cmd := append(append([]string{"pg_dump"}, flags...), "--no-password", "-d", dbConn(d.Database), "-f", "/dumps/"+d.File)
	if err := s.runTool(ctx, r, toolSpec{cmd: cmd}, log); err != nil {
		return err
	}
	if st, err := os.Lstat(filepath.Join(s.dumpDir(r.ID), d.File)); err == nil {
		log.Logf("Dump written: %s in %s", fsutil.HumanBytes(st.Size()), time.Since(start).Round(time.Millisecond))
	}
	return nil
}

type DropParams struct {
	Instance string `json:"instance"`
	Database string `json:"database"`
	DumpID   string `json:"dump_id,omitempty"`
}

func (s *Service) PrepareDrop(ctx context.Context, id, database string, dump bool, actor string) (*DropParams, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, err
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if database == r.Dbname {
		return nil, invalid("database", "the maintenance database cannot be dropped")
	}
	if _, err := s.databaseExists(ctx, r, database); errors.Is(err, ErrMissing) {
		return nil, &MissingDBError{Name: database, Err: err}
	} else if err != nil {
		return nil, err
	}
	err = s.with(ctx, id, "", func(conn *pgx.Conn, _ db.PgInstance) error {
		var template bool
		if err := conn.QueryRow(ctx, "SELECT datistemplate FROM pg_database WHERE datname = $1", database).Scan(&template); err != nil {
			return sqlErr(err)
		}
		if template {
			return invalid("database", "template databases cannot be dropped")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	p := &DropParams{Instance: id, Database: database}
	if dump {
		d, err := s.insertDump(ctx, r, database, "custom", "drop", actor)
		if err != nil {
			return nil, err
		}
		p.DumpID = d.ID
	}
	return p, nil
}

func (s *Service) RunDrop(ctx context.Context, log Logger, p DropParams) error {
	r, err := s.row(ctx, p.Instance)
	if err != nil {
		return err
	}
	if p.DumpID != "" {
		log.Logf("Final dump before dropping %s", p.Database)
		if err := s.RunDump(ctx, log, DumpParams{DumpID: p.DumpID}); err != nil {
			return fmt.Errorf("final dump failed, the database is kept: %w", err)
		}
	}
	log.Logf("Terminating connections and dropping %s", p.Database)
	if err := s.dropDatabase(ctx, r, p.Database); err != nil {
		return err
	}
	log.Logf("Database %s dropped", p.Database)
	s.changed("dropPgDatabase", r.Name)
	return nil
}

type RestoreInput struct {
	Dump     string `json:"dump,omitempty" doc:"Id of a dump of this instance"`
	Path     string `json:"path,omitempty" maxLength:"4096" doc:"Absolute path of a file on the server, e.g. uploaded with the file manager"`
	Database string `json:"database" minLength:"1" maxLength:"63"`
	Mode     string `json:"mode" enum:"clean,new" doc:"clean restores into a temporary database and swaps it with the existing one after success (a safety dump is taken first; needs disk space for both); new creates the database"`
	Owner    string `json:"owner,omitempty" maxLength:"63" doc:"new: owner role; default the instance user"`
}

type RestoreParams struct {
	Instance string `json:"instance"`
	Source   string `json:"source"`
	Temp     bool   `json:"temp"`
	Database string `json:"database"`
	Mode     string `json:"mode"`
	Owner    string `json:"owner"`
	SafetyID string `json:"safety_id,omitempty"`
}

func (s *Service) PrepareRestore(ctx context.Context, id string, in RestoreInput, actor string) (*RestoreParams, string, error) {
	if err := s.writable(ctx, id); err != nil {
		return nil, "", err
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if err := validDBName("database", in.Database); err != nil && in.Mode == "new" {
		return nil, "", err
	}
	p := &RestoreParams{Instance: id, Database: in.Database, Mode: in.Mode, Owner: in.Owner}
	var label string
	switch {
	case in.Dump != "" && in.Path != "":
		return nil, "", invalid("path", "choose a dump or a file")
	case in.Dump != "":
		d, err := s.dumpRow(ctx, in.Dump)
		if err != nil || d.InstanceID != id || d.Status != "succeeded" {
			return nil, "", invalid("dump", "dump not found")
		}
		p.Source, label = d.File, d.File
	case in.Path != "":
		if !filepath.IsAbs(in.Path) {
			return nil, "", invalid("path", "must be an absolute path")
		}
		real, err := filepath.EvalSymlinks(in.Path)
		if err != nil {
			return nil, "", invalid("path", "file not found")
		}
		st, err := os.Lstat(real)
		if err != nil || !st.Mode().IsRegular() {
			return nil, "", invalid("path", "file not found")
		}
		p.Source, p.Temp, label = real, true, filepath.Base(in.Path)
	default:
		return nil, "", invalid("dump", "choose a dump or a file")
	}
	owner, err := s.databaseExists(ctx, r, in.Database)
	var fe *fielderr.Error
	switch {
	case in.Mode == "clean" && err != nil:
		return nil, "", err
	case in.Mode == "clean":
		p.Owner = owner
		d, err := s.insertDump(ctx, r, in.Database, "custom", "restore", actor)
		if err != nil {
			return nil, "", err
		}
		p.SafetyID = d.ID
	case in.Mode == "new" && err == nil:
		return nil, "", invalid("database", "database %s exists", in.Database)
	case in.Mode == "new" && !errors.As(err, &fe):
		return nil, "", err
	case in.Mode == "new":
		if p.Owner == "" {
			p.Owner = r.Username
		}
		conn, err := s.connect(ctx, r, "")
		if err != nil {
			return nil, "", err
		}
		err = validRole(ctx, conn, "owner", p.Owner)
		closeConn(conn)
		if err != nil {
			return nil, "", err
		}
	default:
		return nil, "", invalid("mode", "clean or new")
	}
	return p, label, nil
}

func (s *Service) RunRestore(ctx context.Context, log Logger, p RestoreParams) (err error) {
	r, err := s.row(ctx, p.Instance)
	if err != nil {
		return err
	}
	if r, err = s.settle(ctx, log, r); err != nil {
		return err
	}
	dir, err := s.ensureDumpDir(r.ID)
	if err != nil {
		return err
	}
	file := p.Source
	if p.Temp {
		file = "restore-" + uuid.Must(uuid.NewV7()).String() + filepath.Ext(p.Source)
		log.Logf("Copying %s", p.Source)
		if err := s.copyIn(p.Source, dir, file); err != nil {
			return err
		}
		defer os.Remove(filepath.Join(dir, file))
	}
	format, err := detectFormat(filepath.Join(dir, file))
	if err != nil {
		return err
	}
	log.Logf("Format: %s", format)
	s.sweepRestores(ctx, log, r)
	if p.SafetyID != "" {
		log.Logf("Safety dump of %s", p.Database)
		if err := s.RunDump(ctx, log, DumpParams{DumpID: p.SafetyID}); err != nil {
			return fmt.Errorf("safety dump failed, nothing was restored: %w", err)
		}
	}
	conn, err := s.connect(ctx, r, adminDB(r, p.Database))
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, createReaderIfMissing); err != nil {
		log.Logf("The dump may name the role %s, which cannot be created here: %v", readerRole, sqlErr(err))
	}
	target := restoreTmpPrefix + randomSuffix()
	var props *dbProps
	var create string
	if p.Mode == "clean" {
		if props, err = readProps(ctx, conn, p.Database); err != nil {
			closeConn(conn)
			return err
		}
		create = createDatabaseSQL(target, p.Owner, props)
		log.Logf("Restoring into the temporary database %s; %s stays as it is until the restore succeeds", target, p.Database)
	} else {
		create = fmt.Sprintf("CREATE DATABASE %s OWNER %s", ident(target), ident(p.Owner))
		log.Logf("Creating database %s owned by %s; the restore runs in %s until it succeeds", p.Database, p.Owner, target)
	}
	if err := s.noteTemp(ctx, r.ID, target, true); err != nil {
		closeConn(conn)
		return err
	}
	if _, err := conn.Exec(ctx, create); err != nil {
		closeConn(conn)
		_ = s.noteTemp(context.WithoutCancel(ctx), r.ID, target, false)
		return sqlErr(err)
	}
	defer func() {
		bg := context.WithoutCancel(ctx)
		if err == nil {
			_ = s.noteTemp(bg, r.ID, target, false)
			return
		}
		if derr := s.dropDatabase(bg, r, target); derr != nil {
			log.Logf("warning: %s stays: %v", target, derr)
		} else {
			_ = s.noteTemp(bg, r.ID, target, false)
		}
		if p.Mode == "clean" {
			log.Logf("Database %s was not changed", p.Database)
		}
	}()
	statements := []string{"REVOKE CONNECT ON DATABASE " + ident(target) + " FROM PUBLIC"}
	if props != nil {
		statements = propStatements(target, props)
	}
	for _, q := range statements {
		if _, err := conn.Exec(ctx, q); err != nil {
			closeConn(conn)
			return sqlErr(err)
		}
	}
	closeConn(conn)
	path := "/dumps/" + file
	tolerant := format == "custom" || format == "tar"
	var (
		list     string
		dumpedBy int
	)
	if tolerant {
		var lerr error
		if list, dumpedBy, lerr = s.restoreList(ctx, log, r, dir, file, target); lerr != nil {
			return lerr
		}
		defer os.Remove(filepath.Join(dir, list))
	} else {
		dumpedBy = plainDumpedBy(dir, file, format == "gzip")
	}
	var cmd []string
	if needsTimeoutStrip(int(r.Major), dumpedBy) {
		log.Logf("PostgreSQL %d does not know transaction_timeout, which pg_dump 17 and newer set: the restore drops that line and runs through psql without parallel jobs", r.Major)
		cmd = strippedRestoreCmd(restoreSource(format, path, "/dumps/"+list, p.Owner), dbConn(target), tolerant)
	} else {
		switch format {
		case "custom", "tar":
			cmd = []string{"pg_restore", "--no-password", "--no-owner", "--role=" + p.Owner, "-d", dbConn(target), "-L", "/dumps/" + list}
			if format == "custom" {
				cmd = append(cmd, "--jobs=4")
			}
			cmd = append(cmd, path)
		case "gzip":
			cmd = gzipRestoreCmd(path, dbConn(target))
		default:
			cmd = []string{"psql", "--no-password", "-v", "ON_ERROR_STOP=1", "-q", "-d", dbConn(target), "-f", path}
		}
	}
	log.Logf("%s", strings.Join(cmd[:min(len(cmd), 3)], " ")+" …")
	out := &textx.TailWriter{Max: 1 << 20}
	if err := s.runTool(ctx, r, toolSpec{cmd: cmd}, io.MultiWriter(log, out)); err != nil {
		var te *ToolError
		roles, ok := missingRoles(out.String())
		if !tolerant || !errors.As(err, &te) || te.Code != 1 || !ok {
			return err
		}
		log.Logf("warning: restored without the grants of missing roles: %s; create the roles and repeat the grants", strings.Join(roles, "; "))
	}
	log.Logf("ANALYZE")
	if err := s.with(ctx, r.ID, target, func(c *pgx.Conn, _ db.PgInstance) error {
		_, err := c.Exec(ctx, "ANALYZE")
		return err
	}); err != nil {
		log.Logf("ANALYZE failed: %v", err)
	}
	if p.Mode == "clean" {
		log.Logf("Swapping %s with the restored database", p.Database)
		if err := s.swapDatabase(ctx, log, r, target, p.Database); err != nil {
			return err
		}
	} else if err := s.renameDatabase(ctx, r, target, p.Database); err != nil {
		return err
	}
	log.Logf("Restored into %s", p.Database)
	s.changed("restorePgDatabase", r.Name)
	return nil
}

var extensionEntry = regexp.MustCompile(`^\d+; \d+ \d+ (?:EXTENSION - |COMMENT - EXTENSION )(\S+)`)

func (s *Service) restoreList(ctx context.Context, log Logger, r db.PgInstance, dir, file, database string) (string, int, error) {
	var toc bytes.Buffer
	if err := s.runTool(ctx, r, toolSpec{cmd: []string{"pg_restore", "-l", "/dumps/" + file}}, &toc); err != nil {
		return "", 0, fmt.Errorf("read dump contents: %w", err)
	}
	dumpedBy := dumpedByMajor(toc.Bytes())
	var out strings.Builder
	var exts []string
	for line := range strings.Lines(toc.String()) {
		if m := extensionEntry.FindStringSubmatch(line); m != nil {
			if !strings.Contains(line, "COMMENT") && !slices.Contains(exts, m[1]) {
				exts = append(exts, m[1])
			}
			out.WriteString(";" + line)
			continue
		}
		out.WriteString(line)
	}
	if len(exts) > 0 {
		log.Logf("Extensions: %s", strings.Join(exts, ", "))
		if err := s.with(ctx, r.ID, database, func(c *pgx.Conn, _ db.PgInstance) error {
			for _, e := range exts {
				if err := createExtension(ctx, c, e); err != nil {
					return fmt.Errorf("extension %s: %w", e, sqlErr(err))
				}
			}
			return nil
		}); err != nil {
			return "", 0, err
		}
	}
	name := file + ".list"
	if err := s.writeOwned(dir, name, strings.NewReader(out.String()), 0o600, pgUID, pgUID); err != nil {
		return "", 0, err
	}
	return name, dumpedBy, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func copyFile(src, dst string) error {
	in, err := openRegular(filepath.Dir(src), filepath.Base(src))
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func (s *Service) copyIn(src, dir, name string) error {
	in, err := openRegular(filepath.Dir(src), filepath.Base(src))
	if err != nil {
		return err
	}
	defer in.Close()
	return s.writeOwned(dir, name, in, 0o600, pgUID, pgUID)
}

func (s *Service) CheckDump(ctx context.Context, log Logger, id, path string) error {
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	dir, err := s.ensureDumpDir(r.ID)
	if err != nil {
		return err
	}
	file := "check-" + uuid.Must(uuid.NewV7()).String() + ".dump"
	if err := s.copyIn(path, dir, file); err != nil {
		return err
	}
	defer os.Remove(filepath.Join(dir, file))
	return s.runTool(ctx, r, toolSpec{cmd: []string{"pg_restore", "-l", "/dumps/" + file}}, io.Discard)
}

func (s *Service) DumpTo(ctx context.Context, log Logger, id, database, format string, raw bool, dst string) error {
	if format != "plain" {
		format = "custom"
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return err
	}
	size, err := s.databaseSize(ctx, r, database)
	if err != nil {
		return err
	}
	if raw && format == "custom" {
		if err := hostres.CheckFree(s.dumpDir(r.ID), "uncompressed dump of "+database, size); err != nil {
			log.Logf("%v: the dump stays compressed", err)
			raw = false
		}
	}
	file := "backup-" + uuid.Must(uuid.NewV7()).String() + ".dump"
	if err := s.dump(ctx, log, db.PgDump{InstanceID: r.ID, Database: database, Format: format, File: file}, raw); err != nil {
		_ = os.Remove(filepath.Join(s.dumpDir(r.ID), file))
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	src := filepath.Join(s.dumpDir(r.ID), file)
	if st, err := os.Lstat(src); err != nil || !st.Mode().IsRegular() {
		_ = os.Remove(src)
		return errors.New("the dump is not a regular file")
	}
	if err := os.Rename(src, dst); err != nil {
		defer os.Remove(src)
		_ = os.Remove(dst)
		return copyFile(src, dst)
	}
	return nil
}
