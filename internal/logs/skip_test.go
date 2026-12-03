package logs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestSkipUnitsEdits(t *testing.T) {
	s, _, base := newShipTest(t)
	s.d.PanelUnit = "ingrest.service"
	ctx := context.Background()
	in := LogStorageInput{Mode: ModeExternal, URL: base}
	step := func(name string, units []string, want []string) {
		t.Helper()
		in.SkipUnits = units
		st, err := s.SetStorage(ctx, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		again, err := s.Storage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(st.SkipUnits, want) || !slices.Equal(again.SkipUnits, want) || st.SkipUnits == nil {
			t.Fatalf("%s: saved %v, read %v, want %v", name, st.SkipUnits, again.SkipUnits, want)
		}
	}
	rejected := func(name string, units []string) {
		t.Helper()
		before, _ := s.Storage(ctx)
		in.SkipUnits = units
		_, err := s.SetStorage(ctx, in)
		if fe, ok := errors.AsType[*fielderr.Error](err); !ok || fe.Field != "skip_units" || !errors.Is(err, ErrStorage) {
			t.Fatalf("%s: %v", name, err)
		}
		after, _ := s.Storage(ctx)
		if !slices.Equal(before.SkipUnits, after.SkipUnits) {
			t.Fatalf("%s changed the list: %v -> %v", name, before.SkipUnits, after.SkipUnits)
		}
	}
	step("none", nil, []string{})
	step("add with suffix added", []string{" tailscaled ", "cron.service"}, []string{"tailscaled.service", "cron.service"})
	step("duplicates collapse", []string{"tailscaled", "tailscaled.service"}, []string{"tailscaled.service"})
	rejected("shell characters", []string{"a;b"})
	rejected("panel unit", []string{"ingrest"})
	many := make([]string, maxSkipUnits+1)
	for i := range many {
		many[i] = "u" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".service"
	}
	rejected("too many", many)
	step("escaped unit name", []string{`systemd-fsck@dev-disk-by\x2duuid.service`}, []string{`systemd-fsck@dev-disk-by\x2duuid.service`})
	step("cleared", []string{}, []string{})
}

func TestJournalSkipsUnits(t *testing.T) {
	s, f, base := newShipTest(t)
	now := time.Now().UTC()
	entry := func(cursor, unit, msg string) string {
		b, _ := json.Marshal(map[string]string{"__CURSOR": cursor, "__REALTIME_TIMESTAMP": jsonMicros(now), "_SYSTEMD_UNIT": unit, "SYSLOG_IDENTIFIER": "x", "MESSAGE": msg, "PRIORITY": "6"})
		return string(b) + "\n"
	}
	out := filepath.Join(t.TempDir(), "out.json")
	if err := os.WriteFile(out, []byte(entry("c1", "cron.service", "kept")+entry("c2", "tailscaled.service", "chatty")+entry("c3", "tailscaled.service", "chatty")), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "journalctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat "+out+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.journal = script
	sh := &shipper{s: s, c: &vlClient{base: base, http: http.DefaultClient}, sources: set(Sources), skip: set([]string{"tailscaled.service"}), stats: map[string]*LogShipper{}, st: shipState{Since: now.Add(-time.Hour)}}
	if err := sh.journalSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.records) != 1 || f.records[0]["_msg"] != "kept" {
		t.Fatalf("records %v", f.records)
	}
	if sh.st.Journal != "c3" {
		t.Fatalf("cursor %q must move past skipped lines", sh.st.Journal)
	}
}

func TestStorageFieldErrors(t *testing.T) {
	s, _, base := newShipTest(t)
	ctx := context.Background()
	if _, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: base}); err != nil {
		t.Fatal(err)
	}
	secret := ""
	steps := []struct {
		name  string
		edit  func(in *LogStorageInput)
		field string
	}{
		{"bad url", func(in *LogStorageInput) { in.URL = "ftp://x" }, "url"},
		{"unknown source", func(in *LogStorageInput) { in.URL, in.Sources = base, []string{"nope"} }, "sources"},
		{"basic without username", func(in *LogStorageInput) { in.Sources, in.Auth = nil, "basic" }, "username"},
		{"basic without password", func(in *LogStorageInput) { in.Username, in.Secret = "u", &secret }, "secret"},
		{"library without app", func(in *LogStorageInput) { *in = LogStorageInput{Mode: ModeLibrary} }, "install_id"},
	}
	in := LogStorageInput{Mode: ModeExternal, URL: base}
	for _, st := range steps {
		st.edit(&in)
		_, err := s.SetStorage(ctx, in)
		if fe, ok := errors.AsType[*fielderr.Error](err); !ok || fe.Field != st.field || !errors.Is(err, ErrStorage) {
			t.Fatalf("%s: %v, want a %s field error", st.name, err, st.field)
		}
		after, err := s.Storage(ctx)
		if err != nil || after.Mode != ModeExternal || after.URL != base {
			t.Fatalf("%s changed the saved storage: %+v %v", st.name, after, err)
		}
	}
}

func TestDamagedStorageSettingsCanBeSavedAgain(t *testing.T) {
	s, _, base := newShipTest(t)
	ctx := context.Background()
	if err := s.d.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: storageKey, Value: `{"mode":"external","url":`, UpdatedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Storage(ctx)
	if err != nil || st.Mode != ModeOff || !strings.Contains(st.Error, "damaged") {
		t.Fatalf("read %+v %v", st, err)
	}
	if c, err := s.victoria(ctx); err != nil || c != nil {
		t.Fatalf("client %v %v", c, err)
	}
	st, err = s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: base})
	if err != nil || st.URL != base || st.Error != "" {
		t.Fatalf("save %+v %v", st, err)
	}
}

func TestSetStorageAnswersWithoutTheLock(t *testing.T) {
	s, f, base := newShipTest(t)
	var calls atomic.Int32
	reached, release := make(chan struct{}), make(chan struct{})
	f.onHealth = func() {
		if calls.Add(1) == 2 {
			close(reached)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.SetStorage(context.Background(), LogStorageInput{Mode: ModeExternal, URL: base})
		done <- err
	}()
	<-reached
	free := s.storageMu.TryLock()
	if free {
		s.storageMu.Unlock()
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Fatal("the health check of the answer ran under the storage lock")
	}
}

func TestStorageSaveKeepsTheNewestSecret(t *testing.T) {
	s, f, base := newShipTest(t)
	ctx := context.Background()
	stored := storedStorage{Mode: ModeExternal, URL: base, Auth: "bearer", Sealed: []byte("s0")}
	if err := store.SaveJSON(ctx, s.d.Store.Q, storageKey, stored); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	f.onHealth = func() {
		once.Do(func() {
			stored.Sealed = []byte("s1")
			if err := store.SaveJSON(ctx, s.d.Store.Q, storageKey, stored); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: base, Auth: "bearer"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.loadStorage(ctx)
	if err != nil || string(got.Sealed) != "s1" {
		t.Fatalf("stored secret %q %v", got.Sealed, err)
	}
	once = sync.Once{}
	f.onHealth = func() {
		once.Do(func() {
			stored.URL = base + "/other"
			if err := store.SaveJSON(ctx, s.d.Store.Q, storageKey, stored); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := s.SetStorage(ctx, LogStorageInput{Mode: ModeExternal, URL: base, Auth: "bearer"}); err == nil {
		t.Fatal("a secret of another URL was kept")
	}
}
