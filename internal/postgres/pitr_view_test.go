package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const fakeLoggedWalg = `#!/bin/sh
echo "$1 $3" >> "$0.log"
case "$1" in
backup-list) echo '[{"backup_name":"NAME","finish_time":"2020-01-01T00:00:00Z","start_time":"2020-01-01T00:00:00Z"}]' ;;
backup-fetch)
  mkdir -p "$2"
  echo restored > "$2/PG_VERSION"
  ;;
esac
`

func TestPitrRestoreReadsStorageView(t *testing.T) {
	r := newSwapRig(t, 17)
	r.pitr(t)
	ctx := t.Context()
	script := func(name string) string {
		bin := filepath.Join(r.dir, name)
		if err := os.WriteFile(bin, []byte(strings.Replace(fakeLoggedWalg, "NAME", name+"_1", 1)), 0o700); err != nil {
			t.Fatal(err)
		}
		return bin
	}
	live, view := script("live"), script("view")
	calls := func(bin string) string {
		raw, _ := os.ReadFile(bin + ".log")
		_ = os.Remove(bin + ".log")
		return strings.TrimSpace(string(raw))
	}
	r.svc.walgOf = func(context.Context, db.PgInstance, db.PgPitr, Logger) (*walg, *WalgStorage, error) {
		return &walg{bin: live}, &WalgStorage{Name: "live"}, nil
	}
	var opened, stopped int
	var seenAt time.Time
	r.svc.viewOf = func(_ context.Context, _ db.PgInstance, _ db.PgPitr, at time.Time, _ Logger) (*walg, *WalgStorage, error) {
		opened++
		seenAt = at
		return &walg{bin: view}, &WalgStorage{Name: "view", Stop: func() { stopped++ }}, nil
	}
	now := time.Now().UTC().Truncate(time.Second)
	r.svc.now = func() time.Time { return now }
	at := now.Add(-time.Hour)
	replayed := at.Add(-2 * time.Minute)
	r.svc.replayEnd = func(context.Context, *client.Client, db.PgInstance) (time.Time, error) { return replayed, nil }
	field := func(step string, err error, want string) {
		t.Helper()
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != want {
			t.Fatalf("%s: %v", step, err)
		}
	}
	future, late := now.Add(time.Hour), at.Add(time.Minute)
	_, _, err := r.svc.PreparePitrRestore(ctx, "pg1", PgPitrRestoreInput{Mode: "inplace", At: &future})
	field("view in the future", err, "at")
	_, _, err = r.svc.PreparePitrRestore(ctx, "pg1", PgPitrRestoreInput{Mode: "inplace", At: &at, Time: &late})
	field("time after the view", err, "time")
	if opened != 0 {
		t.Fatalf("rejected input opened the view %d times", opened)
	}

	p, _, err := r.svc.PreparePitrRestore(ctx, "pg1", PgPitrRestoreInput{Mode: "inplace", At: &at})
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case p.At == nil || !p.At.Equal(at):
		t.Fatalf("prepare: params %+v", p)
	case calls(view) != "backup-list --json" || calls(live) != "":
		t.Fatal("prepare did not list the view only")
	case opened != 1 || stopped != 1 || !seenAt.Equal(at):
		t.Fatalf("prepare: view opened %d, stopped %d, at %s", opened, stopped, seenAt)
	}

	if err := r.svc.RunPitrRestore(ctx, nopLog{}, *p); err != nil {
		t.Fatal(err)
	}
	if got := calls(view); got != "backup-list --json\nbackup-fetch view_1" {
		t.Fatalf("restore read from the view: %q", got)
	}
	if got := calls(live); strings.Contains(got, "backup-") {
		t.Fatalf("restore read the live storage: %q", got)
	}
	if opened != 2 || stopped != 2 {
		t.Fatalf("restore: view opened %d, stopped %d", opened, stopped)
	}
	row, err := r.st.Q.GetPgPitr(ctx, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	ranges := parseRanges(row.Abandoned)
	if len(ranges) != 1 || !ranges[0].From.Equal(replayed) {
		t.Fatalf("abandoned history %+v, want from the end of recovery %s", ranges, replayed)
	}

	r.svc.replayEnd = func(context.Context, *client.Client, db.PgInstance) (time.Time, error) {
		return time.Time{}, errors.New("no transaction was replayed")
	}
	if err := r.svc.RunPitrRestore(ctx, nopLog{}, *p); err != nil {
		t.Fatal(err)
	}
	_, _ = calls(view), calls(live)
	if row, err = r.st.Q.GetPgPitr(ctx, "pg1"); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if ranges = parseRanges(row.Abandoned); len(ranges) != 2 || !ranges[1].From.Equal(base) {
		t.Fatalf("unknown end of recovery: abandoned %+v, want from the base backup %s", ranges, base)
	}

	if err := r.restoreInPlace(); err != nil {
		t.Fatal(err)
	}
	if got := calls(live); got != "backup-list --json\nbackup-fetch live_1" {
		t.Fatalf("plain restore: %q", got)
	}
	if calls(view) != "" || opened != 3 || stopped != 3 {
		t.Fatalf("plain restore opened the view (%d)", opened)
	}

	if err := os.WriteFile(live, []byte("#!/bin/sh\n[ \"$1\" = backup-list ] && echo '[]'\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, err = r.svc.PreparePitrRestore(ctx, "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy"})
	field("archive hidden from the live storage", err, "time")
	if p, _, err := r.svc.PreparePitrRestore(ctx, "pg1", PgPitrRestoreInput{Mode: "new", Name: "copy", At: &at}); err != nil || p.At == nil {
		t.Fatalf("the view still restores: %v", err)
	}
}
