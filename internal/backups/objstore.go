package backups

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type objInfo struct {
	Name string
	Size int64
}

type objStore interface {
	Put(ctx context.Context, name string, r io.Reader) error
	Open(ctx context.Context, name string) (io.ReadCloser, error)
	List(ctx context.Context, prefix string) ([]objInfo, error)
	Remove(ctx context.Context, names []string) error
	Close() error
}

var errObjNotFound = errors.New("object not found")

func cleanObj(name string) (string, error) {
	c := path.Clean("/" + name)[1:]
	if c == "" || c != name || strings.HasPrefix(c, "../") {
		return "", fmt.Errorf("bad object name %q", name)
	}
	return c, nil
}

type localStore struct{ root string }

func (l localStore) open(name string, create bool) (*os.Root, string, error) {
	c, err := cleanObj(name)
	if err != nil {
		return nil, "", err
	}
	if create {
		if err := os.MkdirAll(l.root, 0o700); err != nil {
			return nil, "", err
		}
	}
	root, err := os.OpenRoot(l.root)
	return root, c, err
}

func (l localStore) Put(_ context.Context, name string, r io.Reader) error {
	root, p, err := l.open(name, true)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(path.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(p), "."+rand.Text()+".part")
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, p)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func (l localStore) Open(_ context.Context, name string) (io.ReadCloser, error) {
	root, p, err := l.open(name, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errObjNotFound
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errObjNotFound
	}
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, cmp.Or(err, fmt.Errorf("%s in the storage is not a file", name))
	}
	return f, nil
}

func (l localStore) List(_ context.Context, prefix string) ([]objInfo, error) {
	var out []objInfo
	start := filepath.Join(l.root, filepath.FromSlash(strings.TrimSuffix(prefix, "/")))
	err := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipDir
			}
			return err
		}
		if !d.Type().IsRegular() || strings.HasSuffix(p, ".part") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(l.root, p)
		out = append(out, objInfo{Name: filepath.ToSlash(rel), Size: info.Size()})
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

func (l localStore) Remove(_ context.Context, names []string) error {
	root, err := os.OpenRoot(l.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	remove := func(p string) error { return root.Remove(strings.TrimPrefix(p, "/")) }
	full := func(name string) (string, error) {
		c, err := cleanObj(name)
		return "/" + c, err
	}
	return removeNames(names, "/", full, remove, remove)
}

func (localStore) Close() error { return nil }

type s3Store struct {
	client *s3.Client
	bucket string
	prefix string
}

func newS3Store(c storageConfig, sec storageSecret) (*s3Store, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return nil, err
	}
	bucket, prefix, _ := strings.Cut(c.Bucket, "/")
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	pathStyle := !c.VHost && !strings.HasSuffix(u.Hostname(), ".amazonaws.com")
	client := s3.New(s3.Options{
		Region:                     region,
		BaseEndpoint:               aws.String(c.Endpoint),
		Credentials:                aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(sec.AccessKey, sec.SecretKey, "")),
		UsePathStyle:               pathStyle,
		RetryMaxAttempts:           5,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		APIOptions:                 []func(*middleware.Stack) error{capS3Replies},
	})
	if prefix != "" {
		prefix = strings.Trim(prefix, "/") + "/"
	}
	return &s3Store{client: client, bucket: bucket, prefix: prefix}, nil
}

const maxS3Reply = 4 << 20

var errS3ReplyTooLarge = fmt.Errorf("the storage sent a reply over %d MiB", maxS3Reply>>20)

func capS3Replies(stack *middleware.Stack) error {
	return stack.Deserialize.Add(middleware.DeserializeMiddlewareFunc("IngrestCapReply", func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
		out, md, err := next.HandleDeserialize(ctx, in)
		resp, ok := out.RawResponse.(*smithyhttp.Response)
		if err != nil || !ok || (awsmiddleware.GetOperationName(ctx) == "GetObject" && resp.StatusCode < 300) {
			return out, md, err
		}
		if resp.ContentLength > maxS3Reply && resp.Request.Method != http.MethodHead {
			_ = resp.Body.Close()
			return out, md, errS3ReplyTooLarge
		}
		resp.Body = &cappedBody{r: io.LimitReader(resp.Body, maxS3Reply+1), c: resp.Body}
		return out, md, nil
	}), middleware.After)
}

