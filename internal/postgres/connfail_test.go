package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestConnFailure(t *testing.T) {
	refused := errors.New("dial tcp 127.0.0.1:5432: connection refused")
	gone := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "3D000", Message: `database "x" does not exist`})
	auth := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "28P01", Message: "password authentication failed"})
	starting := fmt.Errorf("connect: %w", &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"})
	for _, c := range []struct {
		name     string
		err      error
		state    error
		wrap     func(error) error
		status   int
		location string
		missing  bool
	}{
		{name: "default db gone", err: gone, state: ErrStopped, status: http.StatusBadGateway},
		{name: "default db gone via with", err: gone, wrap: func(e error) error { return missingDB(e, "") }, status: http.StatusBadGateway},
		{name: "named db gone", err: gone, wrap: func(e error) error { return missingDB(e, "x") }, status: http.StatusNotFound, missing: true},
		{name: "maintenance db gone", err: gone, wrap: func(e error) error { return maintenanceDB(e, "x") }, status: http.StatusUnprocessableEntity, location: "body.dbname"},
		{name: "auth", err: auth, state: ErrStopped, status: http.StatusBadGateway},
		{name: "auth via with", err: auth, wrap: func(e error) error { return missingDB(e, "x") }, status: http.StatusBadGateway},
		{name: "refused", err: refused, status: http.StatusBadGateway},
		{name: "refused stopped", err: refused, state: ErrStopped, status: http.StatusConflict},
		{name: "refused during a job", err: refused, state: ErrJobActive, status: http.StatusConflict},
		{name: "starting during a job", err: starting, state: ErrJobActive, status: http.StatusConflict},
		{name: "starting", err: starting, status: http.StatusBadGateway},
		{name: "refused stopped via with", err: refused, state: ErrStopped, wrap: func(e error) error { return missingDB(e, "x") }, status: http.StatusConflict},
	} {
		probes := 0
		err := connFailure(c.err, func() error { probes++; return c.state })
		if c.wrap != nil {
			err = c.wrap(err)
		}
		if probes != 0 {
			t.Errorf("%s: probed before the API asked", c.name)
		}
		if pe, pg := errors.AsType[*pgconn.PgError](c.err); pg && !errors.Is(err, pe) || !pg && !errors.Is(err, c.err) {
			t.Errorf("%s: %v lost the cause", c.name, err)
		}
		if errors.Is(err, ErrMissing) != c.missing {
			t.Errorf("%s: missing = %v, want %v", c.name, !c.missing, c.missing)
		}
		if errors.Is(err, ErrStopped) {
			t.Errorf("%s: job error reads as stopped", c.name)
		}
		var ae *api.Error
		if !errors.As(apiErr(err), &ae) || ae.Status != c.status {
			t.Errorf("%s: %v, want %d", c.name, ae, c.status)
			continue
		}
		if c.location != "" && (len(ae.Errors) != 1 || ae.Errors[0].Location != c.location) {
			t.Errorf("%s: errors %v, want location %s", c.name, ae.Errors, c.location)
		}
		if pe, pg := errors.AsType[*pgconn.PgError](c.err); pg && pe.Code != "57P03" && probes != 0 {
			t.Errorf("%s: probed the container after the server answered", c.name)
		}
	}
}

