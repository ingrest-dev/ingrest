package postgres

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	restoreTmpPrefix = "ingrest_tmp_"
	restoreOldPrefix = "ingrest_old_"
	swapAttempts     = 6
)

var binaryMagic = []struct {
	magic []byte
	name  string
}{
	{[]byte("PK\x03\x04"), "a zip archive"},
	{[]byte{0x28, 0xb5, 0x2f, 0xfd}, "a zstd file"},
	{[]byte("BZh"), "a bzip2 file"},
	{[]byte{0xfd, '7', 'z', 'X', 'Z', 0}, "an xz file"},
	{[]byte{'7', 'z', 0xbc, 0xaf}, "a 7z archive"},
}

func isTar(head []byte) bool { return len(head) >= 262 && string(head[257:262]) == "ustar" }

func checkHead(head []byte) error {
	for _, m := range binaryMagic {
		if bytes.HasPrefix(head, m.magic) {
			return fmt.Errorf("the file is %s, not a PostgreSQL dump", m.name)
		}
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return errors.New("the file is binary and not a PostgreSQL dump")
	}
	return nil
}

func scanPlain(r io.Reader) error {
	b := bufio.NewReaderSize(r, 1<<16)
	head, err := b.Peek(1 << 16)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(head) == 0 {
		return errors.New("the file is empty")
	}
	if err := checkHead(head); err != nil {
		return err
	}
	start := true
	for {
		chunk, err := b.ReadSlice('\n')
		if start && (bytes.HasPrefix(chunk, []byte(`\connect `)) || bytes.HasPrefix(chunk, []byte(`\c `))) {
			return errors.New(`the dump switches databases with \connect, so it was made with pg_dump --create or pg_dumpall; use a dump of a single database`)
		}
		start = err == nil
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case errors.Is(err, bufio.ErrBufferFull):
		case err != nil:
			return err
		}
	}
}

func checkGzip(f io.Reader) error {
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("the gzip file is damaged: %w", err)
	}
	defer func() { _ = gz.Close() }()
	b := bufio.NewReaderSize(gz, 1<<16)
	head, err := b.Peek(1 << 12)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("the gzip file is damaged: %w", err)
	}
	switch {
	case bytes.HasPrefix(head, []byte("PGDMP")):
		return errors.New("the file is a gzipped custom dump; unpack it first")
	case isTar(head):
		return errors.New("the file is a gzipped tar archive; unpack it first")
	}
	if err := scanPlain(b); err != nil {
		if errors.Is(err, gzip.ErrChecksum) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, gzip.ErrHeader) {
			return fmt.Errorf("the gzip file is damaged: %w", err)
		}
		return err
	}
	return nil
}

func detectFormat(path string) (string, error) {
	f, err := openRegular(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte("PGDMP")):
		return "custom", nil
	case isTar(head):
		return "tar", nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if bytes.HasPrefix(head, []byte{0x1f, 0x8b}) {
		if err := checkGzip(f); err != nil {
			return "", invalid("path", "%s", err)
		}
		return "gzip", nil
	}
	if err := scanPlain(f); err != nil {
		return "", invalid("path", "%s", err)
	}
	return "plain", nil
}

func gzipRestoreCmd(path, conn string) []string {
	script := fmt.Sprintf(`s=$(mktemp)
{ gunzip -c %s || echo failed > "$s"; } | psql --no-password -v ON_ERROR_STOP=1 -q -d %s
rc=$?
if [ -s "$s" ]; then rm -f "$s"; echo "gunzip failed" >&2; exit 1; fi
rm -f "$s"
exit $rc`, shellQuote(path), shellQuote(conn))
	return []string{"sh", "-c", script}
}

const noTimeoutFilter = `awk 'd || NR > 50 || $0 != "SET transaction_timeout = 0;" { print; next } { d = 1 }'`

var dumpedByLine = regexp.MustCompile(`Dumped by pg_dump version:? (\d+)`)

func dumpedByMajor(head []byte) int {
	m := dumpedByLine.FindSubmatch(head)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n
}

