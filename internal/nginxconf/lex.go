package nginxconf

import (
	"fmt"
	"sort"
	"strings"
)

type tokenKind int

const (
	tokWord tokenKind = iota
	tokSemi
	tokOpen
	tokClose
	tokComment
	tokEOF
)

type token struct {
	kind       tokenKind
	start, end int
	quoted     bool
}

type SyntaxError struct {
	Line, Col int
	Msg       string
}

func (e *SyntaxError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

type lexer struct {
	src  []byte
	pos  int
	strs [][2]int
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

func (lx *lexer) errAt(pos int, format string, args ...any) error {
	line, col := position(lx.src, pos)
	return &SyntaxError{Line: line, Col: col, Msg: fmt.Sprintf(format, args...)}
}

func (lx *lexer) next() (token, error) {
	for lx.pos < len(lx.src) && isSpace(lx.src[lx.pos]) {
		lx.pos++
	}
	start := lx.pos
	if lx.pos >= len(lx.src) {
		return token{kind: tokEOF, start: start, end: start}, nil
	}
	switch c := lx.src[lx.pos]; c {
	case ';':
		lx.pos++
		return token{kind: tokSemi, start: start, end: lx.pos}, nil
	case '{':
		lx.pos++
		return token{kind: tokOpen, start: start, end: lx.pos}, nil
	case '}':
		lx.pos++
		return token{kind: tokClose, start: start, end: lx.pos}, nil
	case '#':
		for lx.pos < len(lx.src) && lx.src[lx.pos] != '\n' {
			lx.pos++
		}
		return token{kind: tokComment, start: start, end: lx.pos}, nil
	case '"', '\'':
		lx.pos++
		for {
			if lx.pos >= len(lx.src) {
				return token{}, lx.errAt(start, "unterminated quoted string")
			}
			ch := lx.src[lx.pos]
			lx.pos++
			if ch == '\\' {
				lx.pos++
				continue
			}
			if ch == c {
				break
			}
		}
		if lx.pos < len(lx.src) {
			if n := lx.src[lx.pos]; !isSpace(n) && n != ';' && n != '{' && n != ')' {
				return token{}, lx.errAt(lx.pos, "unexpected %q after a quoted string", n)
			}
		}
		return token{kind: tokWord, start: start, end: lx.pos, quoted: true}, nil
	}
	variable := false
	for lx.pos < len(lx.src) {
		ch := lx.src[lx.pos]
		if ch == '{' && variable {
			lx.pos++
			continue
		}
		variable = false
		switch {
		case ch == '\\':
			lx.pos += 2
			continue
		case ch == '$':
			variable = true
		case isSpace(ch) || ch == ';' || ch == '{':
			return token{kind: tokWord, start: start, end: lx.pos}, nil
		}
		lx.pos++
	}
	if lx.pos > len(lx.src) {
		lx.pos = len(lx.src)
	}
	return token{kind: tokWord, start: start, end: lx.pos}, nil
}

func (lx *lexer) luaBlock(open int) (int, error) {
	depth := 1
	i := open + 1
	src := lx.src
	for i < len(src) {
		c := src[i]
		switch {
		case c == '-' && i+1 < len(src) && src[i+1] == '-':
			i += 2
			if lvl, ok := longOpen(src, i); ok {
				end, ok := longClose(src, i+lvl+2, lvl)
				if !ok {
					return 0, lx.errAt(i, "unterminated Lua comment")
				}
				lx.strs = append(lx.strs, [2]int{i, end})
				i = end
				continue
			}
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '[':
			if lvl, ok := longOpen(src, i); ok {
				end, ok := longClose(src, i+lvl+2, lvl)
				if !ok {
					return 0, lx.errAt(i, "unterminated Lua string")
				}
				lx.strs = append(lx.strs, [2]int{i, end})
				i = end
				continue
			}
			i++
		case c == '"' || c == '\'':
			s := i
			i++
			for i < len(src) && src[i] != c {
				switch src[i] {
				case '\\':
					i++
				case '\n':
					return 0, lx.errAt(s, "unterminated Lua string")
				}
				i++
			}
			if i >= len(src) {
				return 0, lx.errAt(s, "unterminated Lua string")
			}
			i++
			lx.strs = append(lx.strs, [2]int{s, i})
		case c == '{':
			depth++
			i++
		case c == '}':
			depth--
			if depth == 0 {
				lx.pos = i + 1
				return i, nil
			}
			i++
		default:
			i++
		}
	}
	return 0, lx.errAt(open, "unterminated Lua block")
}

func longOpen(src []byte, i int) (int, bool) {
	if i >= len(src) || src[i] != '[' {
		return 0, false
	}
	j := i + 1
	for j < len(src) && src[j] == '=' {
		j++
	}
	if j < len(src) && src[j] == '[' {
		return j - i - 1, true
	}
	return 0, false
}

func longClose(src []byte, i, lvl int) (int, bool) {
	closing := "]" + strings.Repeat("=", lvl) + "]"
	k := strings.Index(string(src[i:]), closing)
	if k < 0 {
		return 0, false
	}
	return i + k + len(closing), true
}

func lineStarts(src []byte) []int {
	starts := []int{0}
	for i, c := range src {
		if c == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func lineCol(starts []int, pos int) (line, col int) {
	i := sort.Search(len(starts), func(i int) bool { return starts[i] > pos }) - 1
	return i + 1, pos - starts[i] + 1
}

func position(src []byte, pos int) (line, col int) {
	line = 1
	last := -1
	for i := 0; i < pos && i < len(src); i++ {
		if src[i] == '\n' {
			line++
			last = i
		}
	}
	return line, pos - last
}

func unquote(raw string, quoted bool) string {
	if quoted {
		raw = raw[1 : len(raw)-1]
	}
	if !strings.Contains(raw, `\`) {
		return raw
	}
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c != '\\' || i+1 >= len(raw) {
			b.WriteByte(c)
			continue
		}
		switch n := raw[i+1]; n {
		case '"', '\'', '\\':
			b.WriteByte(n)
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'n':
			b.WriteByte('\n')
		default:
			b.WriteByte(c)
			b.WriteByte(n)
		}
		i++
	}
	return b.String()
}
