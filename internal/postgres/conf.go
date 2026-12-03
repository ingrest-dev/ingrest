package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxConfSize = 96 << 10
	confWait    = time.Minute
	reloadTries = 30
	confAuto    = "auto"
	confCommand = "command"
	confPitr    = "pitr"
	checkScript = `f=".ingrest-check.$$.conf"
cd "$PGDATA" || exit 1
trap 'rm -f "$f"' EXIT
(umask 077 && printf '%s' "$CONF" > "$f") || exit 1
postgres -D "$PGDATA" --config-file="$PGDATA/$f" -C max_connections`
	writeScript = `cd "$PGDATA" && (umask 077 && printf '%s' "$CONF" > .ingrest-new.conf) && mv .ingrest-new.conf postgresql.conf`
	goodSuffix  = ".ingrest-good"
	goodScript  = `cd "$PGDATA" && cp -p postgresql.conf postgresql.conf` + goodSuffix + ` && cp -p postgresql.auto.conf postgresql.auto.conf` + goodSuffix
)

var (
	ErrConfStale = errors.New("the configuration file changed; read it again")

	lockedSettings = []string{
		"config_file", "data_directory", "external_pid_file", "hba_file", "ident_file", "include", "include_dir", "include_if_exists",
		"port", "unix_socket_directories", "unix_socket_group", "unix_socket_permissions",
	}
	confLineRe = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_.]*)\s*=?\s*(.*)$`)
	confLogRe  = regexp.MustCompile(`(?:LOG|FATAL|ERROR):\s+(.*)$`)
	confFileRe = regexp.MustCompile(` in file "([^"]*)"(?: line (\d+))?`)
	confNameRe = regexp.MustCompile(`parameter "([^"]+)"`)
)

type PgConfOverride struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Source string `json:"source" enum:"auto,pitr,command" doc:"auto: postgresql.auto.conf, changing the setting in postgresql.conf moves it there; pitr: postgresql.auto.conf, owned by PITR; command: container arguments set by the panel"`
}

type PgConfig struct {
	Content   string           `json:"content" doc:"postgresql.conf"`
	Auto      string           `json:"auto_content" doc:"postgresql.auto.conf, read only: ALTER SYSTEM writes it and it wins over postgresql.conf"`
	Base      string           `json:"base" doc:"SHA-256 of content; send it back with an update"`
	Overrides []PgConfOverride `json:"overrides" doc:"Settings set by a stronger source than postgresql.conf"`
}

type PgConfError struct {
	Line    int    `json:"line,omitempty" doc:"Line in the submitted file, when known"`
	Message string `json:"message"`
}

type PgConfChange struct {
	Name       string `json:"name"`
	From       string `json:"from,omitempty"`
	To         string `json:"to"`
	Removed    bool   `json:"removed" doc:"The line was removed and the default applies"`
	Restart    bool   `json:"restart" doc:"Takes effect after a restart"`
	Overridden bool   `json:"overridden" doc:"A stronger source sets this setting, so the change has no effect"`
	Released   bool   `json:"released" doc:"The setting leaves postgresql.auto.conf, so postgresql.conf takes effect"`
}

type PgConfigInput struct {
	Content string `json:"content" minLength:"1" maxLength:"98304" doc:"Complete postgresql.conf"`
	Base    string `json:"base" doc:"base from GET /postgres/{id}/config; another value answers 409 stale"`
}

type PgConfigResult struct {
	Applied   bool             `json:"applied" doc:"The file was written and the configuration reloaded"`
	Base      string           `json:"base" doc:"SHA-256 of the file on the server after this call"`
	Changes   []PgConfChange   `json:"changes"`
	Restart   []string         `json:"restart" doc:"Changed settings that take effect after a restart"`
	Errors    []PgConfError    `json:"errors" doc:"Problems found by the check; only a dry run returns them, otherwise the call fails"`
	Overrides []PgConfOverride `json:"overrides"`
}

type confEntry struct {
	name, value string
	line        int
}

func parseConf(text string) []confEntry {
	out := []confEntry{}
	for i, line := range strings.Split(text, "\n") {
		m := confLineRe.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if m == nil {
			continue
		}
		out = append(out, confEntry{name: strings.ToLower(m[1]), value: confValue(m[2]), line: i + 1})
	}
	return out
}

func confValue(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "'") {
		if i := strings.IndexAny(s, " \t#"); i >= 0 {
			return s[:i]
		}
		return s
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case s[i] == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
			b.WriteByte('\'')
		case s[i] == '\'':
			return b.String()
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func confValues(entries []confEntry) map[string]string {
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.name] = e.value
	}
	return out
}

