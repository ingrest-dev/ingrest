package main

import (
	"bufio"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type kind int

const (
	single kind = iota
	twoHost
	tiny
)

type vmTest struct {
	Name string
	Kind kind
}

var secondHostFuncs = []string{"secondHost", "secondBare"}

func discover(dir string) ([]vmTest, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	ctx := build.Default
	ctx.BuildTags = []string{"vm"}
	fset := token.NewFileSet()
	calls := map[string]map[string]bool{}
	tinyEnv := map[string]bool{}
	var tests []string
	for _, f := range files {
		if ok, err := ctx.MatchFile(dir, filepath.Base(f)); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := funcKey(fn)
			out := calls[key]
			if out == nil {
				out = map[string]bool{}
				calls[key] = out
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					switch f := n.Fun.(type) {
					case *ast.Ident:
						out[f.Name] = true
					case *ast.SelectorExpr:
						out["."+f.Sel.Name] = true
					}
				case *ast.Ident:
					out[n.Name] = true
				case *ast.BasicLit:
					if n.Kind == token.STRING && n.Value == `"VM_TINY"` {
						tinyEnv[key] = true
					}
				}
				return true
			})
			if strings.HasSuffix(f, "_test.go") && isTest(fn) {
				tests = append(tests, fn.Name.Name)
			}
		}
	}
	out := make([]vmTest, 0, len(tests))
	for _, name := range tests {
		k := single
		switch {
		case tinyEnv[name]:
			k = tiny
		case reaches(calls, name, secondHostFuncs):
			k = twoHost
		}
		out = append(out, vmTest{Name: name, Kind: k})
	}
	slices.SortFunc(out, func(a, b vmTest) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv != nil {
		return "." + fn.Name.Name
	}
	return fn.Name.Name
}

func isTest(fn *ast.FuncDecl) bool {
	if fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
		return false
	}
	params := fn.Type.Params.List
	if len(params) != 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "T"
}

func reaches(calls map[string]map[string]bool, from string, targets []string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		for next := range calls[cur] {
			if slices.Contains(targets, next) {
				return true
			}
			if _, ok := calls[next]; ok {
				stack = append(stack, next)
			}
		}
	}
	return false
}

const unknownSeconds = 60

func split(tests []string, durations map[string]float64, lanes int) [][]string {
	sorted := slices.Clone(tests)
	cost := func(name string) float64 {
		if d, ok := durations[name]; ok {
			return d
		}
		return unknownSeconds
	}
	slices.SortStableFunc(sorted, func(a, b string) int {
		if c := cost(b) - cost(a); c != 0 {
			if c > 0 {
				return 1
			}
			return -1
		}
		return strings.Compare(a, b)
	})
	out := make([][]string, lanes)
	load := make([]float64, lanes)
	for _, name := range sorted {
		i := 0
		for j := range load {
			if load[j] < load[i] {
				i = j
			}
		}
		out[i] = append(out[i], name)
		load[i] += cost(name)
	}
	for i := range out {
		slices.Sort(out[i])
	}
	return out
}

var resultLine = regexp.MustCompile(`^--- (PASS|FAIL|SKIP): (Test\w+) \(([0-9.]+)s\)`)

type result struct {
	Name    string
	Status  string
	Seconds float64
}

func results(r io.Reader) []result {
	var out []result
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		m := resultLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		s, _ := strconv.ParseFloat(m[3], 64)
		out = append(out, result{Name: m[2], Status: m[1], Seconds: s})
	}
	if err := sc.Err(); err != nil {
		out = append(out, result{Name: "log: " + err.Error(), Status: "FAIL"})
	}
	return out
}

func resultsOf(path string) []result {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	return results(f)
}

func runPattern(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = regexp.QuoteMeta(n)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}
