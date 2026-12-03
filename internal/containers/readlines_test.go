package containers

import (
	"errors"
	"strings"
	"testing"
)

func TestReadCappedReportsTheCut(t *testing.T) {
	var n int
	emit := func(ContainerLogLine) { n++ }
	stream := strings.Repeat("2026-10-23T10:00:00Z line\n", 10)
	if err := readCapped(strings.NewReader(stream), int64(len(stream)+1), true, emit); err != nil || n != 10 {
		t.Fatalf("whole stream: %v, %d lines", err, n)
	}
	n = 0
	if err := readCapped(strings.NewReader(stream), int64(len(stream)), true, emit); err != nil || n != 10 {
		t.Fatalf("stream of exactly the limit: %v, %d lines", err, n)
	}
	n = 0
	if err := readCapped(strings.NewReader(stream), int64(len(stream)/2), true, emit); !errors.Is(err, ErrLogsCut) || n == 0 {
		t.Fatalf("cut stream: %v, %d lines", err, n)
	}
}
