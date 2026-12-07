package backups

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
)

func serialTestProvider(t *testing.T) string {
	t.Helper()
	saved := providers
	t.Cleanup(func() { providers = saved })
	providers = append(append([]provider{}, saved...), provider{id: "test-serial", name: "Serial", group: GroupDrive, kind: KindRclone, backend: "webdav", pathHint: "folder", serial: true, noPitr: true})
	return "test-serial"
}

func eventually(ok func() bool) bool {
	deadline := time.Now().Add(time.Second)
	for {
		synctest.Wait()
		if ok() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStorageHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestService(t)
		serial := storageView{id: "st1", name: "box", kind: KindRclone, cfg: storageConfig{Provider: serialTestProvider(t)}}
		plain := storageView{id: "st2", name: "dav", kind: KindRclone, cfg: storageConfig{Provider: "webdav"}}
		bg := t.Context()

		held, release, err := s.hold(bg, serial, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !heldIn(held, serial.id) || heldIn(bg, serial.id) {
			t.Fatal("the hold must mark only the returned context")
		}
		inner, innerRelease, err := s.hold(held, serial, 10*time.Millisecond, nil)
		if err != nil || inner != held {
			t.Fatalf("reentrant hold: %v", err)
		}
		innerRelease()
		start := time.Now()
		if _, _, err := s.hold(bg, serial, 30*time.Millisecond, nil); !errors.Is(err, ErrStorageBusy) {
			t.Fatalf("second operation on a serial storage: %v", err)
		}
		if waited := time.Since(start); waited != 30*time.Millisecond {
			t.Fatalf("a busy storage gave up after %v, want 30ms", waited)
		}
		if err := apiErr(ErrStorageBusy); err == nil || !strings.Contains(err.Error(), "used by another backup operation") {
			t.Fatalf("busy maps to %v", err)
		}
		cctx, cancel := context.WithCancel(bg)
		got := make(chan error, 1)
		go func() {
			_, _, err := s.hold(cctx, serial, 0, nil)
			got <- err
		}()
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(got) != 0 {
			t.Fatalf("a hold without a wait limit gave up: %v", <-got)
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-got:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting hold after cancel: %v", err)
			}
		default:
			t.Fatal("a cancelled hold keeps waiting")
		}
		for range 3 {
			if _, rel, err := s.hold(bg, plain, time.Millisecond, nil); err != nil {
				t.Fatalf("plain storages never wait: %v", err)
			} else {
				defer rel()
			}
		}
		waited := make(chan struct{})
		go func() {
			_, rel, err := s.hold(bg, serial, 0, nil)
			if err == nil {
				rel()
			}
			close(waited)
		}()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("a waiting job got the storage while it was held")
		default:
		}
		release()
		if !eventually(func() bool {
			select {
			case <-waited:
				return true
			default:
				return false
			}
		}) {
			t.Fatal("release did not hand the storage to the waiting job")
		}
		if _, rel, err := s.hold(bg, serial, time.Millisecond, nil); err != nil {
			t.Fatalf("free again: %v", err)
		} else {
			rel()
		}
	})
}

func TestStorageHoldMarksUse(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	pass := "p"
	st, err := s.CreateStorage(ctx, BackupStorageInput{Name: "dav", Kind: KindRclone, Provider: "webdav", Path: "x", Options: map[string]string{"url": "https://dav.example.com"}, SecretOptions: map[string]string{"pass": pass}})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := s.storageRow(ctx, st.ID)
	v, _ := s.open(r)
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	used := func() *time.Time {
		r, _ := s.storageRow(ctx, st.ID)
		return parseStatus(r).UsedAt
	}
	start := now
	for step, c := range []struct{ at, want time.Time }{
		{start, start},
		{start.Add(10 * time.Minute), start},
		{start.Add(2 * time.Hour), start.Add(2 * time.Hour)},
	} {
		now = c.at
		_, rel, err := s.hold(ctx, v, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		rel()
		if got := used(); got == nil || !got.Equal(c.want) {
			t.Fatalf("step %d: used_at %v, want %v", step, got, c.want)
		}
	}
}

func TestSerialStoreNestedProcesses(t *testing.T) {
	st, remote := testRcloneStore(t, false)
	s := newTestService(t)
	st.svc = s
	st.view = storageView{id: "st1", name: "box", kind: KindRclone, cfg: storageConfig{Provider: serialTestProvider(t)}}
	ctx := t.Context()
	_ = os.MkdirAll(filepath.Join(remote, "set"), 0o700)
	_ = os.WriteFile(filepath.Join(remote, "set", "a"), []byte(strings.Repeat("x", 1<<20)), 0o600)

	op, release, err := s.hold(ctx, st.view, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	rd, err := st.Open(op, "set/a")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.List(op, "set/")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a second process inside one operation deadlocked")
	}
	_ = rd.Close()
	release()

	rd, err = st.Open(ctx, "set/a")
	if err != nil {
		t.Fatal(err)
	}
	other := make(chan error, 1)
	go func() {
		_, err := st.List(ctx, "set/")
		other <- err
	}()
	select {
	case err := <-other:
		t.Fatalf("another operation ran while a stream held the serial storage: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = rd.Close()
	select {
	case err := <-other:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("closing the stream did not free the storage")
	}
}

func TestHoldAllOrderFree(t *testing.T) {
	s := newTestService(t)
	p := serialTestProvider(t)
	a := storageView{id: "sa", name: "a", kind: KindRclone, cfg: storageConfig{Provider: p}}
	b := storageView{id: "sb", name: "b", kind: KindRclone, cfg: storageConfig{Provider: p}}
	done := make(chan error, 2)
	for _, views := range [][]storageView{{a, b}, {b, a}} {
		go func() {
			for range 200 {
				_, release, err := s.holdAll(t.Context(), views, 0, nil)
				if err != nil {
					done <- err
					return
				}
				release()
			}
			done <- nil
		}()
	}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("holds taken in opposite orders deadlocked")
		}
	}
}

func TestProbeFilesPerView(t *testing.T) {
	c := &connectSession{dir: t.TempDir(), keys: map[string]string{"token": "t1"}}
	a := storageView{id: probePrefix + "a"}
	b := storageView{id: probePrefix + "b"}
	for _, v := range []storageView{a, b} {
		if err := c.writeFor(v); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []storageView{a, b} {
		keys, err := readSection(c.probeFile(v), rclone.RemoteName(v.id))
		if err != nil || keys["token"] != "t1" {
			t.Fatalf("probe %s lost its section: %v %v", v.id, keys, err)
		}
	}
}
