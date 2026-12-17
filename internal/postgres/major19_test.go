package postgres

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func runDoubleLocks(t *testing.T, oldMajor, newMajor, content string) (string, string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "postgresql.auto.conf")
	if err := os.WriteFile(f, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.CommandContext(t.Context(), "sh", "-c", doubleLocksScript+`double_locks "$F"`)
	c.Env = []string{"PATH=/usr/bin:/bin", "F=" + f, "OLDMAJOR=" + oldMajor, "NEWMAJOR=" + newMajor}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(got), string(out)
}

func TestDoubleLocks(t *testing.T) {
	conf := "work_mem = '4MB'\n#max_locks_per_transaction = 64\nmax_locks_per_transaction = '200'\n"
	cases := []struct {
		name, from, to, in, want string
		said                     bool
	}{
		{"18 to 19", "18", "19", conf, "work_mem = '4MB'\n#max_locks_per_transaction = 64\nmax_locks_per_transaction = '400'\n", true},
		{"15 to 19", "15", "19", "max_locks_per_transaction = 96 # app\n", "max_locks_per_transaction = '192'\n", true},
		{"17 to 18", "17", "18", conf, conf, false},
		{"19 to 20", "19", "20", conf, conf, false},
		{"unset", "18", "19", "work_mem = '4MB'\n#max_locks_per_transaction = 64\n", "work_mem = '4MB'\n#max_locks_per_transaction = 64\n", false},
	}
	for _, tc := range cases {
		got, out := runDoubleLocks(t, tc.from, tc.to, tc.in)
		if got != tc.want {
			t.Fatalf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if said := strings.Contains(out, "becomes"); said != tc.said {
			t.Fatalf("%s: output %q", tc.name, out)
		}
	}
	once, _ := runDoubleLocks(t, "18", "19", conf)
	if twice, _ := runDoubleLocks(t, "18", "19", once); twice != strings.Replace(once, "'400'", "'800'", 1) {
		t.Fatalf("second run: %q", twice)
	}
}

func TestCrossesInto19(t *testing.T) {
	for _, c := range []struct {
		from, to int
		want     bool
	}{{18, 19, true}, {15, 19, true}, {17, 18, false}, {19, 20, false}, {18, 20, true}} {
		if got := crossesInto19(c.from, c.to); got != c.want {
			t.Fatalf("%d -> %d: %v", c.from, c.to, got)
		}
	}
}

func TestTextCheckApply(t *testing.T) {
	out := &PgMajorCheck{Problems: []string{}, Notes: []string{}}
	(&textCheck{}).apply(out)
	if len(out.Problems)+len(out.Notes) != 0 {
		t.Fatalf("empty check: %+v", out)
	}
	c := textCheck{inetGist: []string{"a: i1", "a: i2", "b: i3", "b: i4", "b: i5", "b: i6"}, textIdx: 3, tsvColumns: []string{"a: public.docs.tsv"}}
	c.apply(out)
	if len(out.Problems) != 1 || !strings.Contains(out.Problems[0], "a: i1, a: i2, b: i3, b: i4, b: i5 and 1 more") {
		t.Fatalf("problems %q", out.Problems)
	}
	if len(out.Notes) != 2 || !strings.Contains(out.Notes[0], "rebuilt after the upgrade (3)") || !strings.Contains(out.Notes[0], "can miss or add rows until the rebuild ends") || !strings.Contains(out.Notes[1], "a: public.docs.tsv") {
		t.Fatalf("notes %q", out.Notes)
	}
}

func TestCheckMajorShowsReplicasAndStandby(t *testing.T) {
	r := newSwapRig(t, 18)
	ctx := t.Context()
	has := func(step, text string, want bool) {
		t.Helper()
		c, err := r.svc.CheckMajor(ctx, "pg1", 19)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		got := slices.ContainsFunc(c.Problems, func(p string) bool { return strings.Contains(p, text) })
		if got != want {
			t.Fatalf("%s: %q in %q = %v", step, text, c.Problems, got)
		}
		if c.From != 18 || c.To != 19 || c.Notes == nil {
			t.Fatalf("%s: %+v", step, c)
		}
	}
	has("no replicas", "replicas follow", false)
	if err := r.st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: "pg1", ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: "ingrest_repl_1728a2089d12", Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	has("replica added", "add them again after the upgrade", true)
	if err := r.svc.RunMajorUpgrade(ctx, nopLog{}, MajorParams{ID: "pg1", Major: 19}); !errors.Is(err, ErrHasReplicas) {
		t.Fatalf("upgrade with a replica: %v", err)
	}
	if err := r.st.Q.DeletePgReplica(ctx, db.DeletePgReplicaParams{InstanceID: "pg1", ID: "r1"}); err != nil {
		t.Fatal(err)
	}
	has("replica removed", "replicas follow", false)
	now := store.Now()
	if err := r.st.Q.InsertPgStandby(ctx, db.InsertPgStandbyParams{InstanceID: "pg1", PrimaryInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", PrimaryLabel: "a", Host: "192.0.2.7", Port: 5432, Role: "ingrest_repl_x", ClientKey: []byte{}, State: standbyStreaming, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	has("standby", "upgrade the primary", true)
}
