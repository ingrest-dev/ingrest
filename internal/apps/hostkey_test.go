package apps

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type sshGitServer struct {
	ctx  context.Context
	url  string
	repo string
	cfg  atomic.Pointer[ssh.ServerConfig]
}

func newSSHGitServer(t *testing.T, repo string) *sshGitServer {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	g := &sshGitServer{ctx: t.Context(), url: "ssh://git@" + ln.Addr().String() + "/repo.git", repo: repo}
	g.rotate(t)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go g.serve(c, g.cfg.Load())
		}
	}()
	return g
}

func (g *sshGitServer) rotate(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(signer)
	g.cfg.Store(cfg)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

func (g *sshGitServer) serve(c net.Conn, cfg *ssh.ServerConfig) {
	defer func() { _ = c.Close() }()
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		go g.session(ch, creqs)
	}
}

func (g *sshGitServer) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer func() { _ = ch.Close() }()
	for req := range reqs {
		if req.Type != "exec" {
			_ = req.Reply(false, nil)
			continue
		}
		_ = req.Reply(true, nil)
		cmd := exec.CommandContext(g.ctx, "git", "upload-pack", g.repo)
		cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
		in, err := cmd.StdinPipe()
		if err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(in, ch)
			_ = in.Close()
		}()
		code := uint32(0)
		if err := cmd.Run(); err != nil {
			code = 1
		}
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
		return
	}
}

func TestHostKeyPinSequence(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo, _ := testRepo(t)
	srv := newSSHGitServer(t, repo)
	first := srv.rotate(t)
	r := newDeployRig(t, func(sp *AppSpec) {
		sp.Source = AppSource{URL: srv.url, Auth: "key", Root: "missing"}
	})
	ctx := t.Context()
	build := func(step string) *jobs.Job {
		t.Helper()
		rel, err := r.svc.NewRelease(ctx, r.app.ID, ReleaseRequest{Trigger: "manual", Actor: "t"})
		if err != nil {
			t.Fatal(err)
		}
		job, err := r.svc.submitDeploy(ctx, r.app.ID, rel.ID, "t")
		if err != nil {
			t.Fatal(err)
		}
		j := r.wait(t, job)
		r.invariants(t, step)
		return j
	}
	pinned := func(step, want string) {
		t.Helper()
		if got := r.row(t).HostKey; got != want {
			t.Fatalf("%s: pinned %q, want %q", step, got, want)
		}
	}
	if _, err := r.svc.deps.Store.DB.ExecContext(ctx, `CREATE TRIGGER pin_fails BEFORE UPDATE OF host_key ON apps BEGIN SELECT RAISE(ABORT, 'disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	j := build("store fails")
	if j.Status != jobs.StatusFailed || !strings.Contains(j.Error, "host key could not be pinned") || !strings.Contains(j.Error, "disk is full") {
		t.Fatalf("store fails: %s %q", j.Status, j.Error)
	}
	pinned("store fails", "")
	if _, err := r.svc.deps.Store.DB.ExecContext(ctx, `DROP TRIGGER pin_fails`); err != nil {
		t.Fatal(err)
	}
	j = build("store works")
	if !strings.Contains(j.Error, "directory missing was not found") {
		t.Fatalf("store works: %s %q", j.Status, j.Error)
	}
	pinned("store works", first)
	j = build("same key")
	if !strings.Contains(j.Error, "directory missing was not found") {
		t.Fatalf("same key: %s %q", j.Status, j.Error)
	}
	pinned("same key", first)
	srv.rotate(t)
	j = build("key changed")
	if !strings.Contains(j.Error, errHostKeyChanged.Error()) {
		t.Fatalf("key changed: %s %q", j.Status, j.Error)
	}
	pinned("key changed", first)
}

func TestHostKeySurvivesFormSaves(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	key, _, err := svc.CreateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.Create(ctx, AppInput{Name: "shop", Spec: validSpec(), KeyID: key})
	if err != nil {
		t.Fatal(err)
	}
	row := func() db.App {
		t.Helper()
		r, err := svc.row(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	pinned := func(step, want string) {
		t.Helper()
		if got := row().HostKey; got != want {
			t.Fatalf("%s: host key %q, want %q", step, got, want)
		}
	}
	pin := func(k string) {
		t.Helper()
		if err := svc.deps.Store.Q.PinAppHostKey(ctx, db.PinAppHostKeyParams{HostKey: k, ID: a.ID}); err != nil {
			t.Fatal(err)
		}
	}
	save := func(step string, in AppInput) {
		t.Helper()
		if _, err := svc.Update(ctx, a.ID, in); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}

	opened := row()
	pin("ssh-ed25519 first")
	pinned("deploy pins", "ssh-ed25519 first")
	if after := row(); !after.UpdatedAt.Equal(opened.UpdatedAt) {
		t.Fatal("a pin moved updated_at: open forms would turn stale")
	}
	stale := opened
	if _, err := svc.deps.Store.Q.UpdateApp(ctx, db.UpdateAppParams{Spec: stale.Spec, Env: stale.Env, Token: stale.Token, KeyID: stale.KeyID, UpdatedAt: nextStamp(stale.UpdatedAt), ID: a.ID, Base: stale.UpdatedAt}); err != nil {
		t.Fatal(err)
	}
	pinned("a save built from a read before the pin", "ssh-ed25519 first")

	base := row().UpdatedAt
	save("form save", AppInput{Spec: validSpec(), Base: &base})
	pinned("form save", "ssh-ed25519 first")
	pin("ssh-ed25519 other")
	pinned("a second pin does not replace the key", "ssh-ed25519 first")

	save("trust a new key", AppInput{Spec: validSpec(), HostKey: " ssh-ed25519 new "})
	pinned("trust a new key", "ssh-ed25519 new")

	moved := validSpec()
	moved.Source.URL = "git@github.com:acme/other.git"
	save("new source", AppInput{Spec: moved})
	pinned("new source", "")
	pin("ssh-ed25519 moved")
	pinned("pin after the move", "ssh-ed25519 moved")
	save("unchanged source", AppInput{Spec: moved})
	pinned("unchanged source", "ssh-ed25519 moved")
}
