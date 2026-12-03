package containers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	maxLogLine     = 16 << 10
	maxBackfill    = 2000
	maxDownload    = 32 << 20
	logFlushPeriod = 150 * time.Millisecond
	logBatch       = 500
)

type lineWriter struct {
	stream string
	buf    []byte
	over   bool
	emit   func(ContainerLogLine)
}

func (w *lineWriter) hold(p []byte) {
	if room := maxLogLine - len(w.buf); !w.over && room >= len(p) {
		w.buf = append(w.buf, p...)
	} else if !w.over {
		w.buf = trimPartial(append(w.buf, p[:room]...))
		w.over = true
	}
}

func trimPartial(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			return b
		}
	}
	return b
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.hold(p)
			return n, nil
		}
		line := p[:i]
		if len(w.buf) > 0 || w.over {
			w.hold(line)
			line = w.buf
		}
		w.emit(parseLogLine(w.stream, line))
		w.buf, w.over = w.buf[:0], false
		p = p[i+1:]
	}
	return n, nil
}

func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.emit(parseLogLine(w.stream, w.buf))
		w.buf, w.over = w.buf[:0], false
	}
}

func parseLogLine(stream string, raw []byte) ContainerLogLine {
	text := strings.TrimRight(string(raw), "\r")
	l := ContainerLogLine{Stream: stream, Text: text}
	if ts, rest, ok := strings.Cut(text, " "); ok {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			l.Time = t.UTC()
			l.Text = rest
		}
	}
	l.Text = textx.Cut(l.Text, maxLogLine)
	return l
}

func (s *Service) openLogs(ctx context.Context, id string, opts client.ContainerLogsOptions) (io.ReadCloser, bool, error) {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return nil, false, err
	}
	opts.ShowStdout, opts.ShowStderr, opts.Timestamps = true, true, true
	res, err := h.cli.ContainerLogs(ctx, ins.ID, opts)
	if err != nil {
		return nil, false, runtimeErr(err)
	}
	return res, ins.Config != nil && ins.Config.Tty, nil
}

func demux(r io.Reader, tty bool, emit func(ContainerLogLine)) error {
	out := &lineWriter{stream: "stdout", emit: emit}
	errw := &lineWriter{stream: "stderr", emit: emit}
	var err error
	if tty {
		_, err = io.Copy(out, r)
	} else {
		_, err = stdcopy.StdCopy(out, errw, r)
	}
	out.flush()
	errw.flush()
	if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

type FollowOptions struct {
	Since time.Time
	Tail  int
	Flush time.Duration
}

func (s *Service) FollowLogs(ctx context.Context, id string, since time.Time, emit func([]ContainerLogLine) error) error {
	return s.Follow(ctx, id, FollowOptions{Since: since, Tail: maxBackfill, Flush: logFlushPeriod}, emit)
}

func (s *Service) Follow(ctx context.Context, id string, fo FollowOptions, emit func([]ContainerLogLine) error) error {
	opts := client.ContainerLogsOptions{Follow: true, Tail: strconv.Itoa(fo.Tail)}
	if !fo.Since.IsZero() {
		opts.Since = strconv.FormatInt(fo.Since.Unix(), 10)
	}
	r, tty, err := s.openLogs(ctx, id, opts)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = r.Close()
	}()

	var (
		mu      sync.Mutex
		sendMu  sync.Mutex
		pending []ContainerLogLine
		emitErr error
	)
	flush := func() error {
		sendMu.Lock()
		defer sendMu.Unlock()
		mu.Lock()
		batch := pending
		pending = nil
		mu.Unlock()
		if len(batch) == 0 {
			return nil
		}
		return emit(batch)
	}
	done := make(chan error, 1)
	go func() {
		done <- demux(r, tty, func(l ContainerLogLine) {
			mu.Lock()
			pending = append(pending, l)
			full := len(pending) >= logBatch
			mu.Unlock()
			if full {
				if err := flush(); err != nil {
					emitErr = err
					cancel()
				}
			}
		})
	}()
	tick := time.NewTicker(fo.Flush)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if ferr := flush(); ferr != nil {
				return ferr
			}
			if emitErr != nil {
				return emitErr
			}
			if ctx.Err() != nil {
				return nil
			}
			return err
		case <-tick.C:
			if err := flush(); err != nil {
				cancel()
				if derr := <-done; derr != nil && !errors.Is(derr, context.Canceled) {
					return errors.Join(err, derr)
				}
				return err
			}
		}
	}
}

func (s *Service) Logs(ctx context.Context, id string, since, until time.Time, stream string) ([]byte, bool, error) {
	opts := client.ContainerLogsOptions{}
	if !since.IsZero() {
		opts.Since = strconv.FormatInt(since.Unix(), 10)
	}
	if !until.IsZero() {
		opts.Until = strconv.FormatInt(until.Unix(), 10)
	}
	r, tty, err := s.openLogs(ctx, id, opts)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = r.Close() }()
	var buf bytes.Buffer
	cut := false
	err = demux(r, tty, func(l ContainerLogLine) {
		if stream != "" && l.Stream != stream {
			return
		}
		if !l.Time.IsZero() {
			buf.WriteString(l.Time.Format(time.RFC3339Nano))
			buf.WriteByte(' ')
		}
		if stream == "" {
			buf.WriteString(l.Stream)
			buf.WriteByte(' ')
		}
		buf.WriteString(l.Text)
		buf.WriteByte('\n')
		if buf.Len() >= 2*maxDownload {
			keepTail(&buf)
			cut = true
		}
	})
	if buf.Len() > maxDownload {
		keepTail(&buf)
		cut = true
	}
	return buf.Bytes(), cut, err
}

func keepTail(buf *bytes.Buffer) {
	tail := buf.Bytes()[buf.Len()-maxDownload:]
	if i := bytes.IndexByte(tail, '\n'); i >= 0 {
		tail = tail[i+1:]
	}
	kept := slices.Clone(tail)
	buf.Reset()
	buf.Write(kept)
}

func (s *Service) ReadLines(ctx context.Context, id string, since, until time.Time, tail int, emit func(ContainerLogLine)) error {
	opts := client.ContainerLogsOptions{Tail: strconv.Itoa(tail)}
	if !since.IsZero() {
		opts.Since = strconv.FormatInt(since.Unix(), 10)
	}
	if !until.IsZero() {
		opts.Until = strconv.FormatInt(until.Unix()+1, 10)
	}
	r, tty, err := s.openLogs(ctx, id, opts)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	return readCapped(r, maxDownload, tty, emit)
}

func readCapped(r io.Reader, limit int64, tty bool, emit func(ContainerLogLine)) error {
	lr := &io.LimitedReader{R: r, N: limit + 1}
	if err := demux(lr, tty, emit); err != nil {
		return err
	}
	if lr.N <= 0 {
		return ErrLogsCut
	}
	return nil
}