type cappedBody struct {
	r io.Reader
	c io.Closer
	n int64
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	if b.n > maxS3Reply {
		return 0, errS3ReplyTooLarge
	}
	return n, err
}

func (b *cappedBody) Close() error { return b.c.Close() }

func (s *s3Store) key(name string) (string, error) {
	c, err := cleanObj(name)
	if err != nil {
		return "", err
	}
	return s.prefix + c, nil
}

func (s *s3Store) Put(ctx context.Context, name string, r io.Reader) error {
	k, err := s.key(name)
	if err != nil {
		return err
	}
	tm := transfermanager.New(s.client, func(o *transfermanager.Options) {
		o.PartSizeBytes = 16 << 20
		o.Concurrency = 2
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	_, err = tm.UploadObject(ctx, &transfermanager.UploadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k), Body: r})
	return err
}

func (s *s3Store) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	k, err := s.key(name)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)})
	var nk *types.NoSuchKey
	if errors.As(err, &nk) {
		return nil, errObjNotFound
	}
	if err != nil {
		return nil, err
	}
	return out.Body, nil
}

func (s *s3Store) List(ctx context.Context, prefix string) ([]objInfo, error) {
	var out []objInfo
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(s.prefix + prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range page.Contents {
			out = append(out, objInfo{Name: strings.TrimPrefix(aws.ToString(o.Key), s.prefix), Size: aws.ToInt64(o.Size)})
		}
	}
	return out, nil
}

func (s *s3Store) Remove(ctx context.Context, names []string) error {
	for chunk := range slices.Chunk(names, 1000) {
		ids := make([]types.ObjectIdentifier, 0, len(chunk))
		for _, n := range chunk {
			k, err := s.key(n)
			if err != nil {
				return err
			}
			ids = append(ids, types.ObjectIdentifier{Key: aws.String(k)})
		}
		out, err := s.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(s.bucket), Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
		if err != nil {
			return err
		}
		if len(out.Errors) > 0 {
			e := out.Errors[0]
			return fmt.Errorf("delete %s: %s", aws.ToString(e.Key), aws.ToString(e.Message))
		}
	}
	return nil
}

func (*s3Store) Close() error { return nil }

type sftpStore struct {
	conn *ssh.Client
	c    *sftp.Client
	root string
}

var knownMu sync.Mutex