func plainDumpedBy(dir, file string, gz bool) int {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(file)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	var src io.Reader = f
	if gz {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return 0
		}
		defer func() { _ = zr.Close() }()
		src = zr
	}
	head := make([]byte, 4096)
	n, _ := io.ReadFull(src, head)
	return dumpedByMajor(head[:n])
}

func needsTimeoutStrip(target, dumpedBy int) bool {
	return target > 0 && target < 17 && (dumpedBy == 0 || dumpedBy >= 17)
}

func restoreSource(format, path, list, owner string) string {
	switch format {
	case "custom", "tar":
		return shellJoin("pg_restore", "--no-owner", "--role="+owner, "-L", list, "-f", "-", path)
	case "gzip":
		return shellJoin("gunzip", "-c", path)
	}
	return shellJoin("cat", path)
}

func strippedRestoreCmd(src, conn string, tolerant bool) []string {
	psql := "psql --no-password -q -d " + shellQuote(conn)
	if !tolerant {
		return []string{"sh", "-c", fmt.Sprintf("set -o pipefail\n%s | %s | %s -v ON_ERROR_STOP=1", src, noTimeoutFilter, psql)}
	}
	return []string{"sh", "-c", fmt.Sprintf(`set -o pipefail
e=$(mktemp)
{ %s | %s | %s 2>&1 >&3 | tee "$e" >&2; } 3>&1
rc=$?
if [ $rc -eq 0 ] && grep -q 'ERROR:' "$e"; then rc=1; fi
rm -f "$e"
exit $rc`, src, noTimeoutFilter, psql)}
}

func shellJoin(args ...string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = shellQuote(a)
	}
	return strings.Join(out, " ")
}

type dbProps struct {
	raw      map[string]any
	tblspace string
	comment  string
	aclNull  bool
	grants   []dbGrant
	settings []dbSetting
}

type dbGrant struct {
	Grantee, Privilege string
	Grantable          bool
}

type dbSetting struct {
	Role, Entry string
}

func readProps(ctx context.Context, conn *pgx.Conn, name string) (*dbProps, error) {
	p := &dbProps{}
	var raw []byte
	var comment *string
	err := conn.QueryRow(ctx, `SELECT to_jsonb(d), t.spcname, d.datacl IS NULL, shobj_description(d.oid, 'pg_database')
		FROM pg_database d JOIN pg_tablespace t ON t.oid = d.dattablespace WHERE d.datname = $1`, name).Scan(&raw, &p.tblspace, &p.aclNull, &comment)
	if err != nil {
		return nil, sqlErr(err)
	}
	if err := json.Unmarshal(raw, &p.raw); err != nil {
		return nil, err
	}
	if comment != nil {
		p.comment = *comment
	}
	var enc string
	if err := conn.QueryRow(ctx, "SELECT pg_encoding_to_char(encoding) FROM pg_database WHERE datname = $1", name).Scan(&enc); err != nil {
		return nil, sqlErr(err)
	}
	p.raw["encoding"] = enc
	rows, err := conn.Query(ctx, `SELECT COALESCE(g.rolname, ''), a.privilege_type, a.is_grantable
		FROM pg_database d CROSS JOIN LATERAL aclexplode(d.datacl) a LEFT JOIN pg_roles g ON g.oid = a.grantee
		WHERE d.datname = $1 AND a.grantee <> d.datdba`, name)
	if err != nil {
		return nil, sqlErr(err)
	}
	p.grants, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (dbGrant, error) {
		var g dbGrant
		return g, row.Scan(&g.Grantee, &g.Privilege, &g.Grantable)
	})
	if err != nil {
		return nil, sqlErr(err)
	}
	rows, err = conn.Query(ctx, `SELECT COALESCE(r.rolname, ''), unnest(s.setconfig)
		FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase LEFT JOIN pg_roles r ON r.oid = s.setrole
		WHERE d.datname = $1`, name)
	if err != nil {
		return nil, sqlErr(err)
	}
	p.settings, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (dbSetting, error) {
		var v dbSetting
		return v, row.Scan(&v.Role, &v.Entry)
	})
	return p, sqlErr(err)
}

