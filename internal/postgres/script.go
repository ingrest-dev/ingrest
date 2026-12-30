package postgres

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	maxStatement = 1 << 30
	maxLogLine   = 1 << 20
)

const identPattern = `("(?:[^"]|"")+"|[A-Za-z_\x80-\x{10FFFF}][\w$\x80-\x{10FFFF}]*)`

var (
	copyStdinRe   = regexp.MustCompile(`(?is)^COPY\s.*\sFROM\s+STDIN\b`)
	stdStringsRe  = regexp.MustCompile(`(?i)^SET\s+(?:SESSION\s+)?standard_conforming_strings\s*(?:=|\sTO\s)\s*'?(on|off)\b`)
	createExtRe   = regexp.MustCompile(`(?is)^CREATE\s+EXTENSION\s+(?:IF\s+NOT\s+EXISTS\s+)?` + identPattern + `(?:\s+(?:WITH\s+)?SCHEMA\s+` + identPattern + `)?`)
	createSchRe   = regexp.MustCompile(`(?is)^CREATE\s+SCHEMA\s+(?:IF\s+NOT\s+EXISTS\s+)?` + identPattern + `(?:\s+AUTHORIZATION\s+` + identPattern + `)?\s*;?$`)
	cascadeRe     = regexp.MustCompile(`(?i)\sCASCADE\s*;?$`)
	dropExtRe     = regexp.MustCompile(`(?i)^DROP\s+EXTENSION\s`)
	dropSchRe     = regexp.MustCompile(`(?is)^(DROP\s+SCHEMA\s+(?:IF\s+EXISTS\s+)?)(` + identPattern + `(?:\s*,\s*` + identPattern + `)*)(\s+(?:CASCADE|RESTRICT))?\s*;?$`)
	identRunRe    = regexp.MustCompile(identPattern)
	ownerToRe     = regexp.MustCompile(`(?is)^ALTER\s.+\sOWNER\s+TO\s+` + identPattern + `\s*;?$`)
	panelDoneRe   = regexp.MustCompile(`(?is)^(?:COMMENT\s+ON\s+EXTENSION\s|CREATE\s+(?:OR\s+REPLACE\s+)?(?:TRUSTED\s+)?(?:PROCEDURAL\s+)?LANGUAGE\s+"?plpgsql"?\s*;?$)`)
	optionalRe    = regexp.MustCompile(`(?is)^(?:GRANT|REVOKE|COMMENT\s+ON|SECURITY\s+LABEL|ALTER\s+DEFAULT\s+PRIVILEGES|SET\s+SESSION\s+AUTHORIZATION|(?:CREATE|ALTER)\s+(?:EVENT\s+TRIGGER|SUBSCRIPTION|PUBLICATION))\s`)
	publicationRe = regexp.MustCompile(`^(?:CREATE PUBLICATION ` + identPattern + ` FOR ALL (?:TABLES|SEQUENCES)(?:, ALL (?:TABLES|SEQUENCES))?(?: WITH \([a-z_]+ = (?:'[a-z, ]*'|[a-z]+)(?:, [a-z_]+ = (?:'[a-z, ]*'|[a-z]+))*\))?|ALTER PUBLICATION ` + identPattern + ` ADD TABLES IN SCHEMA ` + identPattern + `);?$`)
	rowSecRe      = regexp.MustCompile(`(?i)^(ENABLE|DISABLE)\s+ROW\s+LEVEL\s+SECURITY$`)
	ownerActionRe = regexp.MustCompile(`(?i)^OWNER\s+TO\s+` + identPattern + `$`)
	alterHeadRe   = regexp.MustCompile(`(?is)^(ALTER\s+(?:TABLE|FOREIGN\s+TABLE|MATERIALIZED\s+VIEW|INDEX|VIEW|SEQUENCE)\s+)(IF\s+EXISTS\s+)?((?:ONLY\s+)?(` + identPattern + `(?:\s*\.\s*` + identPattern + `)?)(?:\s*\*)?)\s+(.+?)\s*;?$`)
	resetAllRe    = regexp.MustCompile(`(?i)^(?:RESET|DISCARD)\s+ALL\s*;?$`)
	splitAlterRe  = regexp.MustCompile(`(?i)\b(?:ROW\s+LEVEL\s+SECURITY|OWNER\s+TO)\b`)
	needsRoleRe   = regexp.MustCompile(`(?is)^(?:ALTER|DROP|SET|CREATE\s+(?:POLICY|USER\s+MAPPING|SCHEMA))\s`)
	rowsIntoRe    = regexp.MustCompile(`(?is)^(?:COPY|INSERT\s+INTO)\s+` + identPattern + `\s*\.\s*` + identPattern)
	setvalRe      = regexp.MustCompile(`(?is)^SELECT\s+pg_catalog\.setval\s*\(\s*'((?:[^']|'')+)'`)
	guardedRe     = regexp.MustCompile(`(?is)^(?:GRANT|REVOKE|COMMENT|SECURITY\s+LABEL|CREATE|ALTER|DROP|SET\s+SESSION\s+AUTHORIZATION|SET\s+transaction_timeout)\s`)
	grantRe       = regexp.MustCompile(`(?is)^(?:GRANT|REVOKE)\s.*?\bON\b`)
	allGrantRe    = regexp.MustCompile(`(?is)^((?:GRANT|REVOKE)\s.*?\bON\s+)ALL\s+(TABLE|SEQUENCE|FUNCTION|PROCEDURE|ROUTINE)S\s+IN\s+SCHEMA\s+(` + identPattern + `(?:\s*,\s*` + identPattern + `)*)(\s+(?:TO|FROM)\s.*)$`)
	defaultAclRe  = regexp.MustCompile(`(?is)^ALTER\s+DEFAULT\s+PRIVILEGES\s`)
	forRoleRe     = regexp.MustCompile(`(?is)^ALTER\s+DEFAULT\s+PRIVILEGES\s(?:IN\s+SCHEMA\s.*?\s)?\s*FOR\s+(?:ROLE|USER)\s`)
	sessionRoleRe = regexp.MustCompile(`(?i)"(?:[^"]|"")*"|\b(?:CURRENT_USER|CURRENT_ROLE|SESSION_USER)\b`)
	grantedByRe   = regexp.MustCompile(`(?is)\s+GRANTED\s+BY\s+` + identPattern + `(\s+(?:CASCADE|RESTRICT))?\s*;?$`)
	encodingRe    = regexp.MustCompile(`(?i)^SET\s+client_encoding\s*=\s*'([\w-]+)';?$`)
	sharedGrantRe = regexp.MustCompile(`(?i)\bON\s+(?:DATABASE|TABLESPACE|PARAMETER)\b`)
	timeoutRe     = regexp.MustCompile(`(?i)^SET\s+transaction_timeout\s`)
	optionalCodes = []string{"42501", "42704", "42883", "42P01", "3F000", "22023"}
)