func confHash(text string) string { return textx.SHA256Hex([]byte(text)) }

func lockedSetting(name string) bool {
	return slices.Contains(lockedSettings, strings.ToLower(name))
}

func lockedErrors(entries, old []confEntry) []PgConfError {
	out := []PgConfError{}
	left := slices.DeleteFunc(slices.Clone(old), func(e confEntry) bool { return !lockedSetting(e.name) })
	for _, e := range entries {
		if !lockedSetting(e.name) {
			continue
		}
		at := slices.IndexFunc(left, func(x confEntry) bool { return x.name == e.name && x.value == e.value })
		if at < 0 {
			out = append(out, PgConfError{Line: e.line, Message: e.name + " is managed by the panel"})
			continue
		}
		left = slices.Delete(left, at, at+1)
	}
	for _, e := range left {
		out = append(out, PgConfError{Message: e.name + " is managed by the panel and cannot be removed"})
	}
	return out
}

func parseCheck(output string, entries []confEntry) []PgConfError {
	out := []PgConfError{}
	for _, line := range strings.Split(output, "\n") {
		m := confLogRe.FindStringSubmatch(line)
		if m == nil || strings.Contains(m[1], "contains errors") {
			continue
		}
		e := PgConfError{Message: m[1]}
		foreign := false
		if f := confFileRe.FindStringSubmatch(m[1]); f != nil {
			e.Message = confFileRe.ReplaceAllString(m[1], "")
			if foreign = !strings.Contains(f[1], ".ingrest-check."); foreign {
				e.Message = path.Base(f[1]) + ": " + e.Message
			} else {
				e.Line, _ = strconv.Atoi(f[2])
			}
		}
		if n := confNameRe.FindStringSubmatch(m[1]); n != nil && e.Line == 0 && !foreign {
			for _, x := range entries {
				if x.name == strings.ToLower(n[1]) {
					e.Line = x.line
				}
			}
		}
		out = append(out, e)
	}
	if len(out) == 0 && strings.TrimSpace(output) != "" {
		out = append(out, PgConfError{Message: strings.TrimSpace(output)})
	}
	return out
}

