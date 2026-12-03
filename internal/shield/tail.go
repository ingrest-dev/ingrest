package shield

import (
	"bytes"
	"errors"
	"io"
	"os"
)

const (
	maxLine   = 1 << 20
	prevPolls = 60
)

type tailer struct {
	path    string
	f       *os.File
	prev    *tailer
	partial []byte
	buf     []byte
	skip    bool
	tooLong bool
	polls   int
}

func (t *tailer) close() {
	if t.prev != nil {
		t.prev.close()
		t.prev = nil
	}
	if t.f != nil {
		_ = t.f.Close()
		t.f = nil
	}
	t.partial, t.tooLong = nil, false
}

func (t *tailer) open(fromEnd bool) error {
	f, err := os.Open(t.path)
	if err != nil {
		return err
	}
	if fromEnd {
		if _, err := f.Seek(0, io.SeekEnd); err != nil {
			_ = f.Close()
			return err
		}
	}
	t.f, t.skip = f, false
	return nil
}

func (t *tailer) poll(fn func(line []byte)) error {
	if t.prev != nil {
		before, _ := t.prev.f.Seek(0, io.SeekCurrent)
		err := t.prev.drain(fn)
		after, _ := t.prev.f.Seek(0, io.SeekCurrent)
		t.prev.polls++
		if err != nil || after == before && t.written() || t.prev.polls >= prevPolls {
			t.prev.close()
			t.prev = nil
		}
	}
	if t.f == nil {
		if err := t.open(!t.skip); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				t.skip = true
				return nil
			}
			return err
		}
	}
	if err := t.drain(fn); err != nil {
		return err
	}
	cur, err := t.f.Stat()
	if err != nil {
		return err
	}
	fi, err := os.Stat(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pos, err := t.f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	switch {
	case !os.SameFile(cur, fi):
		if t.prev != nil {
			_ = t.prev.drain(fn)
		}
		prev := &tailer{f: t.f, partial: t.partial, tooLong: t.tooLong}
		t.f, t.partial, t.tooLong = nil, nil, false
		t.close()
		t.prev = prev
		t.skip = true
		if err := t.open(false); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		return t.drain(fn)
	case fi.Size() < pos:
		if _, err := t.f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		t.partial, t.tooLong = nil, false
		return t.drain(fn)
	}
	return nil
}

func (t *tailer) written() bool {
	if t.f == nil {
		return false
	}
	pos, err := t.f.Seek(0, io.SeekCurrent)
	return err == nil && pos > 0
}

func (t *tailer) drain(fn func(line []byte)) error {
	if t.buf == nil {
		t.buf = make([]byte, 32<<10)
	}
	for {
		n, err := t.f.Read(t.buf)
		if n > 0 {
			t.consume(t.buf[:n], fn)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (t *tailer) consume(data []byte, fn func(line []byte)) {
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			if !t.tooLong && len(t.partial)+len(data) <= maxLine {
				t.partial = append(t.partial, data...)
			} else {
				t.partial, t.tooLong = t.partial[:0], true
			}
			return
		}
		line := data[:i]
		switch {
		case t.tooLong || len(t.partial)+len(line) > maxLine:
		case len(t.partial) > 0:
			fn(append(t.partial, line...))
		default:
			fn(line)
		}
		t.partial, t.tooLong = t.partial[:0], false
		data = data[i+1:]
	}
}
