package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestInternalError(t *testing.T) {
	for err, want := range map[error]int{
		errors.New("sqlite3: disk I/O error"):              http.StatusInsufficientStorage,
		errors.New("database or disk is full"):             http.StatusInsufficientStorage,
		fmt.Errorf("write state: %w", syscall.ENOSPC):      http.StatusInsufficientStorage,
		errors.New("something else"):                       http.StatusInternalServerError,
		fmt.Errorf("delete: %w", engine.ErrNoRuntime):      http.StatusServiceUnavailable,
		fmt.Errorf("docker: %w", context.DeadlineExceeded): http.StatusServiceUnavailable,
		fmt.Errorf("query: %w", context.DeadlineExceeded):  http.StatusInternalServerError,
	} {
		if got := internalError(err).GetStatus(); got != want {
			t.Errorf("%v: %d", err, got)
		}
	}
}

func TestDockerDownIsUnavailable(t *testing.T) {
	cli, err := client.New(client.WithHost("unix://" + filepath.Join(t.TempDir(), "docker.sock")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cli.Close() }()
	_, err = cli.ContainerList(t.Context(), client.ContainerListOptions{})
	if err == nil {
		t.Fatal("no error from a dead socket")
	}
	if got := internalError(fmt.Errorf("apply: %w", err)).GetStatus(); got != http.StatusServiceUnavailable {
		t.Fatalf("status %d for %v", got, err)
	}
}

func TestConflictAt(t *testing.T) {
	e := ConflictAt("exists", "body.name", "a job named nightly exists")
	if e.Status != http.StatusConflict || e.Code != "exists" || e.Detail != "a job named nightly exists" ||
		len(e.Errors) != 1 || e.Errors[0].Location != "body.name" || e.Errors[0].Message != e.Detail {
		t.Fatalf("got %#v", e)
	}
}
