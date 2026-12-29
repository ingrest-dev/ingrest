package backups

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func accessDB(t *testing.T, path, installed string, tokens, grants, passkeys []string, floor string) {
	t.Helper()
	st := storetest.OpenAt(t, path)
	defer st.Close()
	now := store.Now()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.DB.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec("UPDATE nodes SET created_at = ? WHERE id = 'local'", installed)
	exec("INSERT INTO sessions (id, token_hash, csrf_token, ip, user_agent, created_at, last_seen_at, expires_at) VALUES ('s1', 's1', 'c', 'ip', 'ua', ?, ?, ?)", now, now, now.Add(time.Hour))
	exec("INSERT INTO trusted_devices (id, token_hash, ip, user_agent, created_at, last_used_at, expires_at) VALUES ('d1', 'd1', 'ip', 'ua', ?, ?, ?)", now, now, now.Add(time.Hour))
	for _, id := range grants {
		exec("INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES (?, ?, '[]', ?)", id, id, now)
		exec("INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, created_at, refreshed_at, expires_at) VALUES (?, ?, 'admin', '*', ?, ?, ?, ?)", id, id, id, now, now, now.Add(time.Hour))
		exec("INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at, grant_id) VALUES (?, ?, 'igt_', ?, '*', '[]', ?, ?)", "of-"+id, "of-"+id, "of-"+id, now, id)
	}
	for _, id := range tokens {
		exec("INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at) VALUES (?, ?, 'igt_', ?, '*', '[]', ?)", id, id, id, now)
	}
	for _, id := range passkeys {
		exec("INSERT INTO webauthn_credentials (id, name, credential_id, data, created_at) VALUES (?, ?, ?, x'11', ?)", id, id, []byte(id), now)
	}
	exec("INSERT INTO settings (key, value, updated_at) VALUES ('firewall.lists', ?, ?)", `{"trusted":{"signed":`+floor+`}}`, now)
}

func TestPanelRestoreAccess(t *testing.T) {
	const here, other = "2026-01-01 00:00:00", "2026-02-02 00:00:00"
	all := []string{"kept", "revoked"}
	kept := []string{"kept"}
	cases := map[string]struct {
		live  func(t *testing.T, path string)
		carry CarryRevoked
		same  bool
		fail  bool
		want  []string
		floor string
	}{
		"same panel":    {live: func(t *testing.T, p string) { accessDB(t, p, here, kept, kept, kept, "9") }, same: true, want: kept, floor: "9"},
		"another panel": {live: func(t *testing.T, p string) { accessDB(t, p, other, nil, nil, nil, "9") }, want: all, floor: "5"},
		"no database":   {want: all, floor: "5"},
		"broken database": {live: func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte("not a database at all, only some text"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, fail: true, want: all, floor: "5"},
		"carry fails": {
			live:  func(t *testing.T, p string) { accessDB(t, p, here, kept, kept, kept, "9") },
			carry: func(context.Context, string, string) error { return errors.New("no") }, fail: true, want: all, floor: "5",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			staged, live := filepath.Join(dir, "staged.db"), filepath.Join(dir, "live.db")
			accessDB(t, staged, here, all, all, all, "5")
			if c.live != nil {
				c.live(t, live)
			}
			carry := c.carry
			if carry == nil {
				carry = panel.CarryRevoked
			}
			got, err := carryAccess(t.Context(), staged, live, carry)
			if (err != nil) != c.fail {
				t.Fatalf("carry: %v", err)
			}
			if got.SamePanel != c.same || !slices.Equal(got.Tokens, c.want) || !slices.Equal(got.Grants, c.want) || got.passkeys != len(c.want) {
				t.Fatalf("access %+v", got)
			}
			if c.live == nil && exists(live) {
				t.Fatal("a missing live database was created")
			}
			if err := markRestored(t.Context(), staged, RestoreHold{SetID: "s", Snapshot: "01234567", Taken: time.Now()}); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(t.Context(), staged)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			count := func(query string) (n int) {
				t.Helper()
				if err := st.DB.QueryRowContext(t.Context(), query).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
					t.Fatal(err)
				}
				return n
			}
			for query, want := range map[string]int{
				"SELECT count(*) FROM sessions":                                                  0,
				"SELECT count(*) FROM trusted_devices":                                           0,
				"SELECT count(*) FROM webauthn_credentials":                                      len(c.want),
				"SELECT count(*) FROM oauth_grants":                                              len(c.want),
				"SELECT count(*) FROM api_tokens WHERE grant_id IS NULL":                         len(c.want),
				"SELECT count(*) FROM api_tokens WHERE grant_id IS NOT NULL":                     len(c.want),
				"SELECT value ->> '$.trusted.signed' FROM settings WHERE key = 'firewall.lists'": int(c.floor[0] - '0'),
			} {
				if n := count(query); n != want {
					t.Errorf("%s: %d, want %d", query, n, want)
				}
			}
		})
	}
}