func (p *dbProps) text(keys ...string) string {
	for _, k := range keys {
		if v, ok := p.raw[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func createDatabaseSQL(name, owner string, p *dbProps) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE DATABASE %s OWNER %s TEMPLATE template0", ident(name), ident(owner))
	if v := p.text("encoding"); v != "" {
		fmt.Fprintf(&b, " ENCODING %s", literal(v))
	}
	if v := p.text("datcollate"); v != "" {
		fmt.Fprintf(&b, " LC_COLLATE %s", literal(v))
	}
	if v := p.text("datctype"); v != "" {
		fmt.Fprintf(&b, " LC_CTYPE %s", literal(v))
	}
	locale := p.text("datlocale", "daticulocale")
	switch p.text("datlocprovider") {
	case "i":
		b.WriteString(" LOCALE_PROVIDER icu")
		if locale != "" {
			fmt.Fprintf(&b, " ICU_LOCALE %s", literal(locale))
		}
		if v := p.text("daticurules"); v != "" {
			fmt.Fprintf(&b, " ICU_RULES %s", literal(v))
		}
	case "b":
		b.WriteString(" LOCALE_PROVIDER builtin")
		if locale != "" {
			fmt.Fprintf(&b, " BUILTIN_LOCALE %s", literal(locale))
		}
	case "c":
		b.WriteString(" LOCALE_PROVIDER libc")
	}
	if p.tblspace != "" && p.tblspace != "pg_default" {
		fmt.Fprintf(&b, " TABLESPACE %s", ident(p.tblspace))
	}
	if v, ok := p.raw["datconnlimit"].(float64); ok && v >= 0 {
		fmt.Fprintf(&b, " CONNECTION LIMIT %d", int(v))
	}
	return b.String()
}

func splitGUCList(v string) []string {
	var out []string
	for i := 0; i < len(v); {
		for i < len(v) && (v[i] == ' ' || v[i] == '\t' || v[i] == '\n' || v[i] == ',') {
			i++
		}
		if i >= len(v) {
			break
		}
		var item strings.Builder
		if v[i] == '"' {
			i++
			for i < len(v) {
				if v[i] == '"' {
					if i+1 < len(v) && v[i+1] == '"' {
						item.WriteByte('"')
						i += 2
						continue
					}
					i++
					break
				}
				item.WriteByte(v[i])
				i++
			}
		} else {
			for i < len(v) && v[i] != ',' && v[i] != ' ' && v[i] != '\t' && v[i] != '\n' {
				item.WriteByte(v[i])
				i++
			}
		}
		out = append(out, item.String())
	}
	return out
}

var gucLists = []string{"local_preload_libraries", "search_path", "session_preload_libraries", "shared_preload_libraries", "temp_tablespaces", "unix_socket_directories"}

func settingSQL(database string, v dbSetting) string {
	name, value, _ := strings.Cut(v.Entry, "=")
	val := literal(value)
	if slices.Contains(gucLists, strings.ToLower(name)) {
		items := splitGUCList(value)
		quoted := make([]string, len(items))
		for i, it := range items {
			quoted[i] = literal(it)
		}
		val = strings.Join(quoted, ", ")
		if len(items) == 0 {
			val = "''"
		}
	}
	if v.Role != "" {
		return fmt.Sprintf("ALTER ROLE %s IN DATABASE %s SET %s TO %s", ident(v.Role), ident(database), ident(name), val)
	}
	return fmt.Sprintf("ALTER DATABASE %s SET %s TO %s", ident(database), ident(name), val)
}

func propStatements(database string, p *dbProps) []string {
	var out []string
	if !p.aclNull {
		out = append(out, "REVOKE ALL ON DATABASE "+ident(database)+" FROM PUBLIC")
		for _, g := range p.grants {
			to := "PUBLIC"
			if g.Grantee != "" {
				to = ident(g.Grantee)
			}
			stmt := fmt.Sprintf("GRANT %s ON DATABASE %s TO %s", g.Privilege, ident(database), to)
			if g.Grantable {
				stmt += " WITH GRANT OPTION"
			}
			out = append(out, stmt)
		}
	}
	for _, v := range p.settings {
		out = append(out, settingSQL(database, v))
	}
	if p.comment != "" {
		out = append(out, "COMMENT ON DATABASE "+ident(database)+" IS "+literal(p.comment))
	}
	return out
}

func randomSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func adminDB(r db.PgInstance, target string) string {
	if target != r.Dbname {
		return ""
	}
	if target == "postgres" {
		return "template1"
	}
	return "postgres"
}

func tempKey(id string) string { return "postgres.restore_temp." + id }

func (s *Service) tempNames(ctx context.Context, id string) ([]string, error) {
	var names []string
	_, err := store.LoadJSON(ctx, s.deps.Store.Q, tempKey(id), &names)
	if errors.Is(err, store.ErrDamaged) {
		slog.Warn("unreadable list of restore databases, starting a new one", "instance", id, "err", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return names, nil
}

func (s *Service) noteTemp(ctx context.Context, id, name string, add bool) error {
	return s.editTemps(ctx, id, func(names []string) []string {
		names = slices.DeleteFunc(names, func(n string) bool { return n == name })
		if add {
			names = append(names, name)
		}
		return names
	})
}

func (s *Service) untrackTemps(ctx context.Context, id string, gone []string) error {
	if len(gone) == 0 {
		return nil
	}
	return s.editTemps(ctx, id, func(names []string) []string {
		return slices.DeleteFunc(names, func(n string) bool { return slices.Contains(gone, n) })
	})
}

func (s *Service) editTemps(ctx context.Context, id string, edit func([]string) []string) error {
	s.tempMu.Lock()
	defer s.tempMu.Unlock()
	names, err := s.tempNames(ctx, id)
	if err != nil {
		return err
	}
	names = edit(names)
	if len(names) == 0 {
		return s.deps.Store.Q.DeleteSetting(ctx, tempKey(id))
	}
	return store.SaveJSON(ctx, s.deps.Store.Q, tempKey(id), names)
}

func (s *Service) sweepRestores(ctx context.Context, log Logger, r db.PgInstance) {
	names, err := s.tempNames(ctx, r.ID)
	if err != nil || len(names) == 0 {
		return
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return
	}
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE datname = ANY($1)", names)
	if err != nil {
		closeConn(conn)
		return
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[string])
	closeConn(conn)
	if err != nil {
		return
	}
	var gone []string
	for _, n := range names {
		if slices.Contains(present, n) {
			log.Logf("Removing %s left by an interrupted restore", n)
			if err := s.dropDatabase(ctx, r, n); err != nil {
				log.Logf("warning: %s stays: %v", n, err)
				continue
			}
		}
		gone = append(gone, n)
	}
	_ = s.untrackTemps(ctx, r.ID, gone)
}

func (s *Service) allowConnections(ctx context.Context, conn *pgx.Conn, r db.PgInstance, target string) error {
	stmt := "ALTER DATABASE " + ident(target) + " ALLOW_CONNECTIONS true"
	if _, err := conn.Exec(ctx, stmt); err == nil {
		return nil
	}
	return s.reopenDB(ctx, r, target)
}

func (s *Service) reopenDatabase(ctx context.Context, r db.PgInstance, target string) error {
	conn, err := s.connect(ctx, r, adminDB(r, target))
	if err != nil {
		return err
	}
	defer closeConn(conn)
	_, err = conn.Exec(ctx, "ALTER DATABASE "+ident(target)+" ALLOW_CONNECTIONS true")
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "3D000" {
		return nil
	}
	return err
}

func (s *Service) renameDatabase(ctx context.Context, r db.PgInstance, from, to string) error {
	conn, err := s.connect(ctx, r, adminDB(r, to))
	if err != nil {
		return err
	}
	defer closeConn(conn)
	return retryInUse(ctx, conn, from, func() error {
		_, err := conn.Exec(ctx, "ALTER DATABASE "+ident(from)+" RENAME TO "+ident(to))
		return err
	})
}

func retryInUse(ctx context.Context, conn *pgx.Conn, database string, op func() error) error {
	var last error
	for i := range swapAttempts {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		if _, err := conn.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", database); err != nil {
			return sqlErr(err)
		}
		if last = op(); last == nil {
			return nil
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](last); !ok || pgErr.Code != "55006" {
			return sqlErr(last)
		}
	}
	return sqlErr(last)
}

func (s *Service) swapDatabase(ctx context.Context, log Logger, r db.PgInstance, tmp, target string) error {
	conn, err := s.connect(ctx, r, adminDB(r, target))
	if err != nil {
		return err
	}
	defer closeConn(conn)
	old := restoreOldPrefix + randomSuffix()
	if err := s.noteTemp(ctx, r.ID, old, true); err != nil {
		return err
	}
	swapped := false
	defer func() {
		if !swapped {
			_ = s.noteTemp(context.WithoutCancel(ctx), r.ID, old, false)
		}
	}()
	if err := s.saveIntent(ctx, r.ID, &pgIntent{Op: opDbSwap, Database: target}); err != nil {
		return err
	}
	if resume, err := s.holdDB(ctx, log, r, target); err != nil {
		log.Logf("Pooler clients of %s not disconnected: %v", target, err)
	} else {
		defer resume()
	}
	defer func() {
		bg := context.WithoutCancel(ctx)
		if !swapped {
			if err := s.allowConnections(bg, conn, r, target); err != nil {
				log.Logf("warning: connections to %s stay refused; the panel retries: %v", target, sqlErr(err))
				return
			}
		}
		if err := s.saveIntent(bg, r.ID, nil); err != nil {
			log.Logf("warning: %v", err)
		}
	}()
	if _, err := conn.Exec(ctx, "ALTER DATABASE "+ident(target)+" ALLOW_CONNECTIONS false"); err != nil {
		return sqlErr(err)
	}
	err = retryInUse(ctx, conn, target, func() error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "ALTER DATABASE "+ident(target)+" RENAME TO "+ident(old)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "ALTER DATABASE "+ident(tmp)+" RENAME TO "+ident(target))
			return err
		})
	})
	if err != nil {
		return err
	}
	swapped = true
	if err := s.dropDatabase(context.WithoutCancel(ctx), r, old); err != nil {
		log.Logf("warning: the replaced database stays as %s: %v", old, err)
		return nil
	}
	_ = s.noteTemp(context.WithoutCancel(ctx), r.ID, old, false)
	return nil
}

