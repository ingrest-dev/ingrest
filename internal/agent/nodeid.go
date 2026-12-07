package agent

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/store"
)

var localNodeID = []byte(`"node_id":"` + store.LocalNode + `"`)

var nodeIDRoots = []string{"apps", "certificates", "config", "jobs", "registries", "sites"}

type nodeIDRewriter struct {
	src  io.ReadCloser
	with []byte
	buf  []byte
	raw  []byte
	out  []byte
	eof  bool
	err  error
}

func rewritesNodeID(res *http.Response) bool {
	if res.StatusCode == http.StatusSwitchingProtocols || res.Request == nil {
		return false
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return false
	}
	ct, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || ct != "application/json" && ct != "text/event-stream" {
		return false
	}
	rest, ok := strings.CutPrefix(res.Request.URL.Path, api.Prefix+"/")
	root, _, _ := strings.Cut(rest, "/")
	return ok && slices.Contains(nodeIDRoots, root)
}

func rewriteNodeID(res *http.Response, id string) {
	res.Body = &nodeIDRewriter{src: res.Body, with: []byte(`"node_id":"` + id + `"`)}
	res.Header.Del("Content-Length")
	res.ContentLength = -1
}

func partialTail(b []byte) int {
	for n := min(len(b), len(localNodeID)-1); n > 0; n-- {
		if bytes.HasPrefix(localNodeID, b[len(b)-n:]) {
			return n
		}
	}
	return 0
}

func (r *nodeIDRewriter) Read(p []byte) (int, error) {
	for len(r.out) == 0 {
		if r.eof {
			return 0, r.err
		}
		if r.buf == nil {
			r.buf = make([]byte, 32<<10)
		}
		n, err := r.src.Read(r.buf)
		r.raw = append(r.raw, r.buf[:n]...)
		if err != nil {
			r.eof, r.err = true, err
			r.out = bytes.ReplaceAll(r.raw, localNodeID, r.with)
			r.raw = nil
			continue
		}
		tail := partialTail(r.raw)
		if at := bytes.LastIndex(r.raw, localNodeID); at >= 0 && at+len(localNodeID) > len(r.raw)-tail {
			tail = partialTail(r.raw[at+len(localNodeID):])
		}
		cut := len(r.raw) - tail
		r.out = bytes.ReplaceAll(r.raw[:cut], localNodeID, r.with)
		r.raw = r.raw[:copy(r.raw, r.raw[cut:])]
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func (r *nodeIDRewriter) Close() error { return r.src.Close() }
