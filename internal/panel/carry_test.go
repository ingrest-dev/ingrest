package panel

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

type carryDB struct {
	t  *testing.T
	st *store.Store
}

func openCarry(t *testing.T, path string) carryDB {
	t.Helper()
	st, err := store.OpenMigrated(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return carryDB{t, st}
}

func (d carryDB) exec(query string, args ...any) {
	d.t.Helper()
	if _, err := d.st.DB.ExecContext(d.t.Context(), query, args...); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
}

func (d carryDB) str(query string, args ...any) string {
	d.t.Helper()
	var out sql.NullString
	err := d.st.DB.QueryRowContext(d.t.Context(), query, args...).Scan(&out)
	if err != nil && err != sql.ErrNoRows {
		d.t.Fatalf("%s: %v", query, err)
	}
	return out.String
}

func (d carryDB) ids(table string) string {
	d.t.Helper()
	return d.str("SELECT group_concat(id, ',') FROM (SELECT id FROM " + table + " ORDER BY id)")
}

func (d carryDB) setting(key string, v any) {
	d.t.Helper()
	raw, _ := json.Marshal(v)
	d.exec("INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", key, string(raw), store.Now())
}

func (d carryDB) doc(key string) map[string]any {
	d.t.Helper()
	var out map[string]any
	if raw := d.str("SELECT value FROM settings WHERE key = ?", key); raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			d.t.Fatal(err)
		}
	}
	return out
}

func seedCarry(d carryDB) {
	now := store.Now()
	d.exec("INSERT INTO admin (id, username, password_hash, totp_secret, totp_enabled, totp_last_step, webauthn_user_id, created_at, updated_at) VALUES ('a1', 'admin', 'old-hash', x'01', 1, 5, x'02', ?, ?)", now, now)
	for _, id := range []string{"r1", "r2"} {
		d.exec("INSERT INTO recovery_codes (id, code_hash, created_at) VALUES (?, ?, ?)", id, []byte("code-"+id), now)
	}
	for _, id := range []string{"s1", "s2"} {
		d.exec("INSERT INTO sessions (id, token_hash, csrf_token, ip, user_agent, created_at, last_seen_at, expires_at) VALUES (?, ?, 'c', 'ip', 'ua', ?, ?, ?)", id, []byte("sess-"+id), now, now, now.Add(time.Hour))
	}
	d.exec("INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES ('c1', 'client', '[]', ?)", now)
	d.exec("INSERT INTO oauth_grants (id, client_id, actor, scopes, refresh_hash, created_at, refreshed_at, expires_at) VALUES ('g1', 'c1', 'admin', '*', 'refresh-1', ?, ?, ?)", now, now, now.Add(time.Hour))
	d.exec("INSERT INTO oauth_refresh_tokens (hash, grant_id, created_at) VALUES ('refresh-0', 'g1', ?), ('refresh-1', 'g1', ?)", now, now)
	for _, id := range []string{"t1", "t2"} {
		d.exec("INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at) VALUES (?, ?, 'igt_', ?, '*', '[]', ?)", id, id, []byte("tok-"+id), now)
	}
	d.exec("INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at, grant_id) VALUES ('t3', 't3', 'igt_', 'tok-t3', '*', '[]', ?, 'g1')", now)
	d.exec("INSERT INTO webauthn_credentials (id, name, credential_id, data, created_at) VALUES ('w1', 'key', x'10', x'11', ?)", now)
	d.exec("INSERT INTO agent_join_codes (secret_hash, expires_at) VALUES ('j1', ?)", now.Add(time.Hour))
	d.setting(updateStateKey, map[string]any{"floors": map[string]string{"stable": "2026-11-01T00:00:00Z", "beta": "2026-11-05T00:00:00Z"}, "error": "kept"})
	d.setting("components.state", map[string]any{"channel": "stable", "serial": 7, "entries": []any{}, "applied": map[string]any{"trivy": map[string]any{"name": "trivy"}}})
	d.setting("edge.image", map[string]any{"newest": "2026-11-01T00:00:00Z", "bad": []string{"img@sha256:a"}, "pin": "img:1"})
	d.setting("firewall.lists", map[string]any{"trusted": map[string]any{"entries": 3, "checked_at": "2026-11-01T00:00:00Z", "signed": 100}})
	d.setting(publicKey, map[string]any{"domain": "hooks.example.com"})
	d.setting(accessKey, map[string]any{"domain": "panel.example.com"})
	d.setting("other", map[string]any{"v": "snapshot"})
}

