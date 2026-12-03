package engine

import (
	"os"
	"strconv"
	"strings"
)

type SubRange struct{ Start, Count int }

func SubRanges(file, name, uid string) []SubRange {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var out []SubRange
	for line := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) != 3 || f[0] != name && f[0] != uid {
			continue
		}
		start, err1 := strconv.Atoi(f[1])
		count, err2 := strconv.Atoi(f[2])
		if err1 == nil && err2 == nil && start >= 0 && count >= 0 {
			out = append(out, SubRange{start, count})
		}
	}
	return out
}

func MapSubID(id int, ranges []SubRange) (int, bool) {
	if id <= 0 {
		return 0, false
	}
	offset := id - 1
	for _, r := range ranges {
		if offset < r.Count {
			return r.Start + offset, true
		}
		offset -= r.Count
	}
	return 0, false
}
