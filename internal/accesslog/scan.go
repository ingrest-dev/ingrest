package accesslog

import (
	"bytes"
	"encoding/json"
	"strconv"
)

func Each(line []byte, fn func(key, val []byte)) bool {
	b := bytes.TrimSpace(line)
	if len(b) < 2 || b[0] != '{' || b[len(b)-1] != '}' {
		return false
	}
	b = b[1 : len(b)-1]
	var scratch []byte
	for len(b) > 0 {
		key, rest, ok := quoted(b)
		if !ok || len(rest) == 0 || rest[0] != ':' {
			return false
		}
		b = rest[1:]
		var val []byte
		if len(b) > 0 && b[0] == '"' {
			raw, rest, ok := quoted(b)
			if !ok {
				return false
			}
			if bytes.IndexByte(raw, '\\') >= 0 {
				var s string
				if json.Unmarshal(b[:len(b)-len(rest)], &s) != nil {
					return false
				}
				scratch = append(scratch[:0], s...)
				raw = scratch
			}
			val, b = raw, rest
		} else {
			end := bytes.IndexByte(b, ',')
			if end < 0 {
				end = len(b)
			}
			val, b = b[:end], b[end:]
			if len(val) == 0 {
				return false
			}
		}
		fn(key, val)
		if len(b) > 0 {
			if b[0] != ',' || len(b) == 1 {
				return false
			}
			b = b[1:]
		}
	}
	return true
}

func quoted(b []byte) (val, rest []byte, ok bool) {
	if len(b) == 0 || b[0] != '"' {
		return nil, nil, false
	}
	for i := 1; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return b[1:i], b[i+1:], true
		}
	}
	return nil, nil, false
}

func Int(v []byte) int64 {
	n, _ := strconv.ParseInt(string(v), 10, 64)
	return n
}

func Float(v []byte) float64 {
	f, _ := strconv.ParseFloat(string(v), 64)
	return f
}
