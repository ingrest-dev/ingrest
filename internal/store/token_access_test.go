package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestTokenAccessKeepsLiveRefreshTokens(t *testing.T) {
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
	if _, err := p.UpTo(ctx, 8); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES ('c1', 'Codex', '[]', ?)", []any{at}},
		{"INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, token_id, created_at, refreshed_at, expires_at, prev_refresh_hash) VALUES ('g1', 'c1', 'admin', '[\"*\"]', 'cur1', 't1', ?, ?, ?, 'old1')", []any{at, at, at.Add(720 * time.Hour)}},
		{"INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, token_id, created_at, refreshed_at, expires_at) VALUES ('g2', 'c1', 'admin', '[\"*\"]', 'cur2', '', ?, ?, ?)", []any{at, at, at.Add(720 * time.Hour)}},
		{"INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at, grant_id) VALUES ('t1', 'oauth-codex', 'igt_x', x'01', '[\"*\"]', '[]', ?, 'g1')", []any{at}},
		{"INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at) VALUES ('t2', 'ci', 'igt_y', x'02', '[\"*\"]', '[\"10.0.0.0/8\"]', ?)", []any{at}},
	} {
		if _, err := st.DB.ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	type row struct {
		hash, grant string
		used        bool
	}
	want := map[string]row{"cur1": {"cur1", "g1", false}, "old1": {"old1", "g1", true}, "cur2": {"cur2", "g2", false}}
	rows, err := st.DB.QueryContext(ctx, "SELECT hash, grant_id, used_at IS NOT NULL FROM oauth_refresh_tokens")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.hash, &r.grant, &r.used); err != nil {
			t.Fatal(err)
		}
		got[r.hash] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("refresh tokens %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("refresh token %s: got %+v, want %+v", k, got[k], v)
		}
	}
	var cidrs, blocked, sources string
	if err := st.DB.QueryRowContext(ctx, "SELECT allowed_cidrs, blocked_sources FROM api_tokens WHERE id = 't2'").Scan(&cidrs, &blocked); err != nil || cidrs != `["10.0.0.0/8"]` || blocked != "[]" {
		t.Fatalf("token sources %q %q: %v", cidrs, blocked, err)
	}
	if err := st.DB.QueryRowContext(ctx, "SELECT sources FROM oauth_grants WHERE id = 'g1'").Scan(&sources); err != nil || sources != "[]" {
		t.Fatalf("grant sources %q: %v", sources, err)
	}
	if _, err := st.DB.ExecContext(ctx, "DELETE FROM oauth_grants WHERE id = 'g1'"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := st.DB.QueryRowContext(ctx, "SELECT count(*) FROM oauth_refresh_tokens WHERE grant_id = 'g1'").Scan(&left); err != nil || left != 0 {
		t.Fatalf("refresh tokens of a deleted grant: %d %v", left, err)
	}
}
