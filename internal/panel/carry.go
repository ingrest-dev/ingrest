package panel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/hostaddr"
	"github.com/ingrest-dev/ingrest/internal/store"
)

var (
	liveTables    = []string{"admin", "recovery_codes", "agent_controllers"}
	revokeTables  = []string{"sessions", "api_tokens", "oauth_grants", "oauth_refresh_tokens", "trusted_devices", "webauthn_credentials", "agent_join_codes", "mcp_windows"}
	liveSettings  = []string{accessKey, publicKey, "apps.github_app", "ai", "logs.storage", "geoip.settings", hostaddr.SettingKey}
	missingTables = []string{"nodes", "app_keys", "pg_pitr", "oauth_refresh_tokens"}
	liveRows      = []string{"pg_pitr"}
	keySettings   = []string{"backups.safety_password"}
	listSettings  = []string{"postgres.pitr_tombstones"}
	softParents   = map[string]map[string]string{
		"pg_pitr": {"storage_id": "backup_storages", "applied_storage": "backup_storages"},
	}
	liveColumns = map[string][]string{
		"acme_accounts":     {"private_key", "registration"},
		"alert_channels":    {"config", "secret"},
		"app_keys":          {"public_key", "private_key"},
		"apps":              {"token", "key_id", "host_key", "webhook_secret", "preview_password"},
		"backup_sets":       {"password"},
		"backup_storages":   {"config", "secret", "state"},
		"container_specs":   {"secrets"},
		"dns_credentials":   {"secrets"},
		"library_installs":  {"params"},
		"pg_instances":      {"password"},
		"pg_secrets":        {"password", "rotated_at"},
		"pg_poolers":        {"password"},
		"pg_repl_endpoints": {"ca_cert", "ca_key", "server_cert", "server_key"},
		"pg_standbys":       {"ca_cert", "client_cert", "client_key"},
		"pg_replicas":       {"cert_fp"},
		"registries":        {"username", "password"},
		"nodes":             {"fingerprint", "address"},
	}
	floorSettings = map[string]func(snap, live map[string]any){
		updateStateKey:     mergeTimeMap("floors"),
		"components.state": mergeComponents,
		"edge.image":       mergeEdgeImage,
		"firewall.lists":   mergeListStates,
	}
)

func openWithLive(ctx context.Context, staged, live string) (*sql.DB, error) {
	conn, err := sql.Open("sqlite3", "file:"+staged+"?_pragma=foreign_keys(on)&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	if _, err := conn.ExecContext(ctx, "PRAGMA journal_mode=delete"); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS live", live); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return conn, nil
}

func CarryRevoked(ctx context.Context, staged, live string) (err error) {
	conn, err := openWithLive(ctx, staged, live)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := each(ctx, tx, "", revokeTables, keepLive); err != nil {
		return err
	}
	if err := each(ctx, tx, "setting ", slices.Sorted(maps.Keys(floorSettings)), mergeFloor); err != nil {
		return err
	}
	return tx.Commit()
}

func mergeFloor(ctx context.Context, tx *sql.Tx, k string) error {
	return mergeSetting(ctx, tx, k, floorSettings[k])
}

func carryOver(ctx context.Context, staged, live string) (note string, err error) {
	conn, err := openWithLive(ctx, staged, live)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	defer func() {
		if err == nil || note != "" {
			return
		}
		_ = tx.Rollback()
		if read, rerr := conn.BeginTx(ctx, nil); rerr == nil {
			note = diverged(ctx, read)
			_ = read.Rollback()
		}
	}()
	if err := carry(ctx, tx); err != nil {
		return "", err
	}
	note = diverged(ctx, tx)
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return note, nil
}

