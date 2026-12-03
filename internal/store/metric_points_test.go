package store

import (
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

func TestMetricPointsMoveToTimeKey(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	p, err := goose.NewProvider(goose.DialectSQLite3, st.DB, migrationsFS())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][]any{{"host.cpu", 60, 120, 1.5, 2}, {"host.cpu", 60, 60, 1, 1}, {"site:a.req", 300, 0, 3, 4}} {
		if _, err := st.DB.ExecContext(ctx, "INSERT INTO metric_points (series, res, ts, avg, max) VALUES (?, ?, ?, ?, ?)", r...); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	var sum float64
	if err := st.DB.QueryRowContext(ctx, "SELECT count(*), sum(avg) FROM metric_points").Scan(&n, &sum); err != nil || n != 3 || sum != 5.5 {
		t.Fatalf("rows %d sum %v: %v", n, sum, err)
	}
	rows, err := st.DB.QueryContext(ctx, "SELECT name FROM pragma_index_info((SELECT name FROM pragma_index_list('metric_points') WHERE origin = 'pk')) ORDER BY seqno")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var key []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		key = append(key, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(key) != 3 || key[0] != "res" || key[1] != "ts" || key[2] != "series" {
		t.Fatalf("primary key %v", key)
	}
	var extra int
	if err := st.DB.QueryRowContext(ctx, "SELECT count(*) FROM pragma_index_list('metric_points') WHERE origin = 'c'").Scan(&extra); err != nil || extra != 0 {
		t.Fatalf("extra indexes %d: %v", extra, err)
	}
}
