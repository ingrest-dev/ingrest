package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var tracked = []string{
	"shared_buffers", "effective_cache_size", "work_mem", "maintenance_work_mem", "max_connections", "wal_buffers", "min_wal_size", "max_wal_size",
	"checkpoint_completion_target", "random_page_cost", "effective_io_concurrency", "default_statistics_target", "wal_compression", "idle_in_transaction_session_timeout",
}

type recValue struct {
	bytes int64
	ms    int64
	raw   string
}

const (
	kb = int64(1) << 10
	mb = kb << 10
	gb = mb << 10
)

func recommend(ram int64, maxConn int, enumvals map[string][]string) map[string]recValue {
	out := map[string]recValue{
		"checkpoint_completion_target":        {raw: "0.9"},
		"random_page_cost":                    {raw: "1.1"},
		"effective_io_concurrency":            {raw: "200"},
		"default_statistics_target":           {raw: "100"},
		"idle_in_transaction_session_timeout": {ms: 10 * 60 * 1000},
		"min_wal_size":                        {bytes: gb},
		"max_wal_size":                        {bytes: 4 * gb},
	}
	if slices.Contains(enumvals["wal_compression"], "zstd") {
		out["wal_compression"] = recValue{raw: "zstd"}
	} else {
		out["wal_compression"] = recValue{raw: "on"}
	}
	if ram <= 0 {
		return out
	}
	if maxConn <= 0 {
		maxConn = 100
	}
	shared := ram / 4
	out["shared_buffers"] = recValue{bytes: roundMB(shared)}
	out["effective_cache_size"] = recValue{bytes: roundMB(ram * 3 / 4)}
	out["maintenance_work_mem"] = recValue{bytes: roundMB(min(ram/16, 2*gb))}
	out["work_mem"] = recValue{bytes: max(roundMB((ram-shared)/int64(maxConn*3)), 4*mb)}
	out["wal_buffers"] = recValue{bytes: max(min(roundMB(shared*3/100), 16*mb), 64*kb)}
	return out
}

func roundMB(v int64) int64 {
	if v < mb {
		return v / kb * kb
	}
	return v / mb * mb
}

func formatBytes(v int64) string {
	switch {
	case v >= gb && v%gb == 0:
		return fmt.Sprintf("%dGB", v/gb)
	case v >= mb && v%mb == 0:
		return fmt.Sprintf("%dMB", v/mb)
	default:
		return fmt.Sprintf("%dkB", v/kb)
	}
}

func formatMS(v int64) string {
	switch {
	case v%(60*60*1000) == 0:
		return fmt.Sprintf("%dh", v/(60*60*1000))
	case v%(60*1000) == 0:
		return fmt.Sprintf("%dmin", v/(60*1000))
	case v%1000 == 0:
		return fmt.Sprintf("%ds", v/1000)
	}
	return fmt.Sprintf("%dms", v)
}

func unitBytes(unit string) int64 {
	switch unit {
	case "B":
		return 1
	case "kB":
		return kb
	case "8kB":
		return 8 * kb
	case "16kB":
		return 16 * kb
	case "MB":
		return mb
	}
	return 0
}

func unitMS(unit string) int64 {
	switch unit {
	case "ms":
		return 1
	case "s":
		return 1000
	case "min":
		return 60 * 1000
	}
	return 0
}

func (v recValue) display() string {
	switch {
	case v.bytes > 0:
		return formatBytes(v.bytes)
	case v.ms > 0:
		return formatMS(v.ms)
	}
	return v.raw
}

func (v recValue) matches(setting, unit string) bool {
	if u := unitBytes(unit); u > 0 && v.bytes > 0 {
		n, err := strconv.ParseInt(setting, 10, 64)
		return err == nil && n*u == v.bytes
	}
	if u := unitMS(unit); u > 0 && v.ms > 0 {
		n, err := strconv.ParseInt(setting, 10, 64)
		return err == nil && n*u == v.ms
	}
	if a, err := strconv.ParseFloat(setting, 64); err == nil {
		if b, err := strconv.ParseFloat(v.raw, 64); err == nil {
			return a == b
		}
	}
	return setting == v.raw
}

type SettingsResult struct {
	Memory int64       `json:"memory" doc:"RAM used for recommendations in bytes; 0 for external servers"`
	Items  []PgSetting `json:"items"`
}

func (s *Service) Settings(ctx context.Context, id string) (*SettingsResult, error) {
	res := &SettingsResult{Items: []PgSetting{}}
	err := s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		if r.Kind == KindManaged && s.deps.HostMemory != nil {
			res.Memory = s.deps.HostMemory()
		}
		rows, err := conn.Query(ctx, "SELECT name, setting, coalesce(unit, ''), short_desc, context, pending_restart, coalesce(enumvals, '{}'), current_setting(name) FROM pg_settings WHERE name = ANY($1)", tracked)
		if err != nil {
			return err
		}
		type row struct {
			name, setting, unit, desc, context, current string
			pending                                     bool
			enum                                        []string
		}
		list, err := pgx.CollectRows(rows, func(rr pgx.CollectableRow) (row, error) {
			var x row
			return x, rr.Scan(&x.name, &x.setting, &x.unit, &x.desc, &x.context, &x.pending, &x.enum, &x.current)
		})
		if err != nil {
			return err
		}
		enums := map[string][]string{}
		maxConn := 100
		for _, x := range list {
			enums[x.name] = x.enum
			if x.name == "max_connections" {
				maxConn, _ = strconv.Atoi(x.setting)
			}
		}
		rec := recommend(res.Memory, maxConn, enums)
		for _, name := range tracked {
			i := slices.IndexFunc(list, func(x row) bool { return x.name == name })
			if i < 0 {
				continue
			}
			x := list[i]
			item := PgSetting{Name: x.name, Description: x.desc, Current: x.current, Unit: x.unit, Restart: x.context == "postmaster", Pending: x.pending}
			if v, ok := rec[name]; ok {
				item.Recommended = v.display()
				item.Differs = !v.matches(x.setting, x.unit)
			}
			res.Items = append(res.Items, item)
		}
		return nil
	})
	return res, err
}