func changeAfterSnapshot(d carryDB) {
	now := store.Now()
	d.exec("UPDATE admin SET password_hash = 'new-hash', totp_secret = x'03', totp_last_step = 9")
	d.exec("UPDATE recovery_codes SET used_at = ? WHERE id = 'r1'", now)
	d.exec("DELETE FROM sessions WHERE id = 's1'")
	d.exec("DELETE FROM api_tokens WHERE id = 't1'")
	d.exec("UPDATE api_tokens SET scopes = 'sites:read' WHERE id = 't2'")
	d.exec("INSERT INTO api_tokens (id, name, prefix, token_hash, scopes, allowed_cidrs, created_at) VALUES ('t9', 't9', 'igt_', 'tok-t9', '*', '[]', ?)", now)
	d.exec("UPDATE oauth_grants SET refresh_hash = 'refresh-2', prev_refresh_hash = 'refresh-1'")
	d.exec("DELETE FROM oauth_refresh_tokens WHERE hash = 'refresh-0'")
	d.exec("UPDATE oauth_refresh_tokens SET used_at = ? WHERE hash = 'refresh-1'", now)
	d.exec("INSERT INTO oauth_refresh_tokens (hash, grant_id, created_at) VALUES ('refresh-2', 'g1', ?)", now)
	d.exec("DELETE FROM webauthn_credentials")
	d.exec("DELETE FROM agent_join_codes")
	d.setting(updateStateKey, map[string]any{"floors": map[string]string{"stable": "2026-11-20T00:00:00Z", "beta": "2026-11-02T00:00:00Z"}})
	d.setting("components.state", map[string]any{"channel": "stable", "serial": 12, "bad": map[string]any{"trivy": []string{"0.77.0"}}})
	d.setting("edge.image", map[string]any{"newest": "2026-11-20T00:00:00Z", "bad": []string{"img@sha256:b"}})
	d.setting("firewall.lists", map[string]any{"trusted": map[string]any{"signed": 200}, "bots": map[string]any{"signed": 50}})
	d.setting(publicKey, map[string]any{"domain": "public.example.com", "web_server": true, "certificate": "cert-after-the-update"})
	d.exec("DELETE FROM settings WHERE key = ?", accessKey)
	d.exec("UPDATE admin SET id = 'a2'")
	d.setting("other", map[string]any{"v": "live"})
}

