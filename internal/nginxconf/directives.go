package nginxconf

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

type Context string

const (
	CtxMain           Context = "main"
	CtxEvents         Context = "events"
	CtxHTTP           Context = "http"
	CtxServer         Context = "server"
	CtxLocation       Context = "location"
	CtxUpstream       Context = "upstream"
	CtxServerIf       Context = "server_if"
	CtxLocationIf     Context = "location_if"
	CtxLimitExcept    Context = "limit_except"
	CtxStream         Context = "stream"
	CtxStreamServer   Context = "stream_server"
	CtxStreamUpstream Context = "stream_upstream"
	CtxMail           Context = "mail"
	CtxMailServer     Context = "mail_server"
)

type Form struct {
	Contexts []Context `json:"ctx"`
	Args     []int     `json:"args,omitempty"`
	Min      int       `json:"min,omitempty"`
	More     bool      `json:"more,omitempty"`
	Flag     bool      `json:"flag,omitempty"`
	Block    bool      `json:"block,omitempty"`
}

type Table struct {
	Source     string            `json:"source"`
	Directives map[string][]Form `json:"directives"`
}

//go:embed directives.json
var embedded []byte

var (
	defaultOnce  sync.Once
	defaultTable *Table
)

func Default() *Table {
	defaultOnce.Do(func() {
		t, err := LoadTable(embedded)
		if err != nil {
			panic(err)
		}
		defaultTable = t
	})
	return defaultTable
}

var current atomic.Pointer[Table]

func Use(t *Table) { current.Store(t) }

func Current() *Table {
	if t := current.Load(); t != nil {
		return t
	}
	return Default()
}

func LoadTable(data []byte) (*Table, error) {
	var t Table
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("directive table: %w", err)
	}
	if len(t.Directives) == 0 {
		return nil, fmt.Errorf("directive table is empty")
	}
	return &t, nil
}

func (t *Table) Names(ctx Context) []string {
	var out []string
	for name, forms := range t.Directives {
		if slices.ContainsFunc(forms, func(f Form) bool { return slices.Contains(f.Contexts, ctx) }) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (f Form) accepts(n int) bool {
	if f.Flag {
		return n == 1
	}
	if f.More {
		return n >= f.Min
	}
	return slices.Contains(f.Args, n)
}

func (f Form) Usage() string {
	switch {
	case f.Flag:
		return "on or off"
	case f.More && f.Min == 0:
		return "any number of arguments"
	case f.More:
		return fmt.Sprintf("at least %d argument%s", f.Min, plural(f.Min))
	}
	parts := make([]string, len(f.Args))
	for i, n := range f.Args {
		parts[i] = fmt.Sprint(n)
	}
	switch len(parts) {
	case 0:
		return "no arguments"
	case 1:
		if f.Args[0] == 0 {
			return "no arguments"
		}
		return fmt.Sprintf("%s argument%s", parts[0], plural(f.Args[0]))
	}
	return fmt.Sprintf("%s or %s arguments", strings.Join(parts[:len(parts)-1], ", "), parts[len(parts)-1])
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
