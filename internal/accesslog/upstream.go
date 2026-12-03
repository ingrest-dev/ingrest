package accesslog

import (
	"strconv"
	"strings"
)

func UpstreamMS(v string) (float64, bool) {
	total, ok := 0.0, false
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ':' || r == ' ' }) {
		f, err := strconv.ParseFloat(part, 64)
		if err != nil {
			continue
		}
		total += f
		ok = true
	}
	return total * 1000, ok
}
