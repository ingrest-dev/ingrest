package apps

import (
	"fmt"
	"io"
	"net/http"

	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

type gitTransport struct {
	next               http.RoundTripper
	failed, refs, pack int64
}

func init() {
	c := githttp.NewClient(&http.Client{Transport: gitTransport{failed: 1 << 20, refs: 64 << 20, pack: 16 << 30}})
	client.InstallProtocol("https", c)
	client.InstallProtocol("http", c)
}

func (t gitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	res, err := next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	body := res.Body
	switch {
	case res.StatusCode < 200 || res.StatusCode >= 300:
		res.Body = limitedBody{io.LimitReader(body, t.failed), body}
	case r.Method == http.MethodPost:
		res.Body = limitedBody{&cappedReader{r: body, left: t.pack, what: "repository data", limit: t.pack}, body}
	default:
		res.Body = limitedBody{&cappedReader{r: body, left: t.refs, what: "branches and tags", limit: t.refs}, body}
	}
	return res, nil
}

type limitedBody struct {
	io.Reader
	io.Closer
}

type cappedReader struct {
	r           io.Reader
	left, limit int64
	what        string
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, c.err()
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n - 1, c.err()
	}
	return n, err
}

func (c *cappedReader) err() error {
	return fmt.Errorf("the git server sent more than %d MiB of %s", c.limit>>20, c.what)
}
