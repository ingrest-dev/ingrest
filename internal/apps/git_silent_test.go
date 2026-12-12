package apps

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func silentSSH(t *testing.T) (string, func()) {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	drop := func() {
		_ = l.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
		conns = nil
	}
	t.Cleanup(drop)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	return l.Addr().String(), drop
}

func deployKey(t *testing.T) []byte {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func TestGitFollowsContextOnSilentServer(t *testing.T) {
	base := t.TempDir()
	t.Cleanup(checkouts.Wait)
	addr, drop := silentSSH(t)
	src := AppSource{URL: fmt.Sprintf("ssh://git@%s/vm/app.git", addr), Branch: "main", Auth: "key", Trigger: "branch"}
	cred := &Credentials{PrivateKey: deployKey(t)}
	dir := filepath.Join(base, "w")
	for name, op := range map[string]func(context.Context) error{
		"refs": func(ctx context.Context) error {
			_, err := ListRefs(ctx, src, cred)
			return err
		},
		"clone": func(ctx context.Context) error {
			_, err := Checkout(ctx, dir, src, "main", cred, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- op(ctx) }()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "did not answer") {
					t.Fatalf("%T %v", err, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("git ignores the context")
			}
		})
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a clone that gave up left its dir: %v", err)
	}
	drop()
	checkouts.Wait()
	left, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("an abandoned clone left %v", left)
	}
}

func TestCheckoutTouchesOnlyItsDir(t *testing.T) {
	repo := gitRepo(t, func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	})
	src := AppSource{URL: "file://" + repo, Auth: "none"}
	base := t.TempDir()
	only := func(step string, want ...string) {
		t.Helper()
		checkouts.Wait()
		entries, err := os.ReadDir(base)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %v in the parent, want %v", step, got, want)
		}
	}
	if _, err := Checkout(t.Context(), filepath.Join(base, "missing"), src, "nope", &Credentials{}, nil); !errors.Is(err, errRefNotFound) {
		t.Fatalf("missing ref: %v", err)
	}
	only("missing ref")
	if err := os.Mkdir(filepath.Join(base, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := Checkout(t.Context(), filepath.Join(base, "empty"), src, "main", &Credentials{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	only("into an empty dir", "empty")
	if b, err := os.ReadFile(filepath.Join(base, "empty", "a.txt")); err != nil || string(b) != "a" || c.SHA == "" {
		t.Fatalf("checkout content %q %v %+v", b, err, c)
	}
	if _, err := os.Stat(filepath.Join(base, "empty", ".git")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf(".git kept: %v", err)
	}
	if _, err := Checkout(t.Context(), filepath.Join(base, "empty"), src, "main", &Credentials{}, nil); err == nil {
		t.Fatal("a checkout replaced a filled dir")
	}
	only("over a filled dir", "empty")
	if _, err := Checkout(t.Context(), filepath.Join(base, "new", "w"), src, "main", &Credentials{}, nil); err != nil {
		t.Fatal(err)
	}
	only("into a new dir", "empty", "new")
}

func TestOwnedHandsOffOrDropsEveryResult(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 500 {
		var drops atomic.Int32
		got, err := owned(t.Context(), &wg, func() (int, error) { return i, nil }, func() { drops.Add(1) })
		wg.Wait()
		if err != nil || got != i || drops.Load() != 0 {
			t.Fatalf("fast work %d: got %d %v, drops %d", i, got, err, drops.Load())
		}
	}
	for _, fail := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		release := make(chan struct{})
		var drops atomic.Int32
		returned := make(chan error, 1)
		go func() {
			_, err := owned(ctx, &wg, func() (int, error) {
				<-release
				if fail {
					return 0, errors.New("boom")
				}
				return 1, nil
			}, func() { drops.Add(1) })
			returned <- err
		}()
		cancel()
		if err := <-returned; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned work returned %v", err)
		}
		close(release)
		wg.Wait()
		if drops.Load() != 1 {
			t.Fatalf("abandoned work (fail %v) dropped %d times", fail, drops.Load())
		}
	}
	for i := range 500 {
		ctx, cancel := context.WithCancel(t.Context())
		var drops atomic.Int32
		_, err := owned(ctx, &wg, func() (int, error) {
			if i%2 == 0 {
				cancel()
			}
			return 1, nil
		}, func() { drops.Add(1) })
		cancel()
		wg.Wait()
		if (err == nil) == (drops.Load() == 1) || drops.Load() > 1 {
			t.Fatalf("race %d: err %v, drops %d", i, err, drops.Load())
		}
	}
}