var refusedClasses = []string{"01", "0A", "0L", "0P", "22", "2B", "3F", "42"}

const grantTargets = `SELECT pg_catalog.convert_to(name, $3::pg_catalog.name) FROM (
	SELECT pg_catalog.format('%I.%I', nspname, relname) AS name, relowner AS owner, nspname, CASE relkind WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END AS kind
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = relnamespace WHERE relkind IN ('r', 'v', 'm', 'f', 'p', 'S')
	UNION ALL SELECT pg_catalog.format('%I.%I(%s)', nspname, proname, pg_catalog.oidvectortypes(proargtypes)), proowner, nspname, CASE pg_catalog.to_jsonb(p)->>'prokind' WHEN 'p' THEN 'PROCEDURE' ELSE 'FUNCTION' END
		FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = pronamespace) x
	WHERE nspname = ANY($1::pg_catalog.text[]) AND owner = (SELECT oid FROM pg_catalog.pg_roles WHERE rolname = current_user)
		AND (kind = $2::pg_catalog.text OR $2::pg_catalog.text = 'ROUTINE' AND kind IN ('FUNCTION', 'PROCEDURE'))`

const scriptPath = `SELECT pg_catalog.convert_to(pg_catalog.array_to_string(ARRAY(SELECT pg_catalog.quote_ident(s) FROM pg_catalog.unnest(pg_catalog.current_schemas(false)) s), ', '), $1::pg_catalog.name)`

type sqlScript struct {
	r         *bufio.Reader
	line      int
	stdString bool
	end       byte
}