func TestConnStateDuringAJob(t *testing.T) {
	start, _, row := pauseRig(t)
	s := start()
	docker := newDockerFake(t)
	s.deps.Engines = dockerEngines{d: docker}
	box := &fakeBox{name: ContainerName(row.Name), running: true}
	docker.mu.Lock()
	docker.boxes[box.name] = box
	docker.mu.Unlock()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	row.Port = int64(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	if row.Password, err = s.deps.Box.Seal([]byte("pw"), "pg-instance:"+row.ID); err != nil {
		t.Fatal(err)
	}
	status := func(r db.PgInstance) (int, string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		_, err := s.connect(ctx, r, "")
		cancel()
		var ae *api.Error
		if !errors.As(apiErr(err), &ae) {
			t.Fatalf("%v is no API error", err)
		}
		return ae.Status, ae.Detail
	}
	if st, _ := status(row); st != http.StatusBadGateway {
		t.Fatalf("no job: %d, want 502", st)
	}
	release, ok := s.runner.TryHold("pg:" + row.ID)
	if !ok {
		t.Fatal("no hold")
	}
	if st, detail := status(row); st != http.StatusConflict || detail != ErrJobActive.Error() {
		t.Fatalf("while a job holds the instance: %d %q, want 409 %q", st, detail, ErrJobActive)
	}
	ext := row
	ext.Kind = KindExternal
	if st, _ := status(ext); st != http.StatusBadGateway {
		t.Fatalf("external server down while a job runs: %d, want 502", st)
	}
	docker.mu.Lock()
	box.running = false
	docker.mu.Unlock()
	if st, detail := status(row); st != http.StatusConflict || detail != ErrStopped.Error() {
		t.Fatalf("container stopped while a job runs: %d %q, want 409 %q", st, detail, ErrStopped)
	}
	docker.mu.Lock()
	box.running = true
	docker.mu.Unlock()
	release()
	if st, _ := status(row); st != http.StatusBadGateway {
		t.Fatalf("job done: %d, want 502", st)
	}
}

func TestConnectionLostMidQuery(t *testing.T) {
	start, _, row := pauseRig(t)
	s := start()
	docker := newDockerFake(t)
	s.deps.Engines = dockerEngines{d: docker}
	box := &fakeBox{name: ContainerName(row.Name), running: true}
	docker.mu.Lock()
	docker.boxes[box.name] = box
	docker.mu.Unlock()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var sqlErrors atomic.Bool
	var fatal atomic.Pointer[string]
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer nc.Close()
				be := pgproto3.NewBackend(nc, nc)
				if _, err := be.ReceiveStartupMessage(); err != nil {
					return
				}
				be.Send(&pgproto3.AuthenticationOk{})
				be.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
				be.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
				be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				if be.Flush() != nil {
					return
				}
				for {
					msg, err := be.Receive()
					if err != nil {
						return
					}
					if q, ok := msg.(*pgproto3.Query); ok && strings.Contains(q.String, "search_path") {
						if strings.Contains(q.String, "reset_val") {
							be.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("reset_val"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1}}})
							be.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(`"$user", public`)}})
						}
						be.Send(&pgproto3.CommandComplete{CommandTag: []byte("SET")})
						be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
						if be.Flush() != nil {
							return
						}
						continue
					}
					if code := fatal.Load(); code != nil {
						if _, ok := msg.(*pgproto3.Query); ok {
							be.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: *code, Message: "terminating connection"})
							_ = be.Flush()
							return
						}
						continue
					}
					if !sqlErrors.Load() {
						return
					}
					switch msg.(type) {
					case *pgproto3.Query:
						be.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42601", Message: "syntax"})
						be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
						if be.Flush() != nil {
							return
						}
					case *pgproto3.Parse:
						be.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42601", Message: "syntax"})
					case *pgproto3.Sync:
						be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
						if be.Flush() != nil {
							return
						}
					}
				}
			}()
		}
	}()
	row.Port = int64(ln.Addr().(*net.TCPAddr).Port)
	row.Sslmode = "disable"
	if row.Password, err = s.deps.Box.Seal([]byte("pw"), "pg-instance:"+row.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deps.Store.DB.ExecContext(t.Context(), "UPDATE pg_instances SET port = ?, password = ?, sslmode = ? WHERE id = ?", row.Port, row.Password, row.Sslmode, row.ID); err != nil {
		t.Fatal(err)
	}
	inRow := func() error {
		return s.withRow(t.Context(), row, "", func(conn *pgx.Conn) error {
			_, err := conn.Exec(t.Context(), "SELECT 1")
			return sqlErr(err)
		})
	}
	console := func() error {
		_, err := s.Execute(t.Context(), row.ID, "postgres", PgExecInput{SQL: "SELECT 1", Timeout: 5})
		return err
	}
	lost, stopped := "connection lost", ErrStopped.Error()
	check := func(step string, wantStatus int, wantCode, wantDetail string) {
		t.Helper()
		for _, c := range []struct {
			name string
			call func() error
			code string
		}{{"withRow", inRow, wantCode}, {"console", console, wantCode}} {
			code := c.code
			if code == "sql" && c.name == "console" {
				code = "sql_failed"
			}
			status := wantStatus
			if code == "sql_failed" {
				status = http.StatusConflict
			}
			var ae *api.Error
			if !errors.As(apiErr(c.call()), &ae) {
				t.Fatalf("%s, %s: no API error", step, c.name)
			}
			if ae.Status != status || ae.Code != code || !strings.HasPrefix(ae.Detail, wantDetail) {
				t.Fatalf("%s, %s: %d %s %q, want %d %s %q", step, c.name, ae.Status, ae.Code, ae.Detail, status, code, wantDetail)
			}
		}
	}
	check("server hangs up mid-query", http.StatusBadGateway, "unreachable", lost)
	docker.mu.Lock()
	box.running = false
	docker.mu.Unlock()
	check("container stopped", http.StatusConflict, "conflict", stopped)
	sqlErrors.Store(true)
	check("SQL error on a live connection", http.StatusBadRequest, "sql", "")
	code := "25P03"
	fatal.Store(&code)
	check("FATAL 25P03 closes the connection", http.StatusBadRequest, "sql", "")
	code2 := "57P01"
	fatal.Store(&code2)
	check("FATAL 57P01 closes the connection", http.StatusConflict, "conflict", stopped)
	fatal.Store(nil)
	sqlErrors.Store(false)
	var ae *api.Error
	if !errors.As(apiErr(console()), &ae) || !strings.Contains(ae.Detail, stopped+"; connection lost: ") {
		t.Fatalf("stopped and lost: %+v, want both in the detail", ae)
	}
	partial := &ConnError{Err: &ExecError{Msg: "unexpected EOF; finished before it: CREATE TABLE"}, Lost: true, probe: func() error { return ErrJobActive }}
	if !errors.As(apiErr(partial), &ae) || ae.Status != http.StatusConflict || !strings.Contains(ae.Detail, ErrJobActive.Error()) || !strings.Contains(ae.Detail, "finished before it: CREATE TABLE") {
		t.Fatalf("job and partial script: %+v, want both in the detail", ae)
	}
}
