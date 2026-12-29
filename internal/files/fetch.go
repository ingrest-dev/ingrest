package files

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/hostres"
	"golang.org/x/sys/unix"
)

const (
	MaxFetch      = 512 << 20
	fetchTimeout  = 30 * time.Minute
	fetchIdle     = time.Minute
	fetchPrefix   = ".fetch."
	fetchRedirect = 5
)

var (
	errFetchAddress = errors.New("the address is not on the public internet")
	errFetchStalled = errors.New("the server stopped sending data")
)

type FetchParams struct {
	URL       string `json:"url"`
	Path      string `json:"path"`
	Overwrite bool   `json:"overwrite"`
	Sudo      bool   `json:"sudo"`

	Confirmed []string `json:"-"`
}

func hostAddr(ip netip.Addr, addrs []net.Addr) bool {
	ip = ip.Unmap()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if own, ok := netip.AddrFromSlice(n.IP); ok && own.Unmap() == ip {
				return true
			}
		}
	}
	return false
}

func dialGuard(a netip.AddrPort) error {
	if !hostres.PublicAddr(a.Addr()) {
		return errFetchAddress
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return fmt.Errorf("read the local addresses: %w", err)
	}
	if hostAddr(a.Addr(), addrs) {
		return errFetchAddress
	}
	return nil
}

func hideQuery(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s %s: %w", ue.Op, fetchHost(ue.URL), ue.Err)
	}
	return err
}

type idleReader struct {
	r       io.Reader
	timeout time.Duration
	stall   func()
}

func (i *idleReader) Read(p []byte) (int, error) {
	t := time.AfterFunc(i.timeout, i.stall)
	defer t.Stop()
	return i.r.Read(p)
}

func fetchHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func checkFetchURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return errors.New("not a valid address")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("only http and https are supported")
	}
	if u.User != nil {
		return errors.New("credentials in the address are not supported")
	}
	return nil
}

func (s *Service) PrepareFetch(p *FetchParams, sudo bool) error {
	if err := checkFetchURL(p.URL); err != nil {
		return invalid("url", "%s", err)
	}
	c, err := clean("path", p.Path)
	if err != nil {
		return err
	}
	dst := resolved(c)
	if err := s.checkTarget(c, dst, sudo, p.Confirmed...); err != nil {
		return err
	}
	if dst == "/" {
		return ErrIsDir
	}
	p.Path, p.Sudo = dst, sudo
	return s.fetchTarget(p)
}

func (s *Service) fetchTarget(p *FetchParams) error {
	r, name, err := openParent(p.Path)
	if err != nil {
		return err
	}
	defer closeRoot(r)
	st, err := r.Lstat(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return validName("path", name)
	case err != nil:
		return err
	case st.IsDir():
		return ErrIsDir
	case !st.Mode().IsRegular():
		return ErrBinary
	case !p.Overwrite:
		return ErrExists
	}
	return nil
}

func (s *Service) fetchClient() *http.Client {
	guard := s.fetchGuard
	if guard == nil {
		guard = dialGuard
	}
	d := &net.Dialer{Timeout: 15 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		a, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return guard(a)
	}}
	return &http.Client{
		Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: time.Minute},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= fetchRedirect {
				return errors.New("too many redirects")
			}
			return checkFetchURL(req.URL.String())
		},
	}
}

func (s *Service) Fetch(ctx context.Context, rep Reporter, p FetchParams) (int64, error) {
	if err := s.checkWrite(p.Path, p.Sudo); err != nil {
		return 0, err
	}
	if err := s.fetchTarget(&p); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	ctx, stall := context.WithCancelCause(ctx)
	defer stall(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return 0, hideQuery(err)
	}
	res, err := s.fetchClient().Do(req)
	if err != nil {
		return 0, hideQuery(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("the server answered %s", res.Status)
	}
	if res.ContentLength > MaxFetch {
		return 0, fmt.Errorf("the file is larger than %d MiB", MaxFetch>>20)
	}
	rep.Logf("downloading %s", fetchHost(p.URL))
	idle := s.fetchIdle
	if idle == 0 {
		idle = fetchIdle
	}
	body := &idleReader{r: res.Body, timeout: idle, stall: func() { stall(errFetchStalled) }}
	n, err := s.saveFetched(body, res.ContentLength, rep, p)
	if errors.Is(context.Cause(ctx), errFetchStalled) {
		return 0, fmt.Errorf("%w for %s", errFetchStalled, idle)
	}
	return n, err
}

func sweepFetched(r *os.Root) {
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), fetchPrefix) {
			continue
		}
		if st, err := r.Lstat(e.Name()); err == nil && st.Mode().IsRegular() && time.Since(st.ModTime()) > 2*fetchTimeout {
			_ = r.Remove(e.Name())
		}
	}
}

func publishFetched(r *os.Root, tmp, name string) error {
	err := renameNew(r, tmp, name)
	if errors.Is(err, os.ErrExist) {
		return ErrExists
	}
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		err = r.Link(tmp, name)
		if errors.Is(err, os.ErrExist) {
			return ErrExists
		}
	}
	return err
}

func (s *Service) saveFetched(body io.Reader, size int64, rep Reporter, p FetchParams) (int64, error) {
	r, name, err := openParent(p.Path)
	if err != nil {
		return 0, err
	}
	defer closeRoot(r)
	pst, err := r.Stat(".")
	if err != nil {
		return 0, notExist(err)
	}
	mode := os.FileMode(0o644)
	uid, gid := ownerOf(pst)
	if st, err := r.Lstat(name); err == nil {
		mode = st.Mode().Perm()
		uid, gid = ownerOf(st)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	sweepFetched(r)
	tmp := fetchPrefix + hex.EncodeToString(b)
	f, err := openNoFollow(r, tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	defer func() { _ = r.Remove(tmp) }()
	n, err := io.Copy(f, &fetchProgress{r: io.LimitReader(body, MaxFetch+1), size: size, rep: rep})
	if err == nil && n > MaxFetch {
		err = fmt.Errorf("the file is larger than %d MiB", MaxFetch>>20)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	if uid >= 0 {
		if err := r.Lchown(tmp, uid, gid); err != nil {
			rep.Logf("the owner of %s was not set: %v", name, err)
		}
	}
	if p.Overwrite {
		return n, renameAt(r, tmp, r, name)
	}
	if err := publishFetched(r, tmp, name); err != nil {
		return 0, err
	}
	return n, nil
}

type fetchProgress struct {
	r    io.Reader
	size int64
	n    int64
	last int
	rep  Reporter
}

func (f *fetchProgress) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	f.n += int64(n)
	if f.size > 0 {
		if pct := int(f.n * 100 / f.size); pct > f.last {
			f.last = pct
			f.rep.Progress(pct)
		}
	}
	return n, err
}