func carry(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "SELECT count(*) FROM live.sqlite_master"); err != nil {
		return fmt.Errorf("live database: %w", err)
	}
	columns := func(ctx context.Context, tx *sql.Tx, t string) error {
		return refreshColumns(ctx, tx, t, liveColumns[t])
	}
	for _, step := range []func() error{
		func() error { return each(ctx, tx, "", liveTables, copyLive) },
		func() error { return each(ctx, tx, "", revokeTables, keepLive) },
		func() error { return each(ctx, tx, "setting ", liveSettings, copySetting) },
		func() error { return each(ctx, tx, "setting ", keySettings, liveWhenSet) },
		func() error { return each(ctx, tx, "setting ", listSettings, mergeList) },
		func() error {
			return each(ctx, tx, "", []string{"nodes"}, func(ctx context.Context, tx *sql.Tx, _ string) error { return releaseFingerprints(ctx, tx) })
		},
		func() error { return each(ctx, tx, "", missingTables, addMissing) },
		func() error { return each(ctx, tx, "", liveRows, refreshRows) },
		func() error { return each(ctx, tx, "", slices.Sorted(maps.Keys(liveColumns)), columns) },
		func() error { return each(ctx, tx, "setting ", slices.Sorted(maps.Keys(floorSettings)), mergeFloor) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func each(ctx context.Context, tx *sql.Tx, label string, names []string, step func(context.Context, *sql.Tx, string) error) error {
	for _, n := range names {
		if err := step(ctx, tx, n); err != nil {
			return fmt.Errorf("%s%s: %w", label, n, err)
		}
	}
	return nil
}

type tableShape struct {
	cols []string
	pk   []string
}

func shapeOf(ctx context.Context, tx *sql.Tx, schema, table string) (tableShape, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name, pk FROM pragma_table_info(?, ?)", table, schema)
	if err != nil {
		return tableShape{}, err
	}
	defer func() { _ = rows.Close() }()
	var sh tableShape
	keys := map[int]string{}
	for rows.Next() {
		var name string
		var pk int
		if err := rows.Scan(&name, &pk); err != nil {
			return tableShape{}, err
		}
		sh.cols = append(sh.cols, name)
		if pk > 0 {
			keys[pk] = name
		}
	}
	for i := 1; i <= len(keys); i++ {
		sh.pk = append(sh.pk, keys[i])
	}
	return sh, rows.Err()
}

func shared(ctx context.Context, tx *sql.Tx, table string) (tableShape, bool, error) {
	snap, err := shapeOf(ctx, tx, "main", table)
	if err != nil {
		return tableShape{}, false, err
	}
	live, err := shapeOf(ctx, tx, "live", table)
	if err != nil {
		return tableShape{}, false, err
	}
	if len(snap.cols) == 0 || len(live.cols) == 0 || len(snap.pk) == 0 || slices.Contains(snap.pk, "") || !slices.Equal(snap.pk, live.pk) {
		return tableShape{}, false, nil
	}
	cols := slices.DeleteFunc(slices.Clone(snap.cols), func(c string) bool { return !slices.Contains(live.cols, c) })
	return tableShape{cols: cols, pk: snap.pk}, true, nil
}

func quoted(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = `"` + c + `"`
	}
	return strings.Join(out, ", ")
}

func matchPK(pk []string, a, b string) string {
	out := make([]string, len(pk))
	for i, c := range pk {
		out[i] = fmt.Sprintf(`%s."%s" = %s."%s"`, a, c, b, c)
	}
	return strings.Join(out, " AND ")
}

func refresh(ctx context.Context, tx *sql.Tx, table string, sh tableShape) error {
	set := make([]string, 0, len(sh.cols))
	for _, c := range sh.cols {
		if !slices.Contains(sh.pk, c) {
			set = append(set, fmt.Sprintf(`"%s" = l."%s"`, c, c))
		}
	}
	if len(set) == 0 {
		return nil
	}
	known, err := parentsKnown(ctx, tx, table, sh.cols)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`UPDATE main."%s" AS m SET %s FROM live."%s" AS l WHERE %s%s`,
		table, strings.Join(set, ", "), table, matchPK(sh.pk, "m", "l"), known))
	return err
}

func parentsKnown(ctx context.Context, tx *sql.Tx, table string, cols []string) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT "from", "table", coalesce("to", '') FROM pragma_foreign_key_list(?, 'main')`, table)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var out strings.Builder
	for rows.Next() {
		var from, parent, to string
		if err := rows.Scan(&from, &parent, &to); err != nil {
			return "", err
		}
		if to == "" || !slices.Contains(cols, from) {
			continue
		}
		fmt.Fprintf(&out, ` AND (l."%s" IS NULL OR EXISTS (SELECT 1 FROM main."%s" AS p WHERE p."%s" = l."%s"))`, from, parent, to, from)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	soft := softParents[table]
	for _, from := range slices.Sorted(maps.Keys(soft)) {
		if slices.Contains(cols, from) {
			fmt.Fprintf(&out, ` AND (l."%s" = '' OR EXISTS (SELECT 1 FROM main."%s" AS p WHERE p.id = l."%s"))`, from, soft[from], from)
		}
	}
	return out.String(), nil
}

func refreshRows(ctx context.Context, tx *sql.Tx, table string) error {
	sh, ok, err := shared(ctx, tx, table)
	if err != nil || !ok {
		return err
	}
	return refresh(ctx, tx, table, sh)
}

func refreshColumns(ctx context.Context, tx *sql.Tx, table string, cols []string) error {
	sh, ok, err := shared(ctx, tx, table)
	if err != nil || !ok {
		return err
	}
	sh.cols = slices.DeleteFunc(sh.cols, func(c string) bool { return !slices.Contains(cols, c) && !slices.Contains(sh.pk, c) })
	return refresh(ctx, tx, table, sh)
}

func releaseFingerprints(ctx context.Context, tx *sql.Tx) error {
	sh, ok, err := shared(ctx, tx, "nodes")
	if err != nil || !ok || !slices.Contains(sh.cols, "fingerprint") {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE main.nodes AS m SET fingerprint = '' WHERE m.fingerprint != ''
		AND EXISTS (SELECT 1 FROM live.nodes AS l WHERE l.fingerprint = m.fingerprint AND l.id != m.id
			AND (EXISTS (SELECT 1 FROM main.nodes AS k WHERE k.id = l.id)
				OR NOT EXISTS (SELECT 1 FROM main.nodes AS n WHERE n.name = l.name AND n.id != l.id)))`)
	return err
}