func newScript(r io.Reader) *sqlScript {
	s := &sqlScript{r: bufio.NewReaderSize(r, 1<<18), line: 1, stdString: true, end: ';'}
	if bom, _ := s.r.Peek(3); bytes.Equal(bom, []byte("\xef\xbb\xbf")) {
		_, _ = s.r.Discard(3)
	}
	return s
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func (s *sqlScript) read() (byte, error) {
	c, err := s.r.ReadByte()
	if err == nil && c == '\n' {
		s.line++
	}
	return c, err
}

func (s *sqlScript) peek() byte {
	b, err := s.r.Peek(1)
	if err != nil {
		return 0
	}
	return b[0]
}

func (s *sqlScript) skipLine() error {
	for {
		c, err := s.read()
		if err != nil || c == '\n' {
			return err
		}
	}
}

func (s *sqlScript) skipComment() error {
	for depth := 1; depth > 0; {
		c, err := s.read()
		if err != nil {
			return err
		}
		switch {
		case c == '*' && s.peek() == '/':
			depth--
			_, _ = s.read()
		case c == '/' && s.peek() == '*':
			depth++
			_, _ = s.read()
		}
	}
	return nil
}

func (s *sqlScript) quoted(b *bytes.Buffer, end byte, escapes bool) error {
	for {
		c, err := s.read()
		if err != nil {
			return err
		}
		b.WriteByte(c)
		if b.Len() > maxStatement {
			return errStatementSize
		}
		if c == end {
			if s.peek() != end {
				return nil
			}
			_, _ = s.read()
			b.WriteByte(end)
			continue
		}
		if escapes && c == '\\' {
			if c, err = s.read(); err != nil {
				return err
			}
			b.WriteByte(c)
		}
	}
}

func (s *sqlScript) dollarTag() string {
	head, _ := s.r.Peek(130)
	for i, c := range head {
		if c == '$' {
			return "$" + string(head[:i+1])
		}
		if !isIdentByte(c) || i == 0 && c >= '0' && c <= '9' {
			break
		}
	}
	return ""
}

func (s *sqlScript) dollarQuoted(b *bytes.Buffer, tag string) error {
	_, _ = io.CopyN(b, s.r, int64(len(tag)-1))
	start := b.Len()
	for {
		c, err := s.read()
		if err != nil {
			return err
		}
		b.WriteByte(c)
		if b.Len() > maxStatement {
			return errStatementSize
		}
		if c == '$' && b.Len()-start >= len(tag) && bytes.HasSuffix(b.Bytes(), []byte(tag)) {
			return nil
		}
	}
}

var errStatementSize = errors.New("a statement of the dump is over 1 GiB")

type bodyDepth struct {
	words []string
	depth int
}

func (d *bodyDepth) word(w string) {
	w = strings.ToLower(w)
	if len(d.words) < 4 {
		d.words = append(d.words, w)
	}
	if !d.routine() {
		return
	}
	switch {
	case w == "begin", w == "case" && d.depth > 0:
		d.depth++
	case w == "end" && d.depth > 0:
		d.depth--
	}
}

func (d *bodyDepth) routine() bool {
	if len(d.words) == 0 || d.words[0] != "create" {
		return false
	}
	rest := d.words[1:]
	if len(rest) > 1 && rest[0] == "or" && rest[1] == "replace" {
		rest = rest[2:]
	}
	return len(rest) > 0 && (rest[0] == "function" || rest[0] == "procedure")
}

func (s *sqlScript) next() (string, error) {
	var b bytes.Buffer
	var body bodyDepth
	parens := 0
	done := func(err error) (string, error) {
		if !errors.Is(err, io.EOF) {
			return "", err
		}
		if stmt := strings.TrimSpace(b.String()); stmt != "" {
			return stmt, nil
		}
		return "", io.EOF
	}
	for {
		c, err := s.read()
		if err != nil {
			return done(err)
		}
		if b.Len() > maxStatement {
			return "", errStatementSize
		}
		switch {
		case b.Len() == 0 && (c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'):
		case c == '-' && s.peek() == '-':
			if err := s.skipLine(); err != nil {
				return done(err)
			}
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
		case c == '/' && s.peek() == '*':
			_, _ = s.read()
			if err := s.skipComment(); err != nil {
				return done(err)
			}
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
		case c == '\\':
			line, err := s.r.ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return "", err
			}
			meta := strings.TrimSpace(line)
			name, _, _ := strings.Cut(meta, " ")
			if b.Len() > 0 || name != "restrict" && name != "unrestrict" {
				return "", fmt.Errorf(`line %d: the file uses the psql command \%s; a restore runs only SQL, so take the command out of the file`, s.line, name)
			}
			if err == nil {
				s.line++
			}
		case c == '\'':
			escapes := !s.stdString
			if n := b.Len(); n > 0 && (b.Bytes()[n-1]|0x20) == 'e' && (n == 1 || !isIdentByte(b.Bytes()[n-2])) {
				escapes = true
			}
			b.WriteByte(c)
			if err := s.quoted(&b, c, escapes); err != nil {
				return done(err)
			}
		case c == '"':
			b.WriteByte(c)
			if err := s.quoted(&b, c, false); err != nil {
				return done(err)
			}
		case c == '$':
			b.WriteByte(c)
			if tag := s.dollarTag(); tag != "" {
				if err := s.dollarQuoted(&b, tag); err != nil {
					return done(err)
				}
			}
		case isIdentByte(c):
			start := b.Len()
			b.WriteByte(c)
			for next := s.peek(); next != 0 && isIdentByte(next); next = s.peek() {
				c, _ = s.read()
				b.WriteByte(c)
			}
			if parens == 0 {
				body.word(string(b.Bytes()[start:]))
			}
		case c == s.end && parens == 0 && body.depth == 0:
			if b.Len() == 0 {
				continue
			}
			b.WriteByte(c)
			stmt := b.String()
			if m := stdStringsRe.FindStringSubmatch(stmt); m != nil {
				s.stdString = strings.EqualFold(m[1], "on")
			}
			return stmt, nil
		default:
			switch c {
			case '(', '[':
				parens++
			case ')', ']':
				parens = max(parens-1, 0)
			}
			b.WriteByte(c)
		}
	}
}

type copyRows struct {
	s    *sqlScript
	left []byte
	mid  bool
	over bool
}

func (s *sqlScript) rows() (*copyRows, error) {
	if err := s.skipLine(); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return &copyRows{s: s}, nil
}

func (c *copyRows) Read(p []byte) (int, error) {
	if len(c.left) == 0 {
		if c.over {
			return 0, io.EOF
		}
		chunk, err := c.s.r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) && !errors.Is(err, io.EOF) {
			return 0, err
		}
		c.over = errors.Is(err, io.EOF)
		if err == nil {
			c.s.line++
		}
		if !c.mid && string(bytes.TrimRight(chunk, "\r\n")) == `\.` {
			c.over = true
			return 0, io.EOF
		}
		c.mid = err != nil
		c.left = chunk
	}
	n := copy(p, c.left)
	c.left = c.left[n:]
	return n, nil
}

