package notices

import (
	"errors"
	"fmt"
	"strings"
)

var allowed = map[string]bool{
	"MIT": true, "MIT-0": true, "ISC": true, "0BSD": true, "Zlib": true,
	"BSD-2-Clause": true, "BSD-3-Clause": true, "Apache-2.0": true, "MPL-2.0": true,
	"CC0-1.0": true, "Unlicense": true, "BlueOak-1.0.0": true, "Python-2.0": true,
	"AGPL-3.0": true, "AGPL-3.0-only": true, "AGPL-3.0-or-later": true,
	"GPL-3.0": true, "GPL-3.0-only": true, "GPL-3.0-or-later": true, "GPL-2.0-or-later": true,
	"LGPL-3.0": true, "LGPL-3.0-only": true, "LGPL-3.0-or-later": true, "LGPL-2.1-or-later": true,
}

var exceptions = map[string]bool{"LLVM-exception": true}

var errExpr = errors.New("not an SPDX expression")

func Check(expr string) error {
	p := &parser{toks: tokens(expr)}
	ok, err := p.or()
	if err == nil && p.i != len(p.toks) {
		err = errExpr
	}
	if err != nil {
		return fmt.Errorf("license %q: %w", expr, err)
	}
	if !ok {
		return fmt.Errorf("license %q is not allowed with %s", expr, License)
	}
	return nil
}

func tokens(s string) []string {
	s = strings.NewReplacer("(", " ( ", ")", " ) ").Replace(s)
	out := strings.Fields(s)
	for i, t := range out {
		if u := strings.ToUpper(t); u == "AND" || u == "OR" || u == "WITH" {
			out[i] = u
		}
	}
	return out
}

type parser struct {
	toks []string
	i    int
}

func (p *parser) peek() string {
	if p.i < len(p.toks) {
		return p.toks[p.i]
	}
	return ""
}

func (p *parser) or() (bool, error) {
	ok, err := p.and()
	for err == nil && p.peek() == "OR" {
		p.i++
		var next bool
		next, err = p.and()
		ok = ok || next
	}
	return ok, err
}

func (p *parser) and() (bool, error) {
	ok, err := p.atom()
	for err == nil && p.peek() == "AND" {
		p.i++
		var next bool
		next, err = p.atom()
		ok = ok && next
	}
	return ok, err
}

func (p *parser) atom() (bool, error) {
	t := p.peek()
	p.i++
	switch t {
	case "":
		return false, errExpr
	case "(":
		ok, err := p.or()
		if err != nil {
			return false, err
		}
		if p.peek() != ")" {
			return false, errExpr
		}
		p.i++
		return ok, nil
	case ")", "AND", "OR", "WITH":
		return false, errExpr
	}
	if p.peek() == "WITH" {
		p.i++
		ex := p.peek()
		p.i++
		if ex == "" || ex == "(" || ex == ")" {
			return false, errExpr
		}
		return allowed[t] && exceptions[ex], nil
	}
	return allowed[t], nil
}