type ApplyResult struct {
	Restart []string `json:"restart" doc:"Changed settings that take effect after a restart"`
}

func (s *Service) ApplySettings(ctx context.Context, id string, values map[string]string) (*ApplyResult, error) {
	res := &ApplyResult{Restart: []string{}}
	release, err := s.exclusive(id)
	if err != nil {
		return nil, err
	}
	defer release()
	defer s.confLock(id)()
	err = s.with(ctx, id, "", func(conn *pgx.Conn, r db.PgInstance) error {
		names := mapKeys(values)
		slices.Sort(names)
		var protected []PgConfOverride
		if r.Kind == KindManaged {
			_, auto, err := readConf(ctx, conn)
			if err != nil {
				return sqlErr(err)
			}
			if protected, err = confOverrides(ctx, conn, auto); err != nil {
				return sqlErr(err)
			}
		}
		for _, name := range names {
			if !settingRe.MatchString(name) {
				return invalid("values", "invalid setting name %s", name)
			}
			var context string
			err := conn.QueryRow(ctx, "SELECT context FROM pg_settings WHERE lower(name) = lower($1)", name).Scan(&context)
			if errors.Is(err, pgx.ErrNoRows) {
				return invalid("values", "unknown setting %s", name)
			}
			if err != nil {
				return sqlErr(err)
			}
			held := slices.ContainsFunc(protected, func(o PgConfOverride) bool { return o.Source != confAuto && strings.EqualFold(o.Name, name) })
			if context == "internal" || lockedSetting(name) || held {
				return invalid("values", "%s cannot be changed", name)
			}
		}
		if r.Kind == KindManaged {
			cli, err := s.client(ctx, r)
			if err != nil {
				return err
			}
			if err := snapshotConf(ctx, cli, conn, r); err != nil {
				return err
			}
		}
		previous, known := autoValues(ctx, conn)
		exec := func(ctx context.Context, q string) error {
			_, err := conn.Exec(ctx, q)
			return err
		}
		reload := func(ctx context.Context) error { return waitReload(ctx, conn) }
		if err := alterSettings(ctx, names, values, previous, known, exec, reload); err != nil {
			return err
		}
		lowered := make([]string, len(names))
		for i, name := range names {
			lowered[i] = strings.ToLower(name)
		}
		rows, err := conn.Query(ctx, "SELECT name FROM pg_settings WHERE pending_restart AND lower(name) = ANY($1) ORDER BY name", lowered)
		if err == nil {
			if pending, err := pgx.CollectRows(rows, pgx.RowTo[string]); err == nil {
				res.Restart = pending
			}
		}
		if r.Kind == KindManaged {
			if cli, err := s.client(ctx, r); err == nil {
				if err := snapshotConf(ctx, cli, conn, r); err != nil {
					slog.Warn("snapshot of a good PostgreSQL config", "instance", r.Name, "err", err)
				}
			}
		}
		return nil
	})
	return res, err
}

func autoValues(ctx context.Context, conn *pgx.Conn) (map[string]string, bool) {
	rows, err := conn.Query(ctx, "SELECT name, setting FROM pg_file_settings WHERE sourcefile LIKE '%/postgresql.auto.conf'")
	if err != nil {
		return nil, false
	}
	out := map[string]string{}
	var name, value string
	_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		out[strings.ToLower(name)] = value
		return nil
	})
	return out, err == nil
}

func alterSettings(ctx context.Context, names []string, values, previous map[string]string, known bool, exec func(context.Context, string) error, reload func(context.Context) error) error {
	bg := context.WithoutCancel(ctx)
	for i, name := range names {
		value := values[name]
		q := fmt.Sprintf("ALTER SYSTEM SET %s = %s", ident(name), literal(value))
		if strings.EqualFold(strings.TrimSpace(value), "default") {
			q = "ALTER SYSTEM RESET " + ident(name)
		}
		if err := exec(ctx, q); err != nil {
			if known {
				undoSettings(bg, names[:i], previous, exec)
			}
			return fmt.Errorf("%s: %w", name, sqlErr(err))
		}
	}
	err := reload(ctx)
	if err == nil {
		return nil
	}
	if known {
		undoSettings(bg, names, previous, exec)
		if rerr := reload(bg); rerr != nil {
			err = errors.Join(err, fmt.Errorf("reload after restoring the previous values: %w", rerr))
		}
	}
	return sqlErr(err)
}

func undoSettings(ctx context.Context, names []string, previous map[string]string, exec func(context.Context, string) error) {
	for _, name := range names {
		q := "ALTER SYSTEM RESET " + ident(name)
		if v, ok := previous[strings.ToLower(name)]; ok {
			q = fmt.Sprintf("ALTER SYSTEM SET %s = %s", ident(name), literal(v))
		}
		_ = exec(ctx, q)
	}
}

func mapKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}