func (c *copyRows) drain() error {
	_, err := io.Copy(io.Discard, c)
	return err
}

func unquoteIdent(name string) string {
	if strings.HasPrefix(name, `"`) {
		return strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	}
	return strings.ToLower(name)
}

type dumpExtension struct {
	name, schema string
	cascade      bool
}

func scriptExtensions(r io.Reader) ([]dumpExtension, error) {
	s := newScript(r)
	var out []dumpExtension
	for {
		stmt, err := s.next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if copyStdinRe.MatchString(stmt) {
			rows, err := s.rows()
			if err == nil {
				err = rows.drain()
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		if m := createExtRe.FindStringSubmatch(stmt); m != nil {
			e := dumpExtension{name: unquoteIdent(m[1]), cascade: cascadeRe.MatchString(stmt)}
			if m[2] != "" {
				e.schema = unquoteIdent(m[2])
			}
			out = append(out, e)
		}
	}
}

type scriptFile struct {
	io.Reader
	f *os.File
}

func (f scriptFile) Close() error { return f.f.Close() }

func openScript(dir, file string, gz bool) (io.ReadCloser, error) {
	f, err := openRegular(dir, file)
	if err != nil || !gz {
		return f, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return scriptFile{Reader: zr, f: f}, nil
}

type skippedSQL struct{ stmt, reason string }

func (k skippedSQL) String() string {
	stmt := strings.Join(strings.Fields(k.stmt), " ")
	if r := []rune(stmt); len(r) > 300 {
		stmt = string(r[:300]) + "…"
	}
	return stmt + " (" + k.reason + ")"
}

type ownerSQL struct{ stmt, role string }

func ownerChange(stmt string) (ownerSQL, bool) {
	m := ownerToRe.FindStringSubmatch(stmt)
	if m == nil {
		return ownerSQL{}, false
	}
	return ownerSQL{stmt: stmt, role: unquoteIdent(m[1])}, true
}

func repeatable(stmt string) bool {
	return defaultAclRe.MatchString(stmt) || grantRe.MatchString(stmt) && !sharedGrantRe.MatchString(stmt)
}

func scriptOwners(r io.Reader, owner string) (out dumpOwners, err error) {
	s := newScript(r)
	for {
		stmt, err := s.next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return dumpOwners{}, err
		}
		if o, ok := ownerChange(stmt); ok && o.role != owner {
			out.changes = append(out.changes, o)
		} else if repeatable(stmt) {
			if g, again := newGrant(stmt, owner); again {
				out.grants = append(out.grants, g)
			}
		} else if m := encodingRe.FindStringSubmatch(stmt); m != nil {
			out.encoding = m[1]
		}
	}
}

type grantSQL struct {
	stmt, path string
	runs       []string
	wide       bool
}

func newGrant(stmt, owner string) (grantSQL, bool) {
	run := grantedByRe.ReplaceAllString(stmt, "$2")
	run = sessionRoleRe.ReplaceAllStringFunc(run, func(word string) string {
		if word[0] == '"' {
			return word
		}
		return ident(owner)
	})
	return grantSQL{stmt: stmt, runs: []string{run}}, !defaultAclRe.MatchString(stmt) || forRoleRe.MatchString(stmt)
}

func serverEncoding(conn *pgx.Conn) string { return conn.PgConn().ParameterStatus("server_encoding") }

func recoded(ctx context.Context, conn *pgx.Conn, text, to string) (string, error) {
	from := conn.PgConn().ParameterStatus("client_encoding")
	plain := !strings.ContainsFunc(text, func(r rune) bool { return r >= utf8.RuneSelf })
	if plain || from == to || from == "SQL_ASCII" || to == "SQL_ASCII" {
		return text, nil
	}
	var out []byte
	err := conn.QueryRow(ctx, "SELECT pg_catalog.convert($1::pg_catalog.bytea, $2::pg_catalog.name, $3::pg_catalog.name)", pgx.QueryExecModeExec, []byte(text), from, to).Scan(&out)
	return string(out), err
}

func (o ownerSQL) recoded(ctx context.Context, conn *pgx.Conn) (ownerSQL, error) {
	at := ownerToRe.FindStringSubmatchIndex(o.stmt)
	head, err := recoded(ctx, conn, o.stmt[:at[2]], serverEncoding(conn))
	if err != nil {
		return o, err
	}
	role := o.role
	if conn.PgConn().ParameterStatus("client_encoding") != serverEncoding(conn) {
		if role, err = recoded(ctx, conn, role, "UTF8"); err != nil && !unreadable(err) {
			return o, err
		}
		role = cmp.Or(role, o.role)
	}
	return ownerSQL{stmt: head + ident(role), role: role}, nil
}

type dumpOwners struct {
	changes []ownerSQL
	grants  []grantSQL
	moved   bool
	check   bool

	encoding string
}

type scriptResult struct {
	skipped []skippedSQL
	owners  dumpOwners
}

const scriptSavepoint = "ingrest_restore"

func execScript(ctx context.Context, pc *pgconn.PgConn, stmt string) error {
	if pc.TxStatus() != 'T' || !guardedRe.MatchString(stmt) {
		return pc.Exec(ctx, stmt).Close()
	}
	if err := pc.Exec(ctx, "SAVEPOINT "+scriptSavepoint).Close(); err != nil {
		return err
	}
	err := pc.Exec(ctx, stmt).Close()
	if pc.TxStatus() == 'E' {
		if back := pc.Exec(ctx, "ROLLBACK TO SAVEPOINT "+scriptSavepoint).Close(); back != nil {
			return errors.Join(err, back)
		}
	}
	return errors.Join(err, pc.Exec(ctx, "RELEASE SAVEPOINT "+scriptSavepoint).Close())
}

func keepSchemas(stmt string, schemas []string) string {
	m := dropSchRe.FindStringSubmatch(stmt)
	if m == nil {
		return stmt
	}
	names := identRunRe.FindAllString(m[2], -1)
	left := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(schemas, unquoteIdent(n)) })
	switch len(left) {
	case len(names):
		return stmt
	case 0:
		return ""
	}
	return m[1] + strings.Join(left, ", ") + m[len(m)-1] + ";"
}