func confChanges(before, after map[string]string) []PgConfChange {
	out := []PgConfChange{}
	for name, to := range after {
		if from, ok := before[name]; !ok || from != to {
			out = append(out, PgConfChange{Name: name, From: from, To: to})
		}
	}
	for name, from := range before {
		if _, ok := after[name]; !ok {
			out = append(out, PgConfChange{Name: name, From: from, Removed: true})
		}
	}
	slices.SortFunc(out, func(a, b PgConfChange) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func readConf(ctx context.Context, conn *pgx.Conn) (string, string, error) {
	var content, auto string
	err := conn.QueryRow(ctx, `SELECT pg_read_file(current_setting('config_file')), pg_read_file(current_setting('data_directory') || '/postgresql.auto.conf')`).Scan(&content, &auto)
	return content, auto, err
}

func confOverrides(ctx context.Context, conn *pgx.Conn, auto string) ([]PgConfOverride, error) {
	rows, err := conn.Query(ctx, "SELECT name, setting FROM pg_settings WHERE source = 'command line' ORDER BY name")
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (PgConfOverride, error) {
		o := PgConfOverride{Source: confCommand}
		return o, r.Scan(&o.Name, &o.Value)
	})
	if err != nil {
		return nil, err
	}
	values := confValues(parseConf(auto))
	names := mapKeys(values)
	slices.Sort(names)
	for _, name := range names {
		if !slices.ContainsFunc(out, func(o PgConfOverride) bool { return o.Name == name }) {
			source := confAuto
			if pitrSetting(name) {
				source = confPitr
			}
			out = append(out, PgConfOverride{Name: name, Value: values[name], Source: source})
		}
	}
	return out, nil
}

func pitrSetting(name string) bool {
	return strings.HasPrefix(name, "archive_") || strings.HasPrefix(name, "recovery_") || name == "restore_command"
}

func resolveOverrides(changes []PgConfChange, overrides []PgConfOverride) []string {
	released := []string{}
	for i := range changes {
		c := &changes[i]
		at := slices.IndexFunc(overrides, func(o PgConfOverride) bool { return o.Name == c.Name })
		if at < 0 {
			continue
		}
		if overrides[at].Source == confAuto && !c.Removed {
			c.From, c.Released = overrides[at].Value, true
			released = append(released, c.Name)
			continue
		}
		c.Overridden = true
	}
	return released
}

func (s *Service) managedRow(ctx context.Context, id string) (db.PgInstance, error) {
	r, err := s.row(ctx, id)
	if err == nil && r.Kind != KindManaged {
		return r, ErrManaged
	}
	return r, err
}

func (s *Service) Config(ctx context.Context, id string) (*PgConfig, error) {
	if _, err := s.managedRow(ctx, id); err != nil {
		return nil, err
	}
	out := &PgConfig{}
	err := s.with(ctx, id, "", func(conn *pgx.Conn, _ db.PgInstance) error {
		var err error
		if out.Content, out.Auto, err = readConf(ctx, conn); err != nil {
			return sqlErr(err)
		}
		out.Base = confHash(out.Content)
		out.Overrides, err = confOverrides(ctx, conn, out.Auto)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func markRestarts(ctx context.Context, conn *pgx.Conn, res *PgConfigResult) error {
	names := make([]string, 0, len(res.Changes))
	for _, c := range res.Changes {
		names = append(names, c.Name)
	}
	rows, err := conn.Query(ctx, "SELECT name FROM pg_settings WHERE context = 'postmaster' AND name = ANY($1)", names)
	if err != nil {
		return err
	}
	restart, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for i := range res.Changes {
		c := &res.Changes[i]
		c.Restart = !c.Overridden && slices.Contains(restart, c.Name)
		if c.Restart {
			res.Restart = append(res.Restart, c.Name)
		}
	}
	return nil
}

func snapshotConf(ctx context.Context, cli *client.Client, conn *pgx.Conn, r db.PgInstance) error {
	var unsure bool
	err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_settings WHERE pending_restart) OR EXISTS (SELECT 1 FROM pg_file_settings WHERE error IS NOT NULL)").Scan(&unsure)
	if err != nil {
		return sqlErr(err)
	}
	if unsure {
		return nil
	}
	return refreshGood(ctx, cli, r)
}

func refreshGood(ctx context.Context, cli *client.Client, r db.PgInstance) error {
	if err := execPG(ctx, cli, r, goodScript); err != nil {
		return fmt.Errorf("keep the working configuration: %w", err)
	}
	return nil
}

func (s *Service) SetConfig(ctx context.Context, id string, in PgConfigInput, dryRun bool) (*PgConfigResult, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	content := strings.ReplaceAll(in.Content, "\r\n", "\n")
	if len(content) > maxConfSize || !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return nil, invalid("content", "postgresql.conf must be UTF-8 text up to %d KiB", maxConfSize>>10)
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return nil, err
	}
	if !dryRun {
		release, err := s.exclusive(id)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	ctx, cancel := context.WithTimeout(ctx, confWait)
	defer cancel()
	defer s.confLock(id)()
	res := &PgConfigResult{Changes: []PgConfChange{}, Restart: []string{}, Errors: []PgConfError{}}
	err = s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		cur, auto, err := readConf(ctx, conn)
		if err != nil {
			return sqlErr(err)
		}
		if confHash(cur) != in.Base {
			return ErrConfStale
		}
		res.Base = in.Base
		before, entries := parseConf(cur), parseConf(content)
		res.Errors = lockedErrors(entries, before)
		if len(res.Errors) == 0 {
			var out strings.Builder
			if err := execIn(ctx, cli, ContainerName(r.Name), []string{"sh", "-c", checkScript}, []string{"CONF=" + content}, &out); err != nil {
				if res.Errors = parseCheck(out.String(), entries); len(res.Errors) == 0 {
					return err
				}
			}
		}
		if res.Overrides, err = confOverrides(ctx, conn, auto); err != nil {
			return err
		}
		res.Changes = confChanges(confValues(before), confValues(entries))
		released := resolveOverrides(res.Changes, res.Overrides)
		if err := markRestarts(ctx, conn, res); err != nil {
			return err
		}
		if len(res.Errors) > 0 || dryRun || content == cur {
			return nil
		}
		if err := snapshotConf(ctx, cli, conn, r); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confWait)
		defer cancel()
		write := func(text string) error { return writeConf(ctx, cli, r, text) }
		exec := func(stmt string) error {
			_, err := conn.Exec(ctx, stmt)
			return sqlErr(err)
		}
		if err := replaceConf(content, cur, released, res.Overrides, write, exec, func() error { return sqlErr(waitReload(ctx, conn)) }); err != nil {
			return err
		}
		res.Applied, res.Base = true, confHash(content)
		res.Overrides, _ = confOverrides(ctx, conn, autoAfter(ctx, conn, auto))
		if err := snapshotConf(ctx, cli, conn, r); err != nil {
			slog.Warn("snapshot of a good PostgreSQL config", "instance", r.Name, "err", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(res.Errors) > 0 && !dryRun {
		return nil, invalid("content", "%s", confErrorText(res.Errors))
	}
	return res, nil
}

func replaceConf(content, old string, released []string, overrides []PgConfOverride, write func(string) error, exec func(string) error, reload func() error) error {
	if err := write(content); err != nil {
		return err
	}
	setBack := func(names []string) error {
		var errs []error
		for _, name := range names {
			at := slices.IndexFunc(overrides, func(o PgConfOverride) bool { return o.Name == name })
			if err := exec(fmt.Sprintf("ALTER SYSTEM SET %s = %s", ident(name), literal(overrides[at].Value))); err != nil {
				errs = append(errs, fmt.Errorf("set %s back: %w", name, err))
			}
		}
		return errors.Join(errs...)
	}
	for i, name := range released {
		if err := exec("ALTER SYSTEM RESET " + ident(name)); err != nil {
			return errors.Join(fmt.Errorf("%s: %w", name, err), setBack(released[:i]), write(old))
		}
	}
	if err := reload(); err != nil {
		return errors.Join(err, setBack(released), write(old))
	}
	return nil
}

func (s *Service) confLock(id string) func() {
	v, _ := s.confLocks.LoadOrStore(id, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func writeConf(ctx context.Context, cli *client.Client, r db.PgInstance, content string) error {
	if err := execPG(ctx, cli, r, writeScript, "CONF="+content); err != nil {
		return fmt.Errorf("write postgresql.conf: %w", err)
	}
	return nil
}

func autoAfter(ctx context.Context, conn *pgx.Conn, fallback string) string {
	if _, auto, err := readConf(ctx, conn); err == nil {
		return auto
	}
	return fallback
}

func waitReload(ctx context.Context, conn *pgx.Conn) error {
	var before, now time.Time
	if err := conn.QueryRow(ctx, "SELECT pg_conf_load_time()").Scan(&before); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT pg_reload_conf()"); err != nil {
		return err
	}
	return pollReload(before, 100*time.Millisecond, func() (time.Time, error) {
		err := conn.QueryRow(ctx, "SELECT pg_conf_load_time()").Scan(&now)
		return now, err
	})
}

func pollReload(before time.Time, every time.Duration, read func() (time.Time, error)) error {
	for range reloadTries {
		now, err := read()
		if err != nil {
			return err
		}
		if now.After(before) {
			return nil
		}
		time.Sleep(every)
	}
	return errors.New("the server did not reload its configuration in time")
}

func confErrorText(errs []PgConfError) string {
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		if e.Line > 0 {
			parts = append(parts, fmt.Sprintf("line %d: %s", e.Line, e.Message))
		} else {
			parts = append(parts, e.Message)
		}
	}
	return strings.Join(parts, "; ")
}

const (
	startWait     = 2 * time.Minute
	recoverWait   = 3 * time.Minute
	crashWindow   = 2 * time.Minute
	actionWait    = 4 * time.Minute
	actionRepair  = "repair"
	restoreStatus = 3
	sameStatus    = 4
	restoreScript = `cd "$DATA" || exit 1
for f in postgresql.conf postgresql.auto.conf; do [ -f "$f` + goodSuffix + `" ] || exit 3; done
cmp -s postgresql.conf postgresql.conf` + goodSuffix + ` && cmp -s postgresql.auto.conf postgresql.auto.conf` + goodSuffix + ` && exit 4
cp -p postgresql.conf` + goodSuffix + ` postgresql.conf && cp -p postgresql.auto.conf` + goodSuffix + ` postgresql.auto.conf`
)

type StartError struct{ Msg string }

func (e *StartError) Error() string { return e.Msg }

type ActionParams struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

func (s *Service) startGuarded(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	return s.bringUp(ctx, cli, r, log, func() error {
		_, err := cli.ContainerStart(ctx, ContainerName(r.Name), client.ContainerStartOptions{})
		return err
	})
}

func (s *Service) restart(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) (err error) {
	done := s.holdPooler(ctx, log, r)
	defer func() { done(err == nil) }()
	timeout := stopTimeout
	return s.bringUp(ctx, cli, r, log, func() error {
		_, err := cli.ContainerRestart(ctx, ContainerName(r.Name), client.ContainerRestartOptions{Timeout: &timeout})
		return err
	})
}

func (s *Service) bringUp(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger, begin func() error) error {
	if err := s.startable(ctx, r.ID); err != nil {
		return err
	}
	if err := begin(); err != nil {
		return err
	}
	if err := s.stopIfFenced(ctx, cli, r); err != nil {
		return err
	}
	since := time.Now().Add(-time.Second)
	log.Logf("Waiting for PostgreSQL to accept connections")
	failed, err := s.waitStarted(ctx, cli, r)
	if err != nil {
		return err
	}
	if failed {
		if err := s.stopIfFenced(ctx, cli, r); err != nil {
			return err
		}
		return s.recoverStart(context.WithoutCancel(ctx), cli, r, log, since)
	}
	if err := refreshGood(ctx, cli, r); err != nil {
		log.Logf("Could not keep the working configuration: %v", err)
	}
	return nil
}

func (s *Service) recoverStart(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger, since time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, recoverWait)
	defer cancel()
	name := ContainerName(r.Name)
	stop := 5
	if _, err := cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &stop}); err != nil {
		return &StartError{Msg: "the server did not start and could not be stopped: " + err.Error()}
	}
	reason := startReason(s.containerLogsSince(ctx, cli, name, since))
	log.Logf("PostgreSQL did not start: %s", reason)
	status, err := s.restoreGood(ctx, cli, r)
	if ferr := s.stopIfFenced(ctx, cli, r); ferr != nil {
		return ferr
	}
	if err != nil {
		_, _ = cli.ContainerStart(ctx, name, client.ContainerStartOptions{})
		return errors.Join(s.stopIfFenced(ctx, cli, r), &StartError{Msg: fmt.Sprintf("the server did not start: %s; restoring the configuration failed: %v", reason, err)})
	}
	if _, err := cli.ContainerStart(ctx, name, client.ContainerStartOptions{}); err != nil {
		return &StartError{Msg: fmt.Sprintf("the server did not start: %s; starting it again failed: %v", reason, err)}
	}
	if err := s.stopIfFenced(ctx, cli, r); err != nil {
		return err
	}
	if status != 0 {
		return &StartError{Msg: "the server did not start: " + reason}
	}
	log.Logf("Restored the configuration the server last ran with")
	if err := s.waitReady(ctx, r, log); err != nil {
		return &StartError{Msg: fmt.Sprintf("the server did not start: %s; it still fails with the previous configuration: %v", reason, err)}
	}
	return &StartError{Msg: "the server did not start and the previous configuration was restored: " + reason}
}

func serverUp(err error) bool {
	var pe *pgconn.PgError
	return authFailed(err) || errors.As(err, &pe) && pe.Code == "53300"
}

func (s *Service) waitStarted(ctx context.Context, cli *client.Client, r db.PgInstance) (bool, error) {
	name := ContainerName(r.Name)
	wait, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	first := -1
	for {
		res, err := cli.ContainerInspect(wait, name, client.ContainerInspectOptions{})
		if err != nil && wait.Err() == nil {
			return false, err
		}
		if err == nil {
			st := res.Container.State
			if st != nil && (!st.Running || st.Restarting) {
				return true, nil
			}
			if first < 0 {
				first = res.Container.RestartCount
			} else if res.Container.RestartCount > first {
				return true, nil
			}
		}
		conn, err := s.connect(wait, r, "")
		if err == nil {
			_, err = conn.Exec(wait, "SELECT 1")
			closeConn(conn)
		}
		if err == nil || serverUp(err) {
			return false, nil
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, &StartError{Msg: fmt.Sprintf("the server is still starting after %s; it may be replaying WAL, see the container logs", startWait)}
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) crashing(ctx context.Context, r db.PgInstance) bool {
	st, err := s.containerState(ctx, r)
	if err != nil {
		return false
	}
	return crashed(st, s.now(), func() error {
		conn, err := s.connect(ctx, r, "")
		if err == nil {
			closeConn(conn)
		}
		return err
	})
}

func crashed(st *engine.ContainerState, now time.Time, alive func() error) bool {
	if st == nil {
		return false
	}
	if st.Status == "restarting" || !st.Running && st.ExitCode != 0 && st.Restarts >= 2 {
		return true
	}
	if !st.Running || st.Restarts < 2 || st.Started.IsZero() || now.Sub(st.Started) > crashWindow {
		return false
	}
	err := alive()
	if err == nil {
		return false
	}
	var pe *pgconn.PgError
	starting := errors.As(err, &pe) && pe.Code == "57P03"
	return !starting && !serverUp(err)
}

func (s *Service) recreateMissing(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) (bool, error) {
	st, err := s.containerState(ctx, r)
	if err != nil || st != nil {
		return false, err
	}
	log.Logf("The container of %s is missing, creating it on the existing data", r.Name)
	if err := s.requireData(ctx, cli, r); err != nil {
		return true, err
	}
	return true, s.createContainer(ctx, cli, r, log)
}

func (s *Service) repair(ctx context.Context, cli *client.Client, r db.PgInstance, log Logger) error {
	if done, err := s.recreateMissing(ctx, cli, r, log); done || err != nil {
		return err
	}
	if !s.crashing(ctx, r) {
		return nil
	}
	return s.recoverStart(ctx, cli, r, log, time.Now().Add(-5*time.Minute))
}

func (s *Service) RunAction(ctx context.Context, log Logger, p ActionParams) error {
	r, err := s.managedRow(ctx, p.ID)
	if err != nil {
		return err
	}
	if r, err = s.settle(ctx, log, r); err != nil {
		return err
	}
	if sb, err := s.standbyRow(ctx, r.ID); err != nil {
		return err
	} else if sb != nil && sb.State != standbyStreaming && sb.State != standbyPromoted && p.Action != "stop" {
		return fmt.Errorf("%w: the data copy from the primary did not finish; add the replica again", ErrStandby)
	}
	if p.Action != "stop" {
		if err := s.startable(ctx, r.ID); err != nil {
			return err
		}
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return err
	}
	name := ContainerName(r.Name)
	if p.Action != actionRepair {
		s.markStopped(ctx, r.ID, p.Action == "stop")
	}
	switch p.Action {
	case "start":
		log.Logf("Starting %s", name)
		var done bool
		if done, err = s.recreateMissing(ctx, cli, r, log); !done && err == nil {
			err = s.startGuarded(ctx, cli, r, log)
		}
	case "restart":
		log.Logf("Restarting %s", name)
		err = s.restart(ctx, cli, r, log)
	case "stop":
		timeout := stopTimeout
		log.Logf("Stopping %s", name)
		_, err = cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &timeout})
	case actionRepair:
		err = s.repair(ctx, cli, r, log)
	default:
		return invalid("action", "unknown action")
	}
	if cerrdefs.IsNotFound(err) {
		return &StartError{Msg: fmt.Sprintf("container %s is missing", name)}
	}
	return err
}

func (s *Service) waitJob(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, actionWait)
	defer cancel()
	for {
		j, err := s.runner.Get(ctx, id)
		if err != nil {
			return err
		}
		if j.Done() {
			if j.Status == jobs.StatusSucceeded {
				return nil
			}
			return &StartError{Msg: j.Error}
		}
		select {
		case <-ctx.Done():
			return &StartError{Msg: "the job is still running: " + id}
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *Service) restoreGood(ctx context.Context, cli *client.Client, r db.PgInstance) (int64, error) {
	data := path.Join(dataTarget(int(r.Major)), pgdataRel(int(r.Major)))
	cfg := &container.Config{
		Image:      r.Image,
		User:       "postgres",
		Entrypoint: []string{"sh", "-c", restoreScript},
		Env:        []string{"DATA=" + data},
		Labels:     map[string]string{labelSystem: "true", labelComp: "postgres-tool", labelPG: r.ID},
	}
	hc := &container.HostConfig{NetworkMode: "none", Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: ContainerName(r.Name), Target: dataTarget(int(r.Major))}}}
	res, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Config: cfg, HostConfig: hc})
	if err != nil {
		return 0, err
	}
	defer func() {
		engine.ForceRemove(ctx, cli, res.ID, true)
	}()
	if _, err := cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		return 0, err
	}
	code, err := waitExit(ctx, cli, res.ID)
	if err != nil {
		return 0, err
	}
	if code != 0 && code != restoreStatus && code != sameStatus {
		return 0, fmt.Errorf("helper exited with status %d", code)
	}
	return code, nil
}

func startReason(logs string) string {
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "administrator command") {
			continue
		}
		for _, level := range []string{"PANIC:", "FATAL:"} {
			if _, msg, ok := strings.Cut(lines[i], level); ok {
				return strings.TrimSpace(msg)
			}
		}
	}
	if len(lines) == 1 && lines[0] == "" {
		return "the container exited"
	}
	return lines[len(lines)-1]
}
