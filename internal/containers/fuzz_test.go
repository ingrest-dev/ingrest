package containers

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzContainerLogs(f *testing.F) {
	f.Add([]byte("\x0122026-11-25T12:00:00.123456789Z hello\r\nsecond\x02\x1a2026-11-25T12:00:01Z oops\n"), false)
	f.Add([]byte("2026-11-25T12:00:00Z "+strings.Repeat("é", 9000)+"\nnext\n"), true)
	f.Add([]byte("\x01\xff"+strings.Repeat("é", 200)), false)
	f.Fuzz(func(t *testing.T, raw []byte, tty bool) {
		stream, valid := raw, utf8.Valid(raw)
		if !tty {
			var parts [2][]byte
			stream, parts = frames(raw)
			valid = utf8.Valid(parts[0]) && utf8.Valid(parts[1])
		}
		var lines []ContainerLogLine
		_ = demux(bytes.NewReader(stream), tty, func(l ContainerLogLine) { lines = append(lines, l) })
		for _, l := range lines {
			if l.Stream != "stdout" && l.Stream != "stderr" {
				t.Fatalf("stream %q", l.Stream)
			}
			if len(l.Text) > maxLogLine || strings.Contains(l.Text, "\n") {
				t.Fatalf("line of %d bytes", len(l.Text))
			}
			if valid && !utf8.ValidString(l.Text) {
				t.Fatalf("valid UTF-8 cut into %q", l.Text[max(len(l.Text)-8, 0):])
			}
		}
	})
}

func frames(raw []byte) (out []byte, parts [2][]byte) {
	for len(raw) >= 2 {
		kind, n := raw[0]%2, min(int(raw[1]), len(raw)-2)
		out = append(out, 1+kind, 0, 0, 0, 0, 0, 0, byte(n))
		out = append(out, raw[2:2+n]...)
		parts[kind] = append(parts[kind], raw[2:2+n]...)
		raw = raw[2+n:]
	}
	return out, parts
}
