package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type standbyRig struct {
	*swapRig
	id     string
	ca     keyPair
	copied int
	stream error
}

func newStandbyRig(t *testing.T) *standbyRig {
	r := &standbyRig{swapRig: newSwapRig(t, 18)}
	ctx := t.Context()
	var err error
	if r.ca, err = newCA("main", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.svc.copyBase = func(_ context.Context, _ *client.Client, row db.PgInstance, sb *db.PgStandby, _ Logger) error {
		r.copied++
		dir := r.docker.volume(ContainerName(row.Name), row.ID)
		writeCluster(t, dir, 18)
		auto := "archive_mode = 'on'\narchive_command = 'sh /pitr/walg push %p %f'\nwork_mem = '8MB'\nprimary_conninfo = 'host=old'\nrestore_command = 'x'\n"
		if err := os.WriteFile(filepath.Join(dir, pgdataRel(18), "postgresql.auto.conf"), []byte(auto), 0o600); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, pgdataRel(18), "pg_hba.conf"), []byte("host all all all trust\n"), 0o600)
	}
	r.svc.streamed = func(context.Context, db.PgInstance) error { return r.stream }
	p, err := r.svc.PrepareStandby(ctx, PgStandbyInput{Name: "y", Major: 18, PrimaryInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", PrimaryLabel: "a", Host: "192.0.2.10", Port: 15432})
	if err != nil {
		t.Fatal(err)
	}
	r.id = p.Instance
	if p.Role != replRole(p.Instance) || !strings.Contains(p.CSR, "CERTIFICATE REQUEST") {
		t.Fatalf("%+v", p)
	}
	return r
}

func (r *standbyRig) grant(t *testing.T) PgStandbySeedInput {
	sb, err := r.svc.standbyRow(t.Context(), r.id)
	if err != nil || sb == nil {
		t.Fatal(err)
	}
	csr, _, err := clientCSR(sb.Role)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := signClient(r.ca, csr, sb.Role, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return PgStandbySeedInput{Cert: string(cert), CA: string(r.ca.cert), Host: "192.0.2.10", Port: 15432, Slot: sb.Role, User: "postgres", Password: "primary-pw", DBName: "postgres", Major: 18}
}

func TestStandbySeed(t *testing.T) {
	r := newStandbyRig(t)
	ctx := t.Context()
	if err := r.svc.writable(ctx, r.id); !errors.Is(err, ErrStandby) {
		t.Fatal(err)
	}
	if err := r.svc.RunAction(ctx, nopLog{}, ActionParams{ID: r.id, Action: actionRepair}); !errors.Is(err, ErrStandby) {
		t.Fatalf("repair of an empty standby: %v", err)
	}
	g := r.grant(t)
	bad := g
	bad.Major = 16
	if err := r.svc.SeedStandby(ctx, r.id, bad); err == nil {
		t.Fatal("major mismatch accepted")
	}
	bad = g
	other, _ := newCA("other", time.Now())
	bad.CA = string(other.cert)
	if err := r.svc.SeedStandby(ctx, r.id, bad); err == nil {
		t.Fatal("certificate from another CA accepted")
	}
	if err := r.svc.SeedStandby(ctx, r.id, g); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunStandbySeed(ctx, nopLog{}, r.id); err != nil {
		t.Fatal(err)
	}
	sb, _ := r.svc.standbyRow(ctx, r.id)
	if sb.State != standbyStreaming || r.copied != 1 {
		t.Fatalf("%+v copied %d", sb, r.copied)
	}
	row, _ := r.svc.row(ctx, r.id)
	if pw, err := r.svc.password(row); err != nil || pw != "primary-pw" {
		t.Fatalf("%q %v", pw, err)
	}
	dir := r.docker.volume(ContainerName("y"), r.id)
	auto, _ := os.ReadFile(filepath.Join(dir, pgdataRel(18), "postgresql.auto.conf"))
	for _, gone := range []string{"archive_", "restore_command", "host=old"} {
		if strings.Contains(string(auto), gone) {
			t.Fatalf("%s left in\n%s", gone, auto)
		}
	}
	for _, want := range []string{"work_mem = '8MB'", "primary_slot_name = '" + sb.Role + "'", "sslmode=verify-full", "sslnegotiation=direct", "user=" + sb.Role} {
		if !strings.Contains(string(auto), want) {
			t.Fatalf("%s missing in\n%s", want, auto)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, pgdataRel(18), "standby.signal")); err != nil {
		t.Fatal(err)
	}
	if hba, _ := os.ReadFile(filepath.Join(dir, pgdataRel(18), "pg_hba.conf")); !strings.HasPrefix(string(hba), hbaMarker+"private") {
		t.Fatalf("hba %s", hba)
	}
	box := r.docker.boxes[ContainerName("y")]
	if !slices.ContainsFunc(box.mounts, func(m mount.Mount) bool { return m.Target == tlsMount && m.ReadOnly }) || slices.Contains(box.cmd, "ssl=on") || len(box.bindings["5432/tcp"]) != 1 {
		t.Fatalf("container %+v", box)
	}
	if fi, err := os.Stat(filepath.Join(r.svc.tlsDir(r.id), "client.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("client key %v %v", fi, err)
	}
	v, _ := r.svc.Get(ctx, r.id)
	if v.Standby == nil || v.Standby.State != standbyStreaming || v.Standby.PrimaryLabel != "a" {
		t.Fatalf("view %+v", v.Standby)
	}
	for name, f := range map[string]func() error{
		"database": func() error { _, err := r.svc.CreateDatabase(ctx, r.id, PgDatabaseInput{Name: "app"}); return err },
		"role":     func() error { _, err := r.svc.CreateRole(ctx, r.id, PgRoleInput{Name: "app"}); return err },
		"rotate":   func() error { _, err := r.svc.RotatePassword(ctx, r.id, "postgres"); return err },
		"drop":     func() error { return r.svc.DropRole(ctx, r.id, "app") },
		"pitr":     func() error { _, err := r.svc.SetPitr(ctx, r.id, PgPitrInput{Enabled: true}); return err },
		"pooler":   func() error { _, _, err := r.svc.SavePooler(ctx, r.id, PgPoolerSettings{}); return err },
		"endpoint": func() error { return r.svc.SetEndpoint(ctx, r.id, PgReplEndpointInput{Advertise: "192.0.2.20"}) },
		"replica":  func() error { _, err := r.svc.AddReplica(ctx, r.id, PgReplicaInput{}); return err },
		"access":   func() error { _, err := r.svc.RestoreAccess(ctx, r.id); return err },
		"restore":  func() error { _, _, err := r.svc.PrepareRestore(ctx, r.id, RestoreInput{}, ""); return err },
		"dropdb":   func() error { _, err := r.svc.PrepareDrop(ctx, r.id, "app", false, ""); return err },
	} {
		if err := f(); !errors.Is(err, ErrStandby) {
			t.Errorf("%s on a standby: %v", name, err)
		}
	}
}

func TestStandbySeedFailure(t *testing.T) {
	r := newStandbyRig(t)
	ctx := t.Context()
	if err := r.svc.SeedStandby(ctx, r.id, r.grant(t)); err != nil {
		t.Fatal(err)
	}
	r.stream = errors.New("no stream")
	if err := r.svc.RunStandbySeed(ctx, nopLog{}, r.id); err == nil {
		t.Fatal("seed passed without streaming")
	}
	sb, _ := r.svc.standbyRow(ctx, r.id)
	if sb.State != standbyFailed || !strings.Contains(sb.Error, "no stream") {
		t.Fatalf("%+v", sb)
	}
	r.stream = nil
	if err := r.svc.RunStandbySeed(ctx, nopLog{}, r.id); err != nil {
		t.Fatal(err)
	}
	if sb, _ := r.svc.standbyRow(ctx, r.id); sb.State != standbyStreaming || r.copied != 2 {
		t.Fatalf("reseed %+v %d", sb, r.copied)
	}
}

func TestStandbyConfFilter(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "postgresql.auto.conf"), []byte("# Do not edit\nprimary_slot_name='x'\n  archive_timeout = '60s'\nrecovery_target_time = 'x'\nshared_buffers = '1GB'\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "recovery.signal"), nil, 0o600)
	if err := writeStandbyConf(dir, "host=h user=u", "s", "hba\n"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "postgresql.auto.conf"))
	if string(got) != "# Do not edit\nshared_buffers = '1GB'\nprimary_conninfo = 'host=h user=u'\nprimary_slot_name = 's'\n" {
		t.Fatalf("%q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "recovery.signal")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recovery.signal left")
	}
}

type progressRec struct {
	nopLog
	lines []string
	pct   []int
}

func (p *progressRec) Logf(f string, a ...any) { p.lines = append(p.lines, f) }
func (p *progressRec) Progress(n int)          { p.pct = append(p.pct, n) }

func TestProgressLog(t *testing.T) {
	rec := &progressRec{}
	pl := &progressLog{log: rec}
	_, _ = pl.Write([]byte("pg_basebackup: starting\n1/100 kB (1%), 0/1 tablespace\r5/100 kB (5%), 0/1 tablespace\r12/100 kB (12%)"))
	_, _ = pl.Write([]byte(", 0/1 tablespace\n100/100 kB (100%), 1/1 tablespace\npg_basebackup: base backup completed\n"))
	pl.flush()
	if len(rec.lines) != 4 || !slices.Equal(rec.pct, []int{1, 5, 12, 100}) {
		t.Fatalf("lines %d %v", len(rec.lines), rec.pct)
	}
}

func TestStandbyOfDroppedMajor(t *testing.T) {
	r := newSwapRig(t, 18)
	_, err := r.svc.PrepareStandby(t.Context(), PgStandbyInput{Name: "y", Major: 17, PrimaryInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", PrimaryLabel: "a", Host: "192.0.2.10", Port: 15432})
	if err == nil || !strings.Contains(err.Error(), "upgrade the primary to 18") {
		t.Fatalf("17: %v", err)
	}
	_, err = r.svc.PrepareStandby(t.Context(), PgStandbyInput{Name: "y", Major: 19, PrimaryInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", PrimaryLabel: "a", Host: "192.0.2.10", Port: 15432})
	if err == nil || !strings.Contains(err.Error(), "update the panel here") {
		t.Fatalf("19: %v", err)
	}
}
