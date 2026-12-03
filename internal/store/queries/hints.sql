-- name: ListSiteHintHidden :many
SELECT key FROM site_hint_hidden WHERE site_id = ? ORDER BY key;

-- name: HideSiteHint :exec
INSERT INTO site_hint_hidden (site_id, key, hidden_at) VALUES (?, ?, ?)
ON CONFLICT (site_id, key) DO NOTHING;

-- name: ShowSiteHint :exec
DELETE FROM site_hint_hidden WHERE site_id = ? AND key = ?;
