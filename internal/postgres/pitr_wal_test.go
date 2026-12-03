package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestPitrWalSettingsFollowEdits(t *testing.T) {
	r := newSwapRig(t, 17)
	r.svc.deps.Storage = func(context.Context, string, string) (*WalgStorage, error) { return &WalgStorage{Name: "s"}, nil }
	ctx := t.Context()
	if v, err := r.svc.Pitr(ctx, "pg1"); err != nil || v.Compression != "zstd" || v.ArchiveTimeout != 60 {
		t.Fatalf("defaults before saving: %+v %v", v, err)
	}
	base := PgPitrInput{Enabled: true, Storage: "a", Schedule: "@daily", KeepFull: 3}
	with := func(c string, sec int) PgPitrInput {
		in := base
		in.Compression, in.ArchiveTimeout = c, sec
		return in
	}
	steps := []struct {
		name     string
		in       PgPitrInput
		field    string
		wantComp string
		wantSec  int
	}{
		{"first save takes the new defaults", with("", 0), "", "zstd", 60},
		{"interval only", with("", 300), "", "zstd", 300},
		{"omitted fields keep the stored ones", with("", 0), "", "zstd", 300},
		{"compression only", with("lz4", 0), "", "lz4", 300},
		{"too short", with("", 10), "archive_timeout", "lz4", 300},
		{"too long", with("", 3601), "archive_timeout", "lz4", 300},
		{"unknown method", with("gzip", 0), "compression", "lz4", 300},
		{"bounds", with("zstd", 30), "", "zstd", 30},
		{"upper bound", with("", 3600), "", "zstd", 3600},
		{"turned off keeps them", PgPitrInput{Storage: "a"}, "", "zstd", 3600},
	}
	for _, s := range steps {
		_, err := r.svc.SetPitr(ctx, "pg1", s.in)
		var fe *fielderr.Error
		switch {
		case s.field != "" && (!errors.As(err, &fe) || fe.Field != s.field):
			t.Fatalf("%s: %v", s.name, err)
		case s.field == "" && err != nil:
			t.Fatalf("%s: %v", s.name, err)
		}
		v, err := r.svc.Pitr(ctx, "pg1")
		if err != nil || v.Compression != s.wantComp || v.ArchiveTimeout != s.wantSec {
			t.Fatalf("%s: %+v %v", s.name, v, err)
		}
		p, err := r.svc.pitrRow(ctx, "pg1")
		if err != nil {
			t.Fatal(err)
		}
		env := walgEnv("/tmp", "WALG_FILE_PREFIX=/x", "k", "pw", db.PgInstance{}, p)
		if !slices.Contains(env, "WALG_COMPRESSION_METHOD="+s.wantComp) {
			t.Fatalf("%s: env %v", s.name, env)
		}
	}
	if !slices.Contains(walgEnv("", "", "", "", db.PgInstance{}, db.PgPitr{}), "WALG_COMPRESSION_METHOD=lz4") {
		t.Fatal("a row without a method must stay on lz4")
	}
}

func TestArchiveTimeoutMismatch(t *testing.T) {
	ours := "sh " + pitrMount + "/" + walgScript + " push %p %f"
	cases := []struct {
		name string
		a    *PgArchiver
		want string
	}{
		{"unknown", nil, ""},
		{"same", &PgArchiver{Mode: "on", Command: ours, Timeout: 300}, ""},
		{"differs", &PgArchiver{Mode: "on", Command: ours, Timeout: 60}, "archive_timeout is 60s on the running server, not 300s"},
		{"foreign archiving", &PgArchiver{Mode: "on", Command: "cp %p /x", Timeout: 60}, ""},
		{"archiving off", &PgArchiver{Mode: "off", Command: ours, Timeout: 60}, ""},
	}
	for _, tc := range cases {
		if got := timeoutMismatch(tc.a, 300); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	now := time.Now()
	p := db.PgPitr{Enabled: 1, AppliedEnabled: 1, ArchiveTimeout: 300}
	if got := pitrHealth(p, &PgArchiver{Mode: "on", Command: ours, Timeout: 60}, nil, now, now.Add(time.Hour)); !strings.Contains(got, "archive_timeout") {
		t.Fatalf("health %q", got)
	}
	p.Enabled = 0
	if got := pitrHealth(p, &PgArchiver{Mode: "off", Timeout: 60}, nil, now, now.Add(time.Hour)); got != "" {
		t.Fatalf("health when off %q", got)
	}
}