func optional(stmt string, pe *pgconn.PgError) bool {
	return missingRole.MatchString(pe.Message) && (needsRoleRe.MatchString(stmt) || optionalRe.MatchString(stmt)) ||
		optionalRe.MatchString(stmt) && slices.Contains(optionalCodes, pe.Code)
}

type closedTable struct {
	schema, name, quoted string
}

const closedReason = "it belongs to an extension, and the restore has no administrator rights"

func closedTarget(stmt string, closed []closedTable) string {
	into, value := rowsIntoRe.FindStringSubmatch(stmt), setvalRe.FindStringSubmatch(stmt)
	for _, c := range closed {
		if into != nil && unquoteIdent(into[1]) == c.schema && unquoteIdent(into[2]) == c.name ||
			value != nil && strings.ReplaceAll(value[1], "''", "'") == c.quoted {
			return "the content of " + c.quoted
		}
	}
	return ""
}

type alteration struct {
	head, exists, target, table string
	actions                     []string
}

func readAlter(stmt string, stdString bool) (a alteration, ok bool) {
	if !splitAlterRe.MatchString(stmt) {
		return a, false
	}
	m := alterHeadRe.FindStringSubmatch(stmt)
	if m == nil {
		return a, false
	}
	a = alteration{head: m[1], exists: m[2], target: m[3], table: m[4]}
	s := newScript(strings.NewReader(m[len(m)-1]))
	s.stdString, s.end = stdString, ','
	for {
		action, err := s.next()
		if errors.Is(err, io.EOF) {
			return a, len(a.actions) > 0
		}
		if err != nil {
			return a, false
		}
		a.actions = append(a.actions, strings.TrimSpace(strings.TrimSuffix(action, ",")))
	}
}

