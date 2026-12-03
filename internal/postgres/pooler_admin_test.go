package postgres

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestKeptAdminSequence(t *testing.T) {
	addr := os.Getenv("INGREST_TEST_PG")
	if addr == "" {
		t.Skip("set INGREST_TEST_PG to host:port of a throwaway server, user and password postgres")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	dials := 0
	s.dialAdmin = func(ctx context.Context, _ db.PgInstance, p db.PgPooler, pw string) (*pgx.Conn, error) {
		dials++
		return pgx.Connect(ctx, connString(host, int(p.Port), "postgres", pw, "postgres", "disable"))
	}
	n, _ := strconv.Atoi(port)
	r, p := db.PgInstance{ID: "i1", Name: "main"}, db.PgPooler{InstanceID: "i1", Port: int64(n)}
	ctx := t.Context()
	var pid uint32
	ping := func(ctx context.Context, conn *pgx.Conn) error {
		pid = conn.PgConn().PID()
		var one int
		return conn.QueryRow(ctx, "SELECT 1").Scan(&one)
	}
	step := func(name string, pw string, fn func(context.Context, *pgx.Conn) error, wantErr bool, wantDials int) uint32 {
		t.Helper()
		err := s.adminQuery(ctx, r, p, pw, fn)
		if (err != nil) != wantErr || dials != wantDials {
			t.Fatalf("%s: err %v, %d dials; want error %v, %d dials", name, err, dials, wantErr, wantDials)
		}
		return pid
	}
	first := step("first", "postgres", ping, false, 1)
	if again := step("kept", "postgres", ping, false, 1); again != first {
		t.Fatalf("kept connection changed: %d -> %d", first, again)
	}
	other, err := pgx.Connect(ctx, connString(host, n, "postgres", "postgres", "postgres", "disable"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeConn(other)
	if _, err := other.Exec(ctx, "SELECT pg_terminate_backend($1)", first); err != nil {
		t.Fatal(err)
	}
	if fresh := step("server closed it", "postgres", ping, false, 2); fresh == first {
		t.Fatal("dead connection reused")
	}
	bad := func(ctx context.Context, conn *pgx.Conn) error { return errors.New("broken") }
	step("failing query retried once", "postgres", bad, true, 3)
	step("after failure", "postgres", ping, false, 4)
	step("password changed", "wrong", ping, true, 5)
	step("back", "postgres", ping, false, 6)
	s.dropAdmin(r.ID)
	step("after drop", "postgres", ping, false, 7)
	step("kept again", "postgres", ping, false, 7)
	var held *pgx.Conn
	dropped := make(chan struct{})
	dropDuring := func(ctx context.Context, conn *pgx.Conn) error {
		held = conn
		go func() { s.dropAdmin(r.ID); close(dropped) }()
		for {
			if _, ok := s.admins.Load(r.ID); !ok {
				return nil
			}
			time.Sleep(time.Millisecond)
		}
	}
	step("dropped during a query", "postgres", dropDuring, false, 7)
	<-dropped
	if !held.IsClosed() {
		t.Fatal("orphaned admin connection stays open")
	}
	step("after orphan", "postgres", ping, false, 8)
}
