package backups

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/randutil"
)

var serveAddrRe = regexp.MustCompile(`http://127\.0\.0\.1:(\d+)/`)

const viewStartTimeout = 30 * time.Second

func serveViewArgs(root, key, secret string) ([]string, string) {
	return []string{"serve", "s3", root, "--addr", "127.0.0.1:0", "--read-only", "--vfs-cache-mode", "off", "--dir-cache-time", "0s"},
		`RCLONE_AUTH_KEY="` + key + "," + secret + `"`
}

func (s *Service) WalgStorageAt(ctx context.Context, storageID, sub string, at time.Time) (*postgres.WalgStorage, error) {
	r, v, err := s.loadStorage(ctx, storageID)
	if err != nil {
		return nil, err
	}
	if v, err = s.viewAt(v, at); err != nil {
		return nil, err
	}
	if v.asOf.IsZero() {
		return nil, invalid("at", "choose a time")
	}
	bin, err := s.deps.Tools.Ensure(ctx, CurrentRclone(), discard{}.Logf)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.backupsDir("rclone-cache"), 0o700); err != nil {
		return nil, err
	}
	parent, bucket := path.Split(strings.Trim(sub, "/"))
	remote := v.rcloneRemote()
	root := remote.Name + ":" + strings.TrimRight(path.Join(v.cfg.Bucket, parent), "/")
	key, secret := randutil.Token(32), randutil.Token(32)
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	args, auth := serveViewArgs(root, key, secret)
	cmd := exec.CommandContext(sctx, bin, args...)
	cmd.Env = append(append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + homeDir(), "TMPDIR=" + s.backupsDir("tmp"), auth},
		rclone.BaseEnv(s.backupsDir("rclone-cache"), "")...), remote.Env()...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			_ = cmd.Wait()
		})
	}
	port, ended := make(chan string, 1), make(chan string, 1)
	go func() {
		var last []string
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := sc.Text()
			if m := serveAddrRe.FindStringSubmatch(line); m != nil {
				select {
				case port <- m[1]:
				default:
				}
			}
			if last = append(last, line); len(last) > 5 {
				last = last[1:]
			}
		}
		ended <- strings.Join(last, "; ")
	}()
	var p string
	select {
	case p = <-port:
	case tail := <-ended:
		stop()
		return nil, fmt.Errorf("the storage view did not start: %s", tail)
	case <-time.After(viewStartTimeout):
	case <-ctx.Done():
	}
	if p == "" {
		stop()
		return nil, errors.Join(ctx.Err(), errors.New("the storage view did not start in time"))
	}
	return &postgres.WalgStorage{
		ID: r.ID, Name: r.Name, Kind: r.Kind,
		Prefix: "WALG_S3_PREFIX=s3://" + bucket,
		Env: []string{
			"AWS_ENDPOINT=http://127.0.0.1:" + p, "AWS_ACCESS_KEY_ID=" + key, "AWS_SECRET_ACCESS_KEY=" + secret,
			"AWS_REGION=us-east-1", "AWS_S3_FORCE_PATH_STYLE=true",
		},
		Stop: stop,
	}, nil
}
