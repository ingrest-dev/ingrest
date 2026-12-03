package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var ErrDamaged = errors.New("damaged JSON")

func LoadJSON(ctx context.Context, q *db.Queries, key string, v any) (bool, error) {
	raw, err := q.GetSetting(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read setting %s: %w", key, err)
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return true, fmt.Errorf("setting %s: %w: %w", key, ErrDamaged, err)
	}
	return true, nil
}

func SaveJSON(ctx context.Context, q *db.Queries, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return q.SetSetting(ctx, db.SetSettingParams{Key: key, Value: string(b), UpdatedAt: Now()})
}
