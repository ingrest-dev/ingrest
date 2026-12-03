package components

import (
	"maps"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

type Tool struct {
	Version string
	SHA256  map[string]string
}

type Resolver interface {
	Image(name string) (string, bool)
	Tool(name string) (Tool, bool)
}

type holder struct{ r Resolver }

var current atomic.Pointer[holder]

func Use(r Resolver) {
	if r == nil {
		current.Store(nil)
		return
	}
	current.Store(&holder{r})
}

func resolver() Resolver {
	if h := current.Load(); h != nil {
		return h.r
	}
	return nil
}

func Image(name, floor string) string {
	r := resolver()
	if r == nil {
		return floor
	}
	ref, ok := r.Image(name)
	if !ok || numbers(strings.SplitN(Tag(ref), "-", 2)[0]) == nil || Newer(Tag(floor), Tag(ref)) {
		return floor
	}
	return ref
}

func ToolPin(name string, floor Tool) Tool {
	r := resolver()
	if r == nil {
		return floor
	}
	t, ok := r.Tool(name)
	if !ok || len(t.SHA256) == 0 || !Newer(t.Version, floor.Version) {
		return floor
	}
	return Tool{Version: t.Version, SHA256: maps.Clone(t.SHA256)}
}

func Version(ref string) string {
	v := engine.ImageVersion(ref)
	v, _, _ = strings.Cut(v, "-")
	return v
}

func build(v string) (int, bool) {
	_, rest, ok := strings.Cut(v, "-")
	if !ok {
		return 0, false
	}
	rest, _, _ = strings.Cut(rest, "-")
	n, err := strconv.Atoi(rest)
	return n, err == nil
}

func numbers(v string) []int {
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return nil
	}
	var out []int
	for p := range strings.SplitSeq(v, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func Newer(candidate, current string) bool {
	if c := compare(candidate, current); c != 0 {
		return c > 0
	}
	x, okA := build(candidate)
	y, okB := build(current)
	return okA && okB && x > y
}

func compare(candidate, current string) int {
	main := func(v string) string { v, _, _ = strings.Cut(v, "-"); return v }
	a, b := numbers(main(candidate)), numbers(main(current))
	if a == nil || b == nil {
		return 0
	}
	for i := range max(len(a), len(b)) {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x - y
		}
	}
	return 0
}

func Tag(ref string) string { return engine.ImageVersion(ref) }

func SameVersion(a, b string) bool { return !Newer(a, b) && !Newer(b, a) }

func Digest(ref string) string {
	_, d, _ := strings.Cut(ref, "@sha256:")
	return d
}

func Outdated(running, want string) bool {
	if running == want {
		return false
	}
	cur := Tag(running)
	if numbers(strings.SplitN(cur, "-", 2)[0]) == nil {
		return true
	}
	if Newer(Tag(want), cur) {
		return true
	}
	return SameVersion(Tag(want), cur) && Digest(want) != "" && Digest(want) != Digest(running)
}
