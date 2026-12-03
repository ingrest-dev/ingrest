package apps

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func silentSSH(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	return l.Addr().String()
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
	src := AppSource{URL: fmt.Sprintf("ssh://git@%s/vm/app.git", silentSSH(t)), Branch: "main", Auth: "key", Trigger: "branch"}
	cred := &Credentials{PrivateKey: deployKey(t)}
	for name, op := range map[string]func(context.Context) error{
		"refs": func(ctx context.Context) error {
			_, err := ListRefs(ctx, src, cred)
			return err
		},
		"clone": func(ctx context.Context) error {
			_, err := Checkout(ctx, t.TempDir(), src, "main", cred, nil)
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
}