func addMissing(ctx context.Context, tx *sql.Tx, table string) error {
	sh, ok, err := shared(ctx, tx, table)
	if err != nil || !ok {
		return err
	}
	known, err := parentsKnown(ctx, tx, table, sh.cols)
	if err != nil {
		return err
	}
	cols := quoted(sh.cols)
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT OR IGNORE INTO main."%s" (%s) SELECT %s FROM live."%s" AS l WHERE NOT EXISTS (SELECT 1 FROM main."%s" AS m WHERE %s)%s`,
		table, cols, cols, table, table, matchPK(sh.pk, "m", "l"), known))
	return err
}

func copyLive(ctx context.Context, tx *sql.Tx, table string) error {
	sh, ok, err := shared(ctx, tx, table)
	if err != nil || !ok {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM main."%s"`, table)); err != nil {
		return err
	}
	cols := quoted(sh.cols)
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO main."%s" (%s) SELECT %s FROM live."%s"`, table, cols, cols, table))
	return err
}

func keepLive(ctx context.Context, tx *sql.Tx, table string) error {
	sh, ok, err := shared(ctx, tx, table)
	if err != nil || !ok {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM main."%s" AS m WHERE NOT EXISTS (SELECT 1 FROM live."%s" AS l WHERE %s)`,
		table, table, matchPK(sh.pk, "m", "l"))); err != nil {
		return err
	}
	return refresh(ctx, tx, table, sh)
}

func copySetting(ctx context.Context, tx *sql.Tx, key string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM main.settings WHERE key = ?", key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO main.settings (key, value, updated_at) SELECT key, value, updated_at FROM live.settings WHERE key = ?", key); err != nil {
		return err
	}
	if key != accessKey && key != publicKey {
		return nil
	}
	doc, err := settingDoc(ctx, tx, "main", key)
	if err != nil || doc == nil {
		return err
	}
	cert, _ := doc["certificate"].(string)
	if cert == "" {
		return nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM main.certificates WHERE id = ?", cert).Scan(&n); err != nil || n > 0 {
		return err
	}
	delete(doc, "certificate")
	return writeDoc(ctx, tx, key, doc)
}

func liveWhenSet(ctx context.Context, tx *sql.Tx, key string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO main.settings (key, value, updated_at) SELECT key, value, updated_at FROM live.settings WHERE key = ?
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key)
	return err
}

