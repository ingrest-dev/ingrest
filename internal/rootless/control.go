package rootless

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	stoppedKey  = "rootless.stopped"
	controlWait = 30 * time.Second
)

func (r *Rootless) stopped(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	_, err := store.LoadJSON(ctx, r.st.Q, stoppedKey, &out)
	return out, err
}

func (r *Rootless) saveStopped(ctx context.Context, list map[string]string) error {
	if len(list) == 0 {
		return r.st.Q.DeleteSetting(ctx, stoppedKey)
	}
	return store.SaveJSON(ctx, r.st.Q, stoppedKey, list)
}

func (r *Rootless) keptStopped(ctx context.Context, user string) bool {
	list, err := r.stopped(ctx)
	if err != nil {
		return false
	}
	boot, ok := list[user]
	return ok && boot == r.boot()
}

func (r *Rootless) markStopped(ctx context.Context, user string, on bool) error {
	list, err := r.stopped(ctx)
	if err != nil {
		return err
	}
	if on {
		list[user] = r.boot()
	} else {
		delete(list, user)
	}
	return r.saveStopped(ctx, list)
}

func (r *Rootless) Control(ctx context.Context, user, action string) error {
	if err := r.lock(ctx); err != nil {
		return err
	}
	defer r.unlock()
	rows, err := r.st.Q.ListRootlessUsers(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(rows, func(row db.RootlessUser) bool { return row.Username == user }) {
		return fmt.Errorf("%w: %s", ErrNotFound, user)
	}
	acc, err := lookupAccount(user)
	if err != nil {
		return err
	}
	if err := r.markStopped(ctx, user, action == "stop"); err != nil {
		return err
	}
	return r.daemon(ctx, acc, action)
}

func controlDaemon(ctx context.Context, acc *Account, action string) error {
	if action == "stop" {
		return run(ctx, "systemctl", append(acc.scope(), "stop", "docker.service")...)
	}
	_ = run(ctx, "systemctl", append(acc.scope(), "reset-failed", "docker.service")...)
	if err := run(ctx, "systemctl", append(acc.scope(), action, "docker.service")...); err != nil {
		return err
	}
	socket := engine.UserSocket(int(acc.UID))
	return waitFor(ctx, func() bool { return alive(ctx, socket) }, socket, controlWait)
}
