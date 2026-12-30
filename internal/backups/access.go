package backups

import (
	"context"
	"maps"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const accessSetting = "backups.access_exported_at"

type StorageAccessState struct {
	ExportedAt *time.Time `json:"exported_at,omitempty"`
	Stale      bool       `json:"stale" doc:"A storage with credentials was created or changed after the last export"`
	Needed     bool       `json:"needed" doc:"Some storage has credentials that live only in the panel"`
}

func (s *Service) StorageAccessState(ctx context.Context) StorageAccessState {
	out := StorageAccessState{ExportedAt: s.exportedAt(ctx, accessSetting)}
	stale, known := s.exportStale(ctx, exportAccess)
	sts, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		store.LogErr("list storages for the access file", err)
		out.Needed, out.Stale = true, true
		return out
	}
	for _, st := range sts {
		if st.Kind == KindLocal || st.Kind == KindDevice {
			continue
		}
		out.Needed = true
		if !known && (out.ExportedAt == nil || st.UpdatedAt.After(*out.ExportedAt)) {
			out.Stale = true
		}
	}
	if known {
		out.Stale = out.Needed && stale
	}
	return out
}

func (s *Service) StorageAccessFile(ctx context.Context) ([]byte, bool, error) {
	sts, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, false, err
	}
	var b strings.Builder
	b.WriteString("# Ingrest storage access, exported " + s.now().UTC().Format(time.RFC3339) + "\n")
	b.WriteString("# An rclone.conf with the credentials of every backup storage. Keep it apart from the keys file.\n")
	b.WriteString("# Restore on a new server: ingrest restore --rclone-config <this file> ...\n")
	b.WriteString("# or: RCLONE_CONFIG=<this file> rclone ls <remote>:<path>\n")
	complete := true
	for _, st := range sts {
		if st.Kind == KindDevice {
			continue
		}
		v, err := s.open(st)
		if err != nil {
			return nil, false, err
		}
		keys, reconnect, err := s.exportState(ctx, v)
		if err != nil {
			complete = false
		}
		accessSection(&b, v, keys, reconnect, err)
	}
	return []byte(b.String()), complete, nil
}

func accessSection(b *strings.Builder, v storageView, state map[string]string, reconnect bool, stateErr error) {
	name := rclone.RemoteName(v.id)
	c, sec := v.cfg, v.secret
	head := func(where string) {
		b.WriteString("\n")
		if where == "" {
			writeNote(b, "storage ", v.name, " (", v.kind, ")")
			return
		}
		writeNote(b, "storage ", v.name, " (", v.kind, "): restic repositories are ", where, "/<set id>")
	}
	switch v.kind {
	case KindLocal:
		head(c.Path)
	case KindREST:
		head("rest:" + strings.TrimRight(c.Endpoint, "/") + "/" + c.Path)
		if c.User != "" {
			writeVarNote(b, "RESTIC_REST_USERNAME", c.User)
			writeVarNote(b, "RESTIC_REST_PASSWORD", sec.Password)
		}
	case KindS3:
		head(name + ":" + c.Bucket)
		b.WriteString(v.s3Remote().Conf())
	case KindSFTP:
		port := c.sshPort()
		head(name + ":" + c.Path)
		writeNote(b, "restic: sftp://", c.User, "@", net.JoinHostPort(c.Host, strconv.Itoa(port)), "/", c.Path)
		r := rclone.Remote{Name: name, Type: "sftp", Options: map[string]string{
			"host": c.Host,
			"port": strconv.Itoa(port),
			"user": c.User,
		}}
		if sec.PrivateKey != "" {
			r.Options["key_pem"] = strings.ReplaceAll(strings.TrimSpace(sec.PrivateKey), "\n", `\n`)
		}
		b.WriteString(r.Conf())
	case KindRclone:
		head(name + ":" + c.Path)
		if stateErr != nil {
			writeNote(b, "Sign-in state could not be read (", strings.Join(strings.Fields(stateErr.Error()), " "), "): this remote has no token.")
			b.WriteString("# Export again once the storage works.\n")
		}
		if reconnect {
			b.WriteString("# No sign-in token: this provider changes it on every use and an old copy revokes the current one.\n")
			b.WriteString("# Connect the storage again (rclone config reconnect " + name + ":) before using this remote.\n")
		}
		r := v.rcloneRemote()
		maps.Copy(r.Options, state)
		b.WriteString(r.Conf())
		if c.Encrypt {
			b.WriteString("# archive sets: " + name + "c:<set id>/<snapshot>\n")
			b.WriteString(v.cryptRemote().Conf())
		}
	}
}