func mergeList(ctx context.Context, tx *sql.Tx, key string) error {
	var out []json.RawMessage
	seen := map[string]bool{}
	for _, schema := range []string{"main", "live"} {
		var raw string
		err := tx.QueryRowContext(ctx, "SELECT value FROM "+schema+".settings WHERE key = ?", key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var items []json.RawMessage
		if json.Unmarshal([]byte(raw), &items) != nil {
			continue
		}
		for _, it := range items {
			dec := json.NewDecoder(bytes.NewReader(it))
			dec.UseNumber()
			var v any
			if err := dec.Decode(&v); err != nil {
				return err
			}
			canon, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if !seen[string(canon)] {
				seen[string(canon)] = true
				out = append(out, canon)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO main.settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, string(raw), store.Now())
	return err
}

func writeDoc(ctx context.Context, tx *sql.Tx, key string, doc map[string]any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE main.settings SET value = ? WHERE key = ?", strings.TrimSpace(buf.String()), key)
	return err
}

func settingDoc(ctx context.Context, tx *sql.Tx, schema, key string) (map[string]any, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT value FROM "+schema+".settings WHERE key = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func mergeSetting(ctx context.Context, tx *sql.Tx, key string, merge func(snap, live map[string]any)) error {
	live, err := settingDoc(ctx, tx, "live", key)
	if err != nil || live == nil {
		return err
	}
	snap, err := settingDoc(ctx, tx, "main", key)
	if err != nil {
		return err
	}
	if snap == nil {
		_, err := tx.ExecContext(ctx, "INSERT INTO main.settings (key, value, updated_at) SELECT key, value, updated_at FROM live.settings WHERE key = ?", key)
		return err
	}
	merge(snap, live)
	return writeDoc(ctx, tx, key, snap)
}

func timeOf(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func intOf(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func laterTime(snap, live map[string]any, key string) {
	l, ok := timeOf(live[key])
	if !ok {
		return
	}
	if s, ok := timeOf(snap[key]); !ok || l.After(s) {
		snap[key] = live[key]
	}
}

func higherInt(snap, live map[string]any, key string) {
	l, ok := intOf(live[key])
	if !ok {
		return
	}
	if s, ok := intOf(snap[key]); !ok || l > s {
		snap[key] = live[key]
	}
}

func mergeTimeMap(key string) func(snap, live map[string]any) {
	return func(snap, live map[string]any) {
		l, ok := live[key].(map[string]any)
		if !ok {
			return
		}
		s, ok := snap[key].(map[string]any)
		if !ok {
			s = map[string]any{}
			snap[key] = s
		}
		for k := range l {
			laterTime(s, l, k)
		}
	}
}

func mergeComponents(snap, live map[string]any) {
	if snap["channel"] == live["channel"] {
		higherInt(snap, live, "serial")
	}
	l, ok := live["bad"].(map[string]any)
	if !ok {
		return
	}
	s, ok := snap["bad"].(map[string]any)
	if !ok {
		s = map[string]any{}
		snap["bad"] = s
	}
	for name, refs := range l {
		s[name] = union(s[name], refs)
	}
}

func mergeEdgeImage(snap, live map[string]any) {
	laterTime(snap, live, "newest")
	if bad := union(snap["bad"], live["bad"]); len(bad) > 0 {
		snap["bad"] = bad
	}
}

func mergeListStates(snap, live map[string]any) {
	for name, v := range live {
		l, ok := v.(map[string]any)
		if !ok {
			continue
		}
		s, ok := snap[name].(map[string]any)
		if !ok {
			if _, signed := l["signed"]; signed {
				snap[name] = map[string]any{"signed": l["signed"]}
			}
			continue
		}
		higherInt(s, l, "signed")
	}
}

var objectTables = []struct{ table, label string }{
	{"nodes", "node"},
	{"pg_instances", "PostgreSQL instance"},
	{"stacks", "stack"},
	{"apps", "app"},
	{"sites", "site"},
	{"container_specs", "container"},
	{"library_installs", "library app"},
	{"processes", "process"},
	{"cron_jobs", "cron job"},
	{"backup_sets", "backup set"},
	{"backup_storages", "storage"},
	{"certificates", "certificate"},
}

const maxDiverged = 20

func diverged(ctx context.Context, tx *sql.Tx) string {
	var added, back []string
	for _, o := range objectTables {
		sh, ok, err := shared(ctx, tx, o.table)
		if err != nil || !ok || !slices.Equal(sh.pk, []string{"id"}) || !slices.Contains(sh.cols, "name") {
			continue
		}
		for _, side := range []struct {
			from, to string
			out      *[]string
		}{{"live", "main", &added}, {"main", "live", &back}} {
			names, err := namesOnlyIn(ctx, tx, o.table, side.from, side.to)
			if err != nil {
				continue
			}
			for _, n := range names {
				*side.out = append(*side.out, o.label+" "+n)
			}
		}
	}
	var parts []string
	if len(added) > 0 {
		parts = append(parts, "created after the update and missing from the restored database, while what they run keeps running: "+listed(added))
	}
	if len(back) > 0 {
		parts = append(parts, "removed after the update and listed again: "+listed(back))
	}
	return strings.Join(parts, "; ")
}

func namesOnlyIn(ctx context.Context, tx *sql.Tx, table, from, to string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT f.name FROM %s."%s" AS f WHERE NOT EXISTS (SELECT 1 FROM %s."%s" AS t WHERE t.id = f.id) ORDER BY f.name`,
		from, table, to, table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func listed(names []string) string {
	if len(names) <= maxDiverged {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxDiverged], ", "), len(names)-maxDiverged)
}

func union(a, b any) []any {
	out, _ := a.([]any)
	out = slices.Clone(out)
	more, _ := b.([]any)
	for _, v := range more {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
