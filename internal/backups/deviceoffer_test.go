package backups

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink/devlinktest"
)

func (r *deviceRig) offer(repo, password string, pc *devlinktest.Device) *BackupOfferCreated {
	r.Helper()
	made, err := r.s.OfferDevice(r.Context(), BackupOfferInput{Name: "MacBook", Server: "old", Repository: repo, Password: password})
	if err != nil {
		r.Fatal(err)
	}
	h := http.Header{"Test-Scope": {auth.ScopeBackupsDevice}, StorageKeyHeader: {made.StorageKey}}
	go func() {
		_ = pc.Connect(context.WithoutCancel(r.Context()), r.url+strings.Replace(OfferChannelPath, "{id}", made.ID, 1), nil, h)
	}()
	r.Cleanup(pc.Disconnect)
	r.until("the offer is connected", func() bool {
		for _, o := range r.s.Offers() {
			if o.ID == made.ID {
				return o.Connected
			}
		}
		return false
	})
	return made
}

func TestOffers(t *testing.T) {
	r := newDeviceRig(t)
	repo := uuid.NewString()
	first := r.offer(repo, "p", r.pc)
	if _, err := r.s.offer(first.ID, "igs_x"); !errors.Is(err, ErrDeviceKey) {
		t.Fatalf("a wrong key: %v", err)
	}
	port := r.s.devices.offers[first.ID].port
	again, err := r.s.OfferDevice(t.Context(), BackupOfferInput{Name: "MacBook", Server: "old", Repository: repo, Password: "p"})
	if err != nil || again.ID != first.ID || again.StorageKey == first.StorageKey || !port.Online() || r.s.devices.offers[first.ID].port != port {
		t.Fatalf("a repeated offer cuts the channel: %+v %v", again, err)
	}
	if _, err := r.s.offer(first.ID, first.StorageKey); !errors.Is(err, ErrDeviceKey) {
		t.Fatalf("the old key still works: %v", err)
	}
	next := &devlinktest.Device{Dir: r.pc.Dir}
	second := r.offer(repo, "other", next)
	if second.ID == first.ID || port.Online() {
		t.Fatal("another password reuses the channel")
	}
	if list := r.s.Offers(); len(list) != 1 || list[0].ID != second.ID || list[0].Server != "old" || list[0].Keys != offerPrefix+second.ID {
		t.Fatalf("the same copy is offered twice: %+v", list)
	}
	r.skip(time.Hour)
	if len(r.s.Offers()) != 1 {
		t.Fatal("a connected offer is gone")
	}
	next.Disconnect()
	r.until("the offer is away", func() bool { l := r.s.Offers(); return len(l) == 1 && !l[0].Connected })
	in, err := r.s.restoreInputs(offerPrefix+second.ID, "")
	if err != nil || in.sources[0].repo != nil || in.sources[0].view.Problem != ErrDeviceOffline.Error() {
		t.Fatalf("a closed computer: %+v %v", in, err)
	}
	in.Close()
	r.skip(offerLinger + time.Second)
	if len(r.s.Offers()) != 0 {
		t.Fatal("the password stays in memory")
	}
	if _, err := r.s.restoreInputs(offerPrefix+second.ID, ""); fieldOf(err) != "keys" {
		t.Fatalf("an offer that is gone: %v", err)
	}
	for range maxOffers {
		if _, err := r.s.OfferDevice(t.Context(), BackupOfferInput{Name: "PC", Server: "s", Repository: uuid.NewString(), Password: "p"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.s.OfferDevice(t.Context(), BackupOfferInput{Name: "PC", Server: "s", Repository: uuid.NewString(), Password: "p"}); !errors.Is(err, ErrOfferLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	if left, _ := os.ReadDir(r.s.deps.Sockets); len(left) != maxOffers {
		t.Fatalf("%d sockets", len(left))
	}
}

func TestOfferedCopyIsRestoredOnANewServer(t *testing.T) {
	t.Parallel()
	old := newDeviceRig(t)
	withRestic(t, old.s)
	sites := t.TempDir()
	old.src = filepath.Join(sites, "demo")
	writeTree(t, old.src, map[string]string{"index.html": "hello"})
	old.create("@daily")
	old.connect()
	old.s.tick(t.Context())
	if d := old.settled(); d.LastRun.Status != "succeeded" {
		t.Fatalf("backup %+v", d.LastRun)
	}

	fresh := newDeviceRig(t)
	withRestic(t, fresh.s)
	fresh.s.deps.ForeignRoots = []string{sites}
	registerForeignJobs(fresh.runner, fresh.s)
	pc := &devlinktest.Device{Dir: old.pc.Dir, ReadOnly: true}
	made := fresh.offer(old.made.Repository, old.made.Password, pc)
	keys := offerPrefix + made.ID
	srcs, err := fresh.s.InspectPanelRestore(t.Context(), keys, "")
	if err != nil || len(srcs) != 1 || srcs[0].Problem != "" || len(srcs[0].Snapshots) != 1 || srcs[0].Set != "old" || srcs[0].Kind != KindDevice {
		t.Fatalf("sources %+v: %v", srcs, err)
	}
	src := BackupForeignSource{Keys: keys, Source: srcs[0].ID, Snapshot: srcs[0].Snapshots[0].ID}
	items, err := fresh.s.ForeignContents(t.Context(), src)
	if err != nil || len(items) != 1 {
		t.Fatalf("contents %+v: %v", items, err)
	}
	target := t.TempDir()
	job, err := fresh.s.StartForeignRestore(t.Context(), BackupForeignRestoreInput{BackupForeignSource: src, Items: []string{items[0].Key}, Mode: "directory", Target: target}, "")
	if err != nil {
		t.Fatal(err)
	}
	fresh.until("the restore", func() bool {
		j, err := fresh.runner.Get(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status == "failed" {
			t.Fatalf("restore: %s", j.Error)
		}
		return j.Status == "succeeded"
	})
	found := ""
	_ = filepath.WalkDir(target, func(p string, _ os.DirEntry, _ error) error {
		if filepath.Base(p) == "index.html" {
			raw, _ := os.ReadFile(p)
			found = string(raw)
		}
		return nil
	})
	if found != "hello" {
		t.Fatalf("restored %q", found)
	}
	if n := pc.Refused.Load(); n != 0 {
		t.Fatalf("%d writes reached the computer", n)
	}

	wrong := fresh.offer(old.made.Repository, "other", &devlinktest.Device{Dir: old.pc.Dir, ReadOnly: true})
	srcs, err = fresh.s.InspectPanelRestore(t.Context(), offerPrefix+wrong.ID, "")
	if err != nil || !strings.Contains(srcs[0].Problem, "wrong password") {
		t.Fatalf("a wrong password: %+v %v", srcs, err)
	}
}
