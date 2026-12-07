package agent

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/store"
)

var localNodeID = []byte(`"node_id":"` + store.LocalNode + `"`)

type nodeIDRewriter struct {
	src  io.ReadCloser
	with []byte
	raw  []byte
	out  []byte
	eof  bool
	err  error
}

func rewritesNodeID(res *http.Response) bool {
	if res.StatusCode == http.StatusSwitchingProtocols {
		return false
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return false
	}
	ct := strings.ToLower(res.Header.Get("Content-Type"))
	return strings.Contains(ct, "json") || strings.HasPrefix(ct, "text/event-stream")
}

func rewriteNodeID(res *http.Response, id string) {
	res.Body = &nodeIDRewriter{src: res.Body, with: []byte(`"node_id":"` + id + `"`)}
	res.Header.Del("Content-Length")
	res.ContentLength = -1
}

func (r *nodeIDRewriter) Read(p []byte) (int, error) {
	for len(r.out) == 0 {
		if r.eof {
			return 0, r.err
		}
		buf := make([]byte, 32<<10)
		n, err := r.src.Read(buf)
		r.raw = append(r.raw, buf[:n]...)
		if err != nil {
			r.eof, r.err = true, err
			r.out = bytes.ReplaceAll(r.raw, localNodeID, r.with)
			r.raw = nil
			continue
		}
		cut := max(len(r.raw)-len(localNodeID)+1, 0)
		if at := bytes.Index(r.raw[max(cut-len(localNodeID)+1, 0):], localNodeID); at >= 0 {
			if start := max(cut-len(localNodeID)+1, 0) + at; start < cut {
				cut = start + len(localNodeID)
			}
		}
		r.out = bytes.ReplaceAll(r.raw[:cut], localNodeID, r.with)
		r.raw = append([]byte(nil), r.raw[cut:]...)
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func (r *nodeIDRewriter) Close() error { return r.src.Close() }
