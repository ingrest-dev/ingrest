package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestSettingsJSON(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	type conf struct {
		A int    `json:"a"`
		B string `json:"b"`
	}
	load := func(step string, want conf, wantFound bool, wantErr string) {
		t.Helper()
		got := conf{A: 1, B: "default"}
		found, err := LoadJSON(ctx, s.Q, "test.conf", &got)
		if found != wantFound || (err == nil) != (wantErr == "") || (err != nil && !strings.Contains(err.Error(), wantErr)) {
			t.Fatalf("%s: found %v, err %v", step, found, err)
		}
		if err == nil && got != want {
			t.Fatalf("%s: %+v, want %+v", step, got, want)
		}
	}
	load("missing keeps the default", conf{A: 1, B: "default"}, false, "")
	if err := SaveJSON(ctx, s.Q, "test.conf", conf{A: 2, B: "x"}); err != nil {
		t.Fatal(err)
	}
	load("saved", conf{A: 2, B: "x"}, true, "")
	if err := s.Q.SetSetting(ctx, db.SetSettingParams{Key: "test.conf", Value: `{"a":3}`, UpdatedAt: Now()}); err != nil {
		t.Fatal(err)
	}
	load("missing fields keep the default", conf{A: 3, B: "default"}, true, "")
	if err := s.Q.SetSetting(ctx, db.SetSettingParams{Key: "test.conf", Value: `{"a":`, UpdatedAt: Now()}); err != nil {
		t.Fatal(err)
	}
	load("damaged", conf{}, true, "setting test.conf: damaged JSON")
	if _, err := LoadJSON(ctx, s.Q, "test.conf", &conf{}); !errors.Is(err, ErrDamaged) {
		t.Fatalf("damaged is not ErrDamaged: %v", err)
	}
	if err := SaveJSON(ctx, s.Q, "test.conf", func() {}); err == nil {
		t.Fatal("an unencodable value was saved")
	}
	load("a failed save keeps the stored value", conf{}, true, "damaged")
	if _, err := s.DB.ExecContext(ctx, `ALTER TABLE settings RENAME TO settings_off`); err != nil {
		t.Fatal(err)
	}
	load("store down", conf{}, false, "read setting test.conf")
	if _, err := LoadJSON(ctx, s.Q, "test.conf", &conf{}); errors.Is(err, ErrDamaged) {
		t.Fatalf("a store error is ErrDamaged: %v", err)
	}
	if err := SaveJSON(ctx, s.Q, "test.conf", conf{}); err == nil {
		t.Fatal("a save with the store down succeeded")
	}
}