var missingRole = regexp.MustCompile(`role "[^"]+" does not exist`)

func missingRoles(out string) ([]string, bool) {
	var found []string
	for line := range strings.Lines(out) {
		if !strings.Contains(strings.ToLower(line), "error:") {
			continue
		}
		m := missingRole.FindString(line)
		if m == "" {
			return nil, false
		}
		if !slices.Contains(found, m) {
			found = append(found, m)
		}
	}
	return found, len(found) > 0
}

func (s *Service) sweepDumpFiles(ctx context.Context) {
	root := filepath.Join(s.deps.Data, "postgres")
	for _, pattern := range []string{"push-*", "fetch-*"} {
		left, _ := filepath.Glob(filepath.Join(root, "tmp", pattern))
		for _, dir := range left {
			_ = os.RemoveAll(dir)
		}
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(root, d.Name(), "dumps")
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			n := e.Name()
			if strings.HasPrefix(n, "backup-") || strings.HasPrefix(n, "restore-") || strings.HasPrefix(n, "check-") || strings.HasSuffix(n, ".list") {
				_ = os.Remove(filepath.Join(dir, n))
			}
		}
	}
	rows, err := s.deps.Store.Q.RunningPgDumps(ctx)
	if err != nil {
		return
	}
	for _, d := range rows {
		_ = os.Remove(filepath.Join(s.dumpDir(d.InstanceID), d.File))
	}
}
