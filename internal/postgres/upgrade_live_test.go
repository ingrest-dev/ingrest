package postgres

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestUpgradeHelperFromOldImageLive(t *testing.T) {
	old := os.Getenv("INGREST_TEST_PG_UPGRADE")
	if old == "" {
		t.Skip("set INGREST_TEST_PG_UPGRADE to an older postgres image (major 15-18, any Alpine); needs local Docker")
	}
	major := 0
	if _, err := fmt.Sscanf(ImageVersion(old), "%d", &major); err != nil || major < 15 || major >= DefaultMajor() {
		t.Fatalf("image %s: major %d", old, major)
	}
	name := fmt.Sprintf("zzup%d", time.Now().UnixNano()%1e6)
	vol, work, box := ContainerName(name), ContainerName(name)+".next", "zz-"+name
	cleanup := func() {
		_ = exec.CommandContext(context.Background(), "docker", "rm", "-fv", box, box+"-new").Run()
		_ = exec.CommandContext(context.Background(), "docker", "volume", "rm", vol, work).Run()
	}
	cleanup()
	t.Cleanup(cleanup)
	docker(t, "volume", "create", vol)
	docker(t, "volume", "create", work)
	docker(t, "run", "-d", "--name", box, "-e", "POSTGRES_USER=app", "-e", "POSTGRES_PASSWORD=p", "-e", "LANG=C.UTF-8",
		"-e", "POSTGRES_INITDB_ARGS=--encoding=UTF8 --locale-provider=icu --icu-locale=und", "-v", vol+":"+dataTarget(major), old)
	psql := func(c, database, sql string) string {
		t.Helper()
		var out string
		for range 60 {
			o, err := exec.CommandContext(t.Context(), "docker", "exec", c, "psql", "-U", "app", "-d", database, "-v", "ON_ERROR_STOP=1", "-tAc", sql).Output()
			out = strings.TrimSpace(string(o))
			if err == nil {
				return out
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("%s on %s: %s", sql, c, out)
		return ""
	}
	psql(box, "postgres", "CREATE DATABASE shop")
	psql(box, "postgres", "ALTER SYSTEM SET max_locks_per_transaction = 100")
	psql(box, "shop", "CREATE EXTENSION pg_trgm; CREATE TABLE items (id int PRIMARY KEY, title text); INSERT INTO items SELECT g, 'item ' || g FROM generate_series(1, 1000) g; CREATE INDEX ON items USING gin (title gin_trgm_ops)")
	conf := "shared_buffers = '64MB'\nshared_preload_libraries = 'pg_stat_statements'\njit = on\njit_above_cost = 0\n"
	if major == 18 {
		conf += "io_workers = 4\n"
	}
	docker(t, "exec", box, "sh", "-c", "printf \"$1\" >>\"$PGDATA/postgresql.conf\"", "sh", conf)
	docker(t, "stop", "-t", "30", box)

	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	image, _ := CurrentImage(DefaultMajor())
	if err := pull(ctx, cli, image, nopLog{}); err != nil {
		t.Fatal(err)
	}
	logf := &captureLog{}
	s := &Service{}
	r := db.PgInstance{ID: "zz", Name: name, Username: "app", Image: old, Major: int64(major)}
	if err := s.runUpgradeHelper(ctx, cli, r, image, DefaultMajor(), work, logf); err != nil {
		t.Fatalf("%v\n%s", err, logf.String())
	}
	if major == 18 {
		saved := dataTarget(DefaultMajor()) + "/" + pgdataRel(DefaultMajor()) + "/postgresql.conf.pg18"
		if got := docker(t, "run", "--rm", "--entrypoint", "stat", "-v", work+":"+dataTarget(DefaultMajor()), image, "-c", "%U", saved); got != "postgres" {
			t.Fatalf("postgresql.conf.pg18 owner %s", got)
		}
	}
	docker(t, "run", "-d", "--name", box+"-new", "-e", "LANG=C.UTF-8", "-v", work+":"+dataTarget(DefaultMajor()), image)
	if got := psql(box+"-new", "shop", "SELECT current_setting('server_version_num')::int / 10000"); got != fmt.Sprint(DefaultMajor()) {
		t.Fatalf("server major %s", got)
	}
	if got := psql(box+"-new", "shop", "SELECT count(*) FROM items WHERE title % 'item 77'"); got == "0" {
		t.Fatal("trigram search finds nothing")
	}
	want := "100"
	if crossesInto19(major, DefaultMajor()) {
		want = "200"
	}
	if got := psql(box+"-new", "shop", "SHOW max_locks_per_transaction"); got != want {
		t.Fatalf("max_locks_per_transaction %s, want %s", got, want)
	}
	if got := psql(box+"-new", "shop", "SELECT current_setting('shared_buffers') || ' ' || current_setting('shared_preload_libraries')"); got != "64MB pg_stat_statements" {
		t.Fatalf("postgresql.conf not carried over: %s\n%s", got, logf.String())
	}
	if major == 18 {
		if !strings.Contains(logf.String(), "of postgresql.conf, it is removed: io_workers = 4") {
			t.Fatalf("io_workers not reported:\n%s", logf.String())
		}
	}
}

type captureLog struct{ bytes.Buffer }

func (c *captureLog) Logf(format string, a ...any) { fmt.Fprintf(&c.Buffer, format+"\n", a...) }
