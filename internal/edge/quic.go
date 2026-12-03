package edge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func (m *Manager) quicKeyPath() string {
	return filepath.Join(m.paths.Certs, defaultCertDir, "quic.key")
}

func (m *Manager) quicKey() (string, error) {
	dir := filepath.Join(m.paths.Certs, defaultCertDir)
	path := m.quicKeyPath()
	if st, err := os.Stat(path); err == nil && st.Size() == 32 {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	key := make([]byte, 32)
	rand.Read(key)
	return path, fsutil.WriteFileAtomic(path, key, 0o600)
}

var (
	baseCaps = []string{"CHOWN", "DAC_OVERRIDE", "KILL", "NET_BIND_SERVICE", "SETGID", "SETUID"}
	bpfCaps  = []string{"BPF", "NET_ADMIN", "PERFMON"}
)

func edgeCaps(bpf bool) []string {
	if bpf {
		return slices.Concat(baseCaps, bpfCaps)
	}
	return slices.Clone(baseCaps)
}

func (m *Manager) probeBPF(ctx context.Context, rt engine.Runtime, image string) error {
	crt, key, err := m.defaultCert()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.paths.Conf, ".quic-probe-*.conf")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, werr := f.WriteString(bpfProbeConf(crt, key))
	if err := errors.Join(werr, f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	spec := m.testSpec(image)
	spec.CapAdd = edgeCaps(true)
	spec.Cmd = []string{"nginx", "-q", "-e", "stderr", "-c", f.Name(), "-g", "daemon on;"}
	rctx, cancel := context.WithTimeout(ctx, runTestWait)
	defer cancel()
	code, out, err := rt.RunOnce(rctx, spec)
	if err != nil {
		return fmt.Errorf("quic_bpf check: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("%w: quic_bpf does not work on this host: %s", ErrInvalid, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) recreate(ctx context.Context, s Settings, b Bundle, meta Meta, save Commit) (string, error) {
	st, rt, _, err := m.current(ctx)
	if err != nil {
		return "", err
	}
	t := s.tuning()
	if t.QUICBPF {
		if err := m.probeBPF(ctx, rt, st.Image); err != nil {
			return "", err
		}
	}
	sg, err := m.stage(ctx, s, b, rt, st.Image, false)
	if err != nil {
		return "", err
	}
	commit := chainCommit(chainCommit(save, b.Commit), m.saveConf(sg.main))
	undoArmor := m.armorUndo(ctx)
	if _, err := m.syncArmor(ctx, s, b.Reads); err != nil {
		m.discard(sg)
		return "", err
	}
	if sg.changed {
		if err := m.activate(sg.id); err != nil {
			m.discard(sg)
			return "", err
		}
	}
	undo := func() error { return errors.Join(undoArmor(), sg.undo(m)()) }
	if err := m.deployContainer(context.WithoutCancel(ctx), rt, m.containerSpec(st.Image, t, m.armored(ctx, s)), io.Discard, undo); err != nil {
		err = errors.Join(err, undo())
		m.discard(sg)
		return "", err
	}
	diff := sg.diff()
	rctx := context.WithoutCancel(ctx)
	err = m.st.Tx(rctx, func(q *db.Queries) error {
		if err := commit(rctx, q); err != nil {
			return err
		}
		if sg.changed {
			return m.record(rctx, q, sg.id, StatusApplied, meta, sg.files, diff)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if sg.changed {
		m.prune(ctx, sg.id)
	}
	return diff, nil
}

func bpfProbeConf(crt, key string) string {
	return fmt.Sprintf("user edge;\nworker_processes 1;\nquic_bpf on;\npid /tmp/probe.pid;\nevents {}\nhttp {\n    access_log off;\n    client_body_temp_path /tmp/client_body;\n    proxy_temp_path /tmp/proxy;\n    fastcgi_temp_path /tmp/fastcgi;\n    uwsgi_temp_path /tmp/uwsgi;\n    scgi_temp_path /tmp/scgi;\n    server {\n        listen 443 quic reuseport;\n        ssl_certificate %s;\n        ssl_certificate_key %s;\n    }\n}\n", crt, key)
}