func acceptNew(file string) ssh.HostKeyCallback {
	return func(host string, remote net.Addr, key ssh.PublicKey) error {
		knownMu.Lock()
		defer knownMu.Unlock()
		if _, err := os.Stat(file); err == nil {
			cb, err := knownhosts.New(file)
			if err != nil {
				return err
			}
			err = cb(host, remote, key)
			var ke *knownhosts.KeyError
			if err == nil || !errors.As(err, &ke) || len(ke.Want) > 0 {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = fmt.Fprintln(f, knownhosts.Line([]string{knownhosts.Normalize(host)}, key))
		return err
	}
}

func newSFTPStore(ctx context.Context, c storageConfig, sec storageSecret, knownHosts string) (*sftpStore, error) {
	signer, err := ssh.ParsePrivateKey([]byte(sec.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("private key: %w", err)
	}
	port := c.sshPort()
	addr := net.JoinHostPort(c.Host, strconv.Itoa(port))
	cfg := &ssh.ClientConfig{User: c.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: acceptNew(knownHosts), Timeout: 20 * time.Second}
	d := net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	sc, chans, reqs, err := ssh.NewClientConn(raw, addr, cfg)
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	conn := ssh.NewClient(sc, chans, reqs)
	client, err := sftp.NewClient(conn, sftp.UseConcurrentWrites(true))
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	root := path.Clean(c.Path)
	if !path.IsAbs(root) {
		wd, err := client.Getwd()
		if err != nil {
			_ = client.Close()
			_ = conn.Close()
			return nil, err
		}
		root = path.Join(wd, root)
	}
	return &sftpStore{conn: conn, c: client, root: root}, nil
}

func (s *sftpStore) full(name string) (string, error) {
	c, err := cleanObj(name)
	if err != nil {
		return "", err
	}
	return path.Join(s.root, c), nil
}

func (s *sftpStore) Put(_ context.Context, name string, r io.Reader) error {
	p, err := s.full(name)
	if err != nil {
		return err
	}
	if err := s.c.MkdirAll(path.Dir(p)); err != nil {
		return err
	}
	tmp := p + ".part"
	f, err := s.c.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	_, err = f.ReadFrom(bufio.NewReaderSize(r, 1<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = s.c.Remove(tmp)
		return err
	}
	if _, ok := s.c.HasExtension("posix-rename@openssh.com"); ok {
		err = s.c.PosixRename(tmp, p)
	} else {
		err = s.replace(tmp, p)
	}
	if err != nil {
		_ = s.c.Remove(tmp)
	}
	return err
}

func (s *sftpStore) replace(tmp, p string) error {
	if _, err := s.c.Lstat(p); err == nil {
		if err := s.c.Remove(p); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.c.Rename(tmp, p)
}

func (s *sftpStore) Open(_ context.Context, name string) (io.ReadCloser, error) {
	p, err := s.full(name)
	if err != nil {
		return nil, err
	}
	f, err := s.c.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errObjNotFound
	}
	return f, err
}

func (s *sftpStore) List(_ context.Context, prefix string) ([]objInfo, error) {
	var out []objInfo
	start := path.Join(s.root, strings.TrimSuffix(prefix, "/"))
	w := s.c.Walk(start)
	for w.Step() {
		if err := w.Err(); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return out, nil
			}
			return nil, err
		}
		st := w.Stat()
		if !st.Mode().IsRegular() || strings.HasSuffix(w.Path(), ".part") {
			continue
		}
		out = append(out, objInfo{Name: strings.TrimPrefix(strings.TrimPrefix(w.Path(), s.root), "/"), Size: st.Size()})
	}
	return out, nil
}

func (s *sftpStore) Remove(_ context.Context, names []string) error {
	return removeNames(names, s.root, s.full, s.c.Remove, s.c.RemoveDirectory)
}

func (s *sftpStore) Close() error {
	return errors.Join(s.c.Close(), s.conn.Close())
}

func (s *Service) objStoreFor(ctx context.Context, v storageView) (objStore, error) {
	switch v.kind {
	case KindLocal:
		return localStore{root: v.cfg.Path}, nil
	case KindS3:
		if !v.asOf.IsZero() {
			return s.baseRcloneStore(ctx, v)
		}
		st, err := newS3Store(v.cfg, v.secret)
		if err != nil {
			return nil, err
		}
		return st, nil
	case KindSFTP:
		st, err := newSFTPStore(ctx, v.cfg, v.secret, s.backupsDir("known_hosts"))
		if err != nil {
			return nil, err
		}
		return st, nil
	case KindRclone:
		return s.newRcloneStore(ctx, v)
	default:
		return nil, fmt.Errorf("archive sets cannot use %s storages", v.kind)
	}
}

func removeNames(names []string, root string, full func(string) (string, error), remove, removeDir func(string) error) error {
	dirs := map[string]bool{}
	for _, n := range names {
		p, err := full(n)
		if err != nil {
			return err
		}
		if err := remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for d := path.Dir(p); len(d) > len(root); d = path.Dir(d) {
			dirs[d] = true
		}
	}
	keys := slices.Collect(maps.Keys(dirs))
	slices.SortFunc(keys, func(a, b string) int { return len(b) - len(a) })
	for _, d := range keys {
		_ = removeDir(d)
	}
	return nil
}