func (a alteration) take(action *regexp.Regexp) (rest, taken string) {
	var left []string
	for _, one := range a.actions {
		if action.MatchString(one) {
			taken = one
		} else {
			left = append(left, one)
		}
	}
	if len(left) > 0 {
		rest = a.head + a.exists + a.target + " " + strings.Join(left, ", ")
	}
	return rest, taken
}

func splitOwner(stmt string, stdString bool) (rest, owner string) {
	a, ok := readAlter(stmt, stdString)
	if !ok || len(a.actions) == 1 {
		return "", stmt
	}
	rest, owner = a.take(ownerActionRe)
	if owner == "" {
		return "", stmt
	}
	return rest, a.head + a.target + " " + owner
}

const rowSecSetting = "ingrest.row_security"

type rowSecurity struct{ tables []uint32 }

func (l *rowSecurity) save(ctx context.Context, conn *pgx.Conn) error {
	text := "0"
	for _, id := range l.tables {
		text += "," + strconv.FormatUint(uint64(id), 10)
	}
	_, err := conn.Exec(ctx, "SELECT pg_catalog.set_config($1::pg_catalog.text, $2::pg_catalog.text, false)", pgx.QueryExecModeExec, rowSecSetting, text)
	return err
}

func (l *rowSecurity) load(ctx context.Context, conn *pgx.Conn) error {
	var text *string
	if err := conn.QueryRow(ctx, "SELECT pg_catalog.current_setting($1::pg_catalog.text, true)", pgx.QueryExecModeExec, rowSecSetting).Scan(&text); err != nil || text == nil {
		return err
	}
	if tables, ok := readTables(*text); ok {
		l.tables = tables
	}
	return nil
}

func readTables(text string) (tables []uint32, ok bool) {
	list, ok := strings.CutPrefix(text+",", "0,")
	if !ok {
		return nil, false
	}
	for one := range strings.SplitSeq(strings.TrimSuffix(list, ","), ",") {
		if one == "" {
			continue
		}
		id, err := strconv.ParseUint(one, 10, 32)
		if err != nil {
			return nil, false
		}
		tables = append(tables, uint32(id))
	}
	return tables, true
}

func (l *rowSecurity) defers(ctx context.Context, conn *pgx.Conn, stmt string, stdString bool) (left string, err error) {
	a, ok := readAlter(stmt, stdString)
	if !ok || conn.PgConn().TxStatus() == 'E' {
		return stmt, nil
	}
	rest, action := a.take(rowSecRe)
	if action == "" {
		return stmt, nil
	}
	var id *uint32
	if err := conn.QueryRow(ctx, "SELECT pg_catalog.to_regclass($1::pg_catalog.text)::pg_catalog.oid", pgx.QueryExecModeExec, a.table).Scan(&id); err != nil || id == nil {
		return stmt, err
	}
	if err := l.load(ctx, conn); err != nil {
		return stmt, err
	}
	l.tables = slices.DeleteFunc(l.tables, func(t uint32) bool { return t == *id })
	if rowSecRe.FindStringSubmatch(action)[1][0]|0x20 == 'e' {
		l.tables, stmt = append(l.tables, *id), rest
	}
	return stmt, l.save(ctx, conn)
}

