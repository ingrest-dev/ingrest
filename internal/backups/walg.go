package backups

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/postgres"
)

var (
	ErrWalgKind     = errors.New("WAL-G works with local, S3, SFTP and rclone storages")
	ErrWalgProvider = errors.New("PITR is not available on this storage provider")
)

func (s *Service) WalgStorage(ctx context.Context, storageID, sub string) (*postgres.WalgStorage, error) {
	r, v, err := s.loadStorage(ctx, storageID)
	if err != nil {
		return nil, err
	}
	out := &postgres.WalgStorage{ID: r.ID, Name: r.Name, Kind: r.Kind, History: v.kind == KindS3 && v.cfg.Protected}
	c, sec := v.cfg, v.secret
	join := func(base string) string { return strings.TrimRight(base, "/") + "/" + sub }
	switch v.kind {
	case KindLocal:
		dir := join(c.Path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		out.Prefix = "WALG_FILE_PREFIX=" + dir
	case KindS3:
		bucket, prefix, _ := strings.Cut(c.Bucket, "/")
		out.Prefix = "WALG_S3_PREFIX=s3://" + bucket + "/" + strings.TrimLeft(join(prefix), "/")
		region := c.Region
		if region == "" || region == "auto" {
			region = "us-east-1"
		}
		out.Env = []string{"AWS_ENDPOINT=" + c.Endpoint, "AWS_ACCESS_KEY_ID=" + sec.AccessKey, "AWS_SECRET_ACCESS_KEY=" + sec.SecretKey, "AWS_REGION=" + region, "AWS_S3_FORCE_PATH_STYLE=" + strconv.FormatBool(!c.VHost)}
		if c.Protected {
			out.Env = append(out.Env, "S3_ENABLE_VERSIONING=disabled")
		}
	case KindSFTP:
		port := c.sshPort()
		if err := s.writeKey(v.id, sec.PrivateKey); err != nil {
			return nil, err
		}
		dir := c.Path
		if !path.IsAbs(dir) {
			key := v.id + "|" + c.User + "@" + c.Host + ":" + strconv.Itoa(port)
			home, ok := s.homes.Load(key)
			if !ok {
				h, err := s.sftpHome(ctx, v, port)
				if err != nil {
					return nil, err
				}
				s.homes.Store(key, h)
				home = h
			}
			dir = path.Join(home.(string), dir)
		}
		out.Prefix = "WALG_SSH_PREFIX=ssh://" + urlHost(c.Host) + join(dir)
		out.Env = []string{"SSH_PORT=" + strconv.Itoa(port), "SSH_USERNAME=" + c.User, "SSH_PRIVATE_KEY_PATH=" + s.keyFile(v.id)}
	case KindRclone:
		if !featuresOf(v.kind, v.cfg.Provider).Pitr {
			return nil, ErrWalgProvider
		}
		ws := s.walStageAt(v, sub)
		if err := os.MkdirAll(ws.dir, 0o700); err != nil {
			return nil, err
		}
		out.Prefix = "WALG_FILE_PREFIX=" + ws.dir
		state := parseStatus(r).Stages[sub]
		marker, _ := ws.localMarker()
		out.Stage = &postgres.WalgStage{
			Dir: ws.dir, Remote: ws.remote, PushedAt: state.PushedAt, Error: state.Error, Pending: state.Pending, Size: state.Size, Bound: marker != "",
			Pull: func(ctx context.Context, log postgres.Logger) error {
				if _, err := s.deps.Tools.Ensure(ctx, CurrentRclone(), log.Logf); err != nil {
					return err
				}
				ctx, release, err := s.hold(ctx, v, 0, nil)
				if err != nil {
					return err
				}
				defer release()
				open, err := s.openWalStage(ctx, v, sub)
				if err != nil {
					return err
				}
				return open.Pull(ctx, log)
			},
		}
	default:
		return nil, ErrWalgKind
	}
	return out, nil
}

func urlHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func (s *Service) sftpHome(ctx context.Context, v storageView, port int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sftp", "-q", "-b", "-", "-P", strconv.Itoa(port), "-i", s.keyFile(v.id),
		"-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile="+s.backupsDir("known_hosts"), "-o", "ConnectTimeout=20",
		v.cfg.User+"@"+urlHost(v.cfg.Host))
	cmd.Stdin = strings.NewReader("pwd\n")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("sftp: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		if dir, ok := strings.CutPrefix(sc.Text(), "Remote working directory: "); ok && path.IsAbs(dir) {
			return dir, nil
		}
	}
	return "", errors.New("sftp: cannot find the home directory")
}

func (s *Service) pitrKeys(ctx context.Context, b *strings.Builder) (bool, error) {
	if s.deps.PG == nil {
		return true, nil
	}
	keys, err := s.deps.PG.PitrKeys(ctx)
	if err != nil {
		return false, err
	}
	complete := true
	for _, k := range keys {
		label := k.Instance
		if k.Deleted {
			label += " (deleted instance)"
		}
		b.WriteString("\n# PostgreSQL PITR (WAL-G): " + label + " · base path: " + k.Sub + "\n")
		b.WriteString("WALG_LIBSODIUM_KEY='" + k.Key + "'\nWALG_LIBSODIUM_KEY_TRANSFORM=hex\n")
		st, err := s.WalgStorage(ctx, k.StorageID, k.Sub)
		if err != nil {
			b.WriteString("# storage unavailable: " + err.Error() + "\n")
			complete = complete && k.Deleted
			continue
		}
		b.WriteString("# storage: " + st.Name + " (" + st.Kind + ")\n")
		name, val, _ := strings.Cut(st.Prefix, "=")
		if st.Stage != nil {
			b.WriteString("# WAL-G writes to a folder on this server and the panel uploads it to " + st.Stage.Remote + " every 5 minutes.\n")
			b.WriteString("# On a new server, with the storage access file: rclone --config <file> copy " + st.Stage.Remote + " " + val + " --exclude /" + walMarker + "\n")
		}
		b.WriteString(name + "='" + val + "'\n")
	}
	return complete, nil
}