func TestRollbackCarriesSecurityStateOver(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	data := t.TempDir()
	database := filepath.Join(data, "ingrest.db")
	live := openCarry(t, database)
	seedCarry(live)
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Database: true}, map[string]string{bin: "new"})
	if err := live.st.Backup(t.Context(), filepath.Join(PreviousPath(data), "ingrest.db")); err != nil {
		t.Fatal(err)
	}
	changeAfterSnapshot(live)
	if err := live.st.Close(); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "test", &log); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "warning") {
		t.Fatalf("carry over failed:\n%s", log.String())
	}
	got := openCarry(t, database)
	defer got.st.Close()
	checks := []struct{ name, query, want string }{
		{"password", "SELECT id || password_hash || hex(totp_secret) || totp_last_step FROM admin", "a2new-hash039"},
		{"used recovery code", "SELECT id FROM recovery_codes WHERE used_at IS NOT NULL", "r1"},
		{"refresh rotation", "SELECT refresh_hash || '/' || prev_refresh_hash FROM oauth_grants", "refresh-2/refresh-1"},
		{"token scopes", "SELECT scopes FROM api_tokens WHERE id = 't2'", "sites:read"},
		{"refresh family", "SELECT group_concat(hash || ':' || (used_at IS NOT NULL), ',') FROM (SELECT * FROM oauth_refresh_tokens ORDER BY hash)", "refresh-1:1,refresh-2:0"},
		{"join codes", "SELECT count(*) FROM agent_join_codes", "0"},
		{"passkeys", "SELECT count(*) FROM webauthn_credentials", "0"},
		{"other settings stay from the snapshot", "SELECT value FROM settings WHERE key = 'other'", `{"v":"snapshot"}`},
		{"panel domain from the live database", "SELECT count(*) FROM settings WHERE key = '" + accessKey + "'", "0"},
	}
	for _, c := range checks {
		if v := got.str(c.query); v != c.want {
			t.Errorf("%s: got %q, want %q", c.name, v, c.want)
		}
	}
	for table, want := range map[string]string{"sessions": "s2", "api_tokens": "t2,t3", "recovery_codes": "r1,r2"} {
		if v := got.ids(table); v != want {
			t.Errorf("%s: got %q, want %q", table, v, want)
		}
	}
	if pub := got.doc(publicKey); pub["domain"] != "public.example.com" || pub["web_server"] != true || pub["certificate"] != nil {
		t.Errorf("public address %v", pub)
	}
	upd := got.doc(updateStateKey)
	floors, _ := upd["floors"].(map[string]any)
	if floors["stable"] != "2026-11-20T00:00:00Z" || floors["beta"] != "2026-11-05T00:00:00Z" || upd["error"] != "kept" {
		t.Errorf("panel floors %v", upd)
	}
	comp := got.doc("components.state")
	if comp["serial"] != float64(12) || comp["applied"] == nil || comp["bad"] == nil {
		t.Errorf("components %v", comp)
	}
	img := got.doc("edge.image")
	if img["newest"] != "2026-11-20T00:00:00Z" || img["pin"] != "img:1" || len(img["bad"].([]any)) != 2 {
		t.Errorf("edge image %v", img)
	}
	lists := got.doc("firewall.lists")
	trusted, _ := lists["trusted"].(map[string]any)
	bots, _ := lists["bots"].(map[string]any)
	if trusted["signed"] != float64(200) || trusted["entries"] != float64(3) || bots["signed"] != float64(50) {
		t.Errorf("lists %v", lists)
	}
	if _, err := os.Stat(database + ".new-journal"); !os.IsNotExist(err) {
		t.Errorf("journal left beside the staged database: %v", err)
	}
}

func TestCarryOverToleratesOlderAndBrokenDatabases(t *testing.T) {
	dir := t.TempDir()
	livePath, snapPath := filepath.Join(dir, "live.db"), filepath.Join(dir, "snap.db")
	live := openCarry(t, livePath)
	seedCarry(live)
	if err := live.st.Backup(t.Context(), snapPath); err != nil {
		t.Fatal(err)
	}
	changeAfterSnapshot(live)
	live.st.Close()
	snap := openCarry(t, snapPath)
	snap.exec("DROP TABLE agent_join_codes")
	snap.exec("ALTER TABLE oauth_grants DROP COLUMN prev_refresh_hash")
	snap.st.Close()
	if _, err := carryOver(t.Context(), snapPath, livePath); err != nil {
		t.Fatalf("an older snapshot schema: %v", err)
	}
	snap = openCarry(t, snapPath)
	if v := snap.str("SELECT refresh_hash FROM oauth_grants"); v != "refresh-2" {
		t.Fatalf("shared columns are carried over: %q", v)
	}
	snap.st.Close()
	if err := os.WriteFile(livePath, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(livePath + suffix)
	}
	if _, err := carryOver(context.Background(), snapPath, livePath); err == nil {
		t.Fatal("a broken live database must report an error")
	}
}

func TestRollbackGoesOnWhenTheLiveDatabaseIsBroken(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	data := t.TempDir()
	database := filepath.Join(data, "ingrest.db")
	live := openCarry(t, database)
	seedCarry(live)
	bin := filepath.Join(t.TempDir(), "ingrest")
	writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Database: true}, map[string]string{bin: "new"})
	if err := live.st.Backup(t.Context(), filepath.Join(PreviousPath(data), "ingrest.db")); err != nil {
		t.Fatal(err)
	}
	live.st.Close()
	if err := os.WriteFile(database, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := RollbackFiles(t.Context(), bin, data, database, DBAuto, "test", &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "warning: "+errNotCarried.Error()) {
		t.Fatalf("log lacks the warning:\n%s", log.String())
	}
	got := openCarry(t, database)
	defer got.st.Close()
	if v := got.str("SELECT password_hash FROM admin"); v != "old-hash" {
		t.Fatalf("snapshot not restored: %q", v)
	}
	raw, _ := os.ReadFile(filepath.Join(data, "updates", pendingFile))
	var rollback, failed bool
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var e struct{ Result, Error string }
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("history line %q: %v", line, err)
		}
		rollback = rollback || e.Result == "rollback" && !strings.Contains(e.Error, "were not carried over")
		failed = failed || e.Result == "fail" && strings.Contains(e.Error, "were not carried over")
	}
	if !rollback || !failed {
		t.Fatalf("history wants a rollback row and a failed carry row: %s", raw)
	}
}