func (l *rowSecurity) enable(ctx context.Context, conn *pgx.Conn) error {
	if err := l.load(ctx, conn); err != nil {
		return err
	}
	for _, id := range l.tables {
		var name *string
		err := conn.QueryRow(ctx, "SELECT pg_catalog.format('%I.%I', n.nspname, c.relname) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE c.oid = $1::pg_catalog.oid", pgx.QueryExecModeExec, id).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if err := conn.PgConn().Exec(ctx, "ALTER TABLE "+*name+" ENABLE ROW LEVEL SECURITY").Close(); err != nil {
			return err
		}
	}
	return nil
}

func refusedGrant(err error) (string, bool) {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return "", false
	}
	return pe.Message, slices.ContainsFunc(refusedClasses, func(class string) bool { return strings.HasPrefix(pe.Code, class) })
}

func runGrant(ctx context.Context, conn *pgx.Conn, stmt, owner string, out *scriptResult) error {
	pc := conn.PgConn()
	_ = takeRefusal(pc)
	failed := execScript(ctx, pc, stmt)
	if n := takeRefusal(pc); failed == nil && n != nil {
		failed = n
	}
	reason, refused := refusedGrant(failed)
	if failed != nil && (!refused || pc.TxStatus() == 'E') {
		return sqlErr(failed)
	}
	text := stmt
	if !unreadable(failed) {
		var err error
		if text, err = recoded(ctx, conn, stmt, serverEncoding(conn)); err != nil {
			return sqlErr(err)
		}
		if g, again := newGrant(text, owner); again {
			if err := g.pin(ctx, conn, stmt); err != nil {
				return sqlErr(err)
			}
			out.owners.grants = append(out.owners.grants, g)
		}
	}
	if failed != nil {
		out.skipped = append(out.skipped, skippedSQL{stmt: text, reason: reason})
	}
	return nil
}

func unreadable(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (pe.Code == "22021" || pe.Code == "22P05")
}

func (g *grantSQL) pin(ctx context.Context, conn *pgx.Conn, raw string) error {
	if defaultAclRe.MatchString(raw) {
		return nil
	}
	var path []byte
	if err := conn.QueryRow(ctx, scriptPath, pgx.QueryExecModeExec, serverEncoding(conn)).Scan(&path); err != nil {
		return err
	}
	g.path = string(path)
	source, m := allGrantRe.FindStringSubmatch(raw), allGrantRe.FindStringSubmatch(g.runs[0])
	if source == nil || m == nil {
		return nil
	}
	var schemas []string
	for _, n := range identRunRe.FindAllString(source[3], -1) {
		schemas = append(schemas, unquoteIdent(n))
	}
	kind := strings.ToUpper(m[2])
	rows, err := conn.Query(ctx, grantTargets, pgx.QueryExecModeExec, schemas, kind, serverEncoding(conn))
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	g.wide, g.runs = true, nil
	for _, n := range names {
		g.runs = append(g.runs, m[1]+kind+" "+string(n)+m[len(m)-1])
	}
	return nil
}

