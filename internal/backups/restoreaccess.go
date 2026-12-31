package backups

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/store"
)

type CarryRevoked func(ctx context.Context, staged, live string) error

type PanelRestoreAccess struct {
	SamePanel bool     `json:"same_panel" doc:"The backup is of the panel this server runs: tokens, grants and passkeys removed since the backup stay removed"`
	Tokens    []string `json:"tokens" doc:"API tokens of the backup that work after the restore"`
	Grants    []string `json:"grants" doc:"Applications signed in over OAuth in the backup that keep their access after the restore"`

	passkeys int
}

func samePanel(ctx context.Context, a, b *sql.DB) (bool, error) {
	var made [2]string
	for i, q := range []*sql.DB{a, b} {
		err := q.QueryRowContext(ctx, "SELECT CAST(created_at AS TEXT) FROM nodes WHERE id = ?", store.LocalNode).Scan(&made[i])
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return made[0] == made[1], nil
}

func restoredAccess(ctx context.Context, staged, live *sql.DB) (PanelRestoreAccess, error) {
	out := PanelRestoreAccess{Tokens: []string{}, Grants: []string{}}
	if live != nil {
		var err error
		if out.SamePanel, err = samePanel(ctx, staged, live); err != nil {
			return out, err
		}
	}
	for _, x := range []struct {
		sql string
		add func(name string)
	}{
		{"SELECT id, name FROM api_tokens WHERE grant_id IS NULL ORDER BY name", func(n string) { out.Tokens = append(out.Tokens, n) }},
		{"SELECT g.id, c.name FROM oauth_grants g JOIN oauth_clients c ON c.id = g.client_id ORDER BY c.name", func(n string) { out.Grants = append(out.Grants, n) }},
		{"SELECT id, name FROM webauthn_credentials", func(string) { out.passkeys++ }},
	} {
		rows, err := namedRows(ctx, staged, x.sql)
		if err != nil {
			return out, err
		}
		var now [][2]string
		if out.SamePanel {
			if now, err = namedRows(ctx, live, x.sql); err != nil {
				return out, err
			}
		}
		for _, r := range rows {
			if !out.SamePanel || slices.ContainsFunc(now, func(n [2]string) bool { return n[0] == r[0] }) {
				x.add(r[1])
			}
		}
	}
	return out, nil
}

func namedRows(ctx context.Context, q *sql.DB, query string) ([][2]string, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out [][2]string
	for rows.Next() {
		var r [2]string
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func settleAccess(ctx context.Context, log Logger, staged, live string, carry CarryRevoked) PanelRestoreAccess {
	out, err := carryAccess(ctx, staged, live, carry)
	if err != nil {
		log.Logf("warning: the current panel database could not be compared with the backup: %v; access revoked since the backup may work again, check the API tokens, connected applications and passkeys", err)
	}
	return out
}

func carryAccess(ctx context.Context, staged, live string, carry CarryRevoked) (PanelRestoreAccess, error) {
	_, err := os.Stat(live)
	if errors.Is(err, os.ErrNotExist) {
		return accessBetween(ctx, staged, "")
	}
	var out PanelRestoreAccess
	if err == nil {
		out, err = accessBetween(ctx, staged, live)
	}
	if err == nil && out.SamePanel && carry != nil {
		err = carry(ctx, staged, live)
	}
	if err != nil {
		all, lerr := accessBetween(ctx, staged, "")
		return all, errors.Join(err, lerr)
	}
	return out, nil
}

func accessBetween(ctx context.Context, staged, live string) (PanelRestoreAccess, error) {
	st, err := store.Open(ctx, staged)
	if err != nil {
		return PanelRestoreAccess{}, err
	}
	defer st.Close()
	if live == "" {
		return restoredAccess(ctx, st.DB, nil)
	}
	cur, err := store.Open(ctx, live)
	if err != nil {
		return PanelRestoreAccess{}, err
	}
	defer cur.Close()
	return restoredAccess(ctx, st.DB, cur.DB)
}
