package textx

import (
	"strings"
	"sync"
)

type TailWriter struct {
	Max int
	mu  sync.Mutex
	buf []byte
	cut bool
}

func (t *TailWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.Max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
		t.cut = true
	}
	return len(p), nil
}

func (t *TailWriter) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.buf), "")
}

func (t *TailWriter) Cut() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cut
}