func runScript(ctx context.Context, conn *pgx.Conn, src io.Reader, owner string, ext extensionPlan) (scriptResult, error) {
	var out scriptResult
	var security rowSecurity
	s := newScript(src)
	pc := conn.PgConn()
	if err := security.save(ctx, conn); err != nil {
		return out, sqlErr(err)
	}
	for {
		stmt, err := s.next()
		if errors.Is(err, io.EOF) {
			if pc.TxStatus() != 'I' {
				return out, errors.New("the file ends inside a transaction: its last COMMIT is missing, so nothing of that transaction would be kept")
			}
			return out, sqlErr(security.enable(ctx, conn))
		}
		if err != nil {
			return out, err
		}
		if stmt, err = security.defers(ctx, conn, stmt, s.stdString); err != nil {
			return out, fmt.Errorf("before line %d: %w", s.line, sqlErr(err))
		}
		if m := createSchRe.FindStringSubmatch(stmt); m != nil && slices.Contains(ext.schemas, unquoteIdent(m[1])) {
			continue
		}
		if stmt = keepSchemas(stmt, ext.schemas); stmt == "" || dropExtRe.MatchString(stmt) {
			continue
		}
		rest, change := splitOwner(stmt, s.stdString)
		if o, ok := ownerChange(change); ok {
			if rest != "" {
				if err := execScript(ctx, pc, rest); err != nil {
					return out, fmt.Errorf("before line %d: %w", s.line, sqlErr(err))
				}
			}
			if o, err = o.recoded(ctx, conn); err != nil {
				return out, fmt.Errorf("before line %d: %w", s.line, sqlErr(err))
			}
			if o.role != owner {
				out.owners.changes = append(out.owners.changes, o)
			}
			continue
		}
		if repeatable(stmt) {
			if err := runGrant(ctx, conn, stmt, owner, &out); err != nil {
				return out, fmt.Errorf("before line %d: %w", s.line, err)
			}
			continue
		}
		if createExtRe.MatchString(stmt) || panelDoneRe.MatchString(stmt) {
			continue
		}
		if what := closedTarget(stmt, ext.closed); what != "" {
			if copyStdinRe.MatchString(stmt) {
				rows, err := s.rows()
				if err == nil {
					err = rows.drain()
				}
				if err != nil {
					return out, err
				}
			}
			if k := (skippedSQL{stmt: what, reason: closedReason}); !slices.Contains(out.skipped, k) {
				out.skipped = append(out.skipped, k)
			}
			continue
		}
		if copyStdinRe.MatchString(stmt) {
			rows, rerr := s.rows()
			if rerr != nil {
				return out, rerr
			}
			if _, err = pc.CopyFrom(ctx, rows, stmt); err == nil {
				err = rows.drain()
			}
		} else if resetAllRe.MatchString(stmt) && pc.TxStatus() != 'E' {
			if err = security.load(ctx, conn); err == nil {
				err = execScript(ctx, pc, stmt)
			}
			if err == nil {
				err = security.save(ctx, conn)
			}
		} else {
			err = execScript(ctx, pc, stmt)
		}
		if err == nil {
			continue
		}
		if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
			if pc.TxStatus() == 'E' {
				return out, fmt.Errorf("before line %d: %w", s.line, sqlErr(err))
			}
			if pe.Code == "42704" && timeoutRe.MatchString(stmt) {
				continue
			}
			if optional(stmt, pe) {
				out.skipped = append(out.skipped, skippedSQL{stmt: stmt, reason: pe.Message})
				continue
			}
			return out, fmt.Errorf("before line %d: %w", s.line, sqlErr(err))
		}
		return out, fmt.Errorf("before line %d: %w", s.line, err)
	}
}

var refusedRe = regexp.MustCompile(`permission denied|[Mm]ust be |does not exist`)

type restoreLog struct {
	found                []skippedSQL
	line                 []byte
	inStmt, bad, refused bool
}

func (l *restoreLog) Write(p []byte) (int, error) {
	n := len(p)
	for {
		at := bytes.IndexByte(p, '\n')
		if at < 0 {
			if len(l.line) < maxLogLine {
				l.line = append(l.line, p...)
			}
			return n, nil
		}
		l.read(strings.TrimRight(string(append(l.line, p[:at]...)), "\r"))
		l.line, p = l.line[:0], p[at+1:]
	}
}

func (l *restoreLog) read(text string) {
	switch {
	case strings.Contains(text, "Command was: "):
		if len(l.found) == 0 {
			l.bad = true
			return
		}
		_, l.found[len(l.found)-1].stmt, _ = strings.Cut(text, "Command was: ")
		l.inStmt = true
	case l.inStmt && text != "" && !strings.HasPrefix(text, "pg_restore:"):
		l.found[len(l.found)-1].stmt += "\n" + text
	case strings.Contains(strings.ToLower(text), "error:"):
		if !refusedRe.MatchString(text) {
			l.bad = true
			return
		}
		l.refused = true
		_, reason, _ := strings.Cut(text, "ERROR:")
		l.found = append(l.found, skippedSQL{reason: strings.TrimSpace(reason)})
		l.inStmt = false
	case text == "" || strings.HasPrefix(text, "pg_restore:"):
		l.inStmt = false
	}
}

func (l *restoreLog) skipped() ([]skippedSQL, bool) {
	if len(l.line) > 0 {
		l.read(string(l.line))
		l.line = nil
	}
	for _, k := range l.found {
		if !optionalRe.MatchString(k.stmt) && (!missingRole.MatchString(k.reason) || !needsRoleRe.MatchString(k.stmt)) {
			return nil, false
		}
	}
	return l.found, !l.bad && len(l.found) > 0
}
