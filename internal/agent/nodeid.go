package agent

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
)

var localNodeID = []byte(`"node_id":"` + store.LocalNode + `"`)

var nodeIDRoots = []string{"apps", "certificates", "config", "jobs", "registries", "sites"}

const maxFrame = 1 << 20

var (
	frameEnd  = []byte("\n\n")
	jobFrames = [][]byte{[]byte(`data: {"topic":"` + jobs.TopicJobs + `",`), []byte(`data: {"topic":"` + jobs.Topic(""))}
)

type nodeIDRewriter struct {
	src    io.ReadCloser
	with   []byte
	frames bool
	buf    []byte
	raw    []byte
	out    []byte
	eof    bool
	err    error
}

func rewritesNodeID(res *http.Response) (rewrite, frames bool) {
	if res.StatusCode == http.StatusSwitchingProtocols || res.Request == nil {
		return false, false
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return false, false
	}
	ct, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || ct != "application/json" && ct != "text/event-stream" {
		return false, false
	}
	rest, ok := strings.CutPrefix(res.Request.URL.Path, api.Prefix+"/")
	if !ok {
		return false, false
	}
	if rest == "events" {
		return ct == "text/event-stream", true
	}
	root, _, _ := strings.Cut(rest, "/")
	return slices.Contains(nodeIDRoots, root), false
}

func rewriteNodeID(res *http.Response, id string, frames bool) {
	res.Body = &nodeIDRewriter{src: res.Body, with: []byte(`"node_id":"` + id + `"`), frames: frames}
	res.Header.Del("Content-Length")
	res.ContentLength = -1
}

func (r *nodeIDRewriter) jobFrames(b []byte) []byte {
	var out []byte
	for len(b) > 0 {
		frame := b
		if i := bytes.Index(b, frameEnd); i >= 0 {
			frame = b[:i+len(frameEnd)]
		}
		b = b[len(frame):]
		if slices.ContainsFunc(jobFrames, func(p []byte) bool { return bytes.Contains(frame, p) }) {
			frame = bytes.ReplaceAll(frame, localNodeID, r.with)
		}
		out = append(out, frame...)
	}
	return out
}

func (r *nodeIDRewriter) settled(fresh int) int {
	if r.frames {
		from := max(fresh-len(frameEnd)+1, 0)
		if i := bytes.LastIndex(r.raw[from:], frameEnd); i >= 0 {
			return from + i + len(frameEnd)
		}
		if len(r.raw) > maxFrame {
			return len(r.raw)
		}
		return 0
	}
	tail := partialTail(r.raw)
	if at := bytes.LastIndex(r.raw, localNodeID); at >= 0 && at+len(localNodeID) > len(r.raw)-tail {
		tail = partialTail(r.raw[at+len(localNodeID):])
	}
	return len(r.raw) - tail
}

func (r *nodeIDRewriter) rewrite(b []byte) []byte {
	if r.frames {
		return r.jobFrames(b)
	}
	return bytes.ReplaceAll(b, localNodeID, r.with)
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
		fresh := len(r.raw)
		r.raw = append(r.raw, r.buf[:n]...)
		if err != nil {
			r.eof, r.err = true, err
			r.out = r.rewrite(r.raw)
			r.raw = nil
			continue
		}
		cut := r.settled(fresh)
		r.out = r.rewrite(r.raw[:cut])
		r.raw = r.raw[:copy(r.raw, r.raw[cut:])]
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func (r *nodeIDRewriter) Close() error { return r.src.Close() }