func TestRollbackKeepsTheDatabaseWhenTheSchemaDidNotChange(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("INVOCATION_ID", "")
	cases := []struct {
		name   string
		choice DBChoice
		older  int64
		want   string
		tokens string
	}{
		{"same schema keeps the live database", DBAuto, 0, `{"v":"live"}`, "t2,t3,t9"},
		{"snapshot asked for", DBSnapshot, 0, `{"v":"snapshot"}`, "t2,t3"},
		{"migrated since the update", DBAuto, 1, `{"v":"snapshot"}`, "t2,t3"},
		{"keep asked for", DBKeep, 0, `{"v":"live"}`, "t2,t3,t9"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data := t.TempDir()
			database := filepath.Join(data, "ingrest.db")
			live := openCarry(t, database)
			seedCarry(live)
			schema, err := live.st.SchemaVersion(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(t.TempDir(), "ingrest")
			writePrevious(t, data, PreviousRelease{Version: "1.0.0", Installed: "2.0.0", Database: true, Schema: schema - c.older}, map[string]string{bin: "new"})
			if err := live.st.Backup(t.Context(), filepath.Join(PreviousPath(data), "ingrest.db")); err != nil {
				t.Fatal(err)
			}
			changeAfterSnapshot(live)
			if err := live.st.Close(); err != nil {
				t.Fatal(err)
			}
			var log strings.Builder
			if err := RollbackFiles(t.Context(), bin, data, database, c.choice, "test", &log); err != nil {
				t.Fatal(err)
			}
			got := openCarry(t, database)
			defer got.st.Close()
			if v := got.str("SELECT value FROM settings WHERE key = 'other'"); v != c.want {
				t.Errorf("other setting %s, want %s\n%s", v, c.want, log.String())
			}
			if v := got.str("SELECT password_hash FROM admin"); v != "new-hash" {
				t.Errorf("admin password %q", v)
			}
			if v := got.ids("api_tokens"); v != c.tokens {
				t.Errorf("tokens %q, want %q", v, c.tokens)
			}
			if b, _ := os.ReadFile(bin); string(b) != "old" {
				t.Errorf("binary %q", b)
			}
		})
	}
}

func TestCarryRevokedKeepsTheBackupAccount(t *testing.T) {
	dir := t.TempDir()
	database, staged := filepath.Join(dir, "ingrest.db"), filepath.Join(dir, "staged.db")
	live := openCarry(t, database)
	seedCarry(live)
	if err := live.st.Backup(t.Context(), staged); err != nil {
		t.Fatal(err)
	}
	changeAfterSnapshot(live)
	defer live.st.Close()
	if err := CarryRevoked(t.Context(), staged, database); err != nil {
		t.Fatal(err)
	}
	got := openCarry(t, staged)
	defer got.st.Close()
	for query, want := range map[string]string{
		"SELECT id || password_hash || hex(totp_secret) FROM admin":                "a1old-hash01",
		"SELECT count(*) FROM recovery_codes WHERE used_at IS NOT NULL":            "0",
		"SELECT group_concat(id, ',') FROM api_tokens":                             "t2,t3",
		"SELECT scopes FROM api_tokens WHERE id = 't2'":                            "sites:read",
		"SELECT count(*) FROM webauthn_credentials":                                "0",
		"SELECT value FROM settings WHERE key = 'other'":                           `{"v":"snapshot"}`,
		"SELECT value FROM settings WHERE key = '" + publicKey + "'":               `{"domain":"hooks.example.com"}`,
		"SELECT count(*) FROM settings WHERE key = '" + accessKey + "'":            "1",
		"SELECT value ->> '$.serial' FROM settings WHERE key = 'components.state'": "12",
	} {
		if v := got.str(query); v != want {
			t.Errorf("%s: got %q, want %q", query, v, want)
		}
	}
}
