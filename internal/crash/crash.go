package crash

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/ingrest-dev/ingrest/internal/textx"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	KindFatal = "fatal"
	KindPanic = "panic"
	KindUI    = "ui"

	module = "github.com/ingrest-dev/ingrest/"
)

type Event struct {
	Kind    string
	Source  string
	Message string
	Stack   string
	Version string
}

var (
	sink    atomic.Pointer[func(Event)]
	current atomic.Value
	reports = rate.NewLimiter(rate.Every(time.Second), 20)
)

func Current() string {
	p, _ := current.Load().(string)
	return p
}

func SetSink(f func(Event)) {
	if f == nil {
		sink.Store(nil)
		return
	}
	sink.Store(&f)
}

func Report(source string, recovered any, stack []byte) {
	ev := Event{Kind: KindPanic, Source: source, Message: fmt.Sprint(recovered), Stack: string(stack)}
	slog.Error("panic", "source", source, "panic", ev.Message, "stack", ev.Stack)
	if f := sink.Load(); f != nil && reports.Allow() {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("crash sink panicked", "panic", r, "stack", string(debug.Stack()))
				}
			}()
			(*f)(ev)
		}()
	}
}

func Recover(source string, also func(recovered any)) {
	r := recover()
	if r == nil {
		return
	}
	Report(source, r, debug.Stack())
	if also != nil {
		also(r)
	}
}

func Arm(dataDir string) (string, error) {
	dir := filepath.Join(dataDir, "crashes")
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec
		return "", err
	}
	path := filepath.Join(dir, strconv.FormatInt(time.Now().UnixNano(), 10)+"."+hex.EncodeToString([]byte(version.Version))+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		return "", err
	}
	current.Store(path)
	return path, nil
}

var (
	goroutineLine = regexp.MustCompile(`^goroutine \d+ \[`)
	frameArgs     = regexp.MustCompile(`\([^()]*\)$`)
	fileLine      = regexp.MustCompile(`^\S.*?:\d+`)
)

func FileVersion(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".log")
	_, enc, ok := strings.Cut(name, ".")
	if !ok {
		return ""
	}
	v, err := hex.DecodeString(enc)
	if err != nil {
		return ""
	}
	return string(v)
}

func ParseFatal(raw string) Event {
	raw = strings.TrimSpace(raw)
	msg, rest, _ := strings.Cut(raw, "\n")
	msg = strings.TrimSpace(msg)
	for _, line := range strings.Split(rest, "\n") {
		if strings.HasPrefix(line, "\t") || goroutineLine.MatchString(line) || line == "" {
			break
		}
		msg += " " + strings.TrimSpace(line)
	}
	return Event{Kind: KindFatal, Source: "process", Message: textx.Cut(msg, 2000), Stack: raw}
}

type frame struct {
	fn, file string
}

func frames(stack string) []frame {
	lines := strings.Split(stack, "\n")
	var out []frame
	for i := 0; i+1 < len(lines); i++ {
		fn := strings.TrimSpace(lines[i])
		file := lines[i+1]
		if !strings.HasPrefix(file, "\t") || fn == "" || strings.HasPrefix(fn, "goroutine ") {
			continue
		}
		out = append(out, frame{fn: frameArgs.ReplaceAllString(fn, ""), file: fileLine.FindString(strings.TrimSpace(file))})
		i++
	}
	return out
}

func ownFrames(stack string) []frame {
	all := frames(firstGoroutine(stack))
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].fn == "panic" {
			all = all[i+1:]
			break
		}
	}
	var out []frame
	for _, f := range all {
		if strings.HasPrefix(f.fn, module) {
			out = append(out, f)
		}
	}
	return out
}

func Signature(ev Event) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00", ev.Kind, Shape(firstLine(ev.Message)))
	n := 0
	for _, f := range ownFrames(ev.Stack) {
		_, _ = fmt.Fprintf(h, "%s\x00", f.fn)
		if n++; n == 5 {
			break
		}
	}
	if n == 0 {
		_, _ = fmt.Fprintf(h, "%s\x00", ev.Source)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

var variable = regexp.MustCompile(`0x[0-9a-fA-F]+|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9]+`)

func Shape(s string) string {
	return variable.ReplaceAllString(s, "#")
}

func OwnStack(stack string, limit int) string {
	var b strings.Builder
	for _, f := range ownFrames(stack) {
		line := strings.TrimPrefix(f.fn, module) + "\n\t" + trimFile(f.file) + "\n"
		if b.Len()+len(line) > limit {
			break
		}
		b.WriteString(line)
	}
	return strings.TrimSpace(b.String())
}

func firstGoroutine(stack string) string {
	start := strings.Index(stack, "goroutine ")
	if start < 0 {
		return stack
	}
	rest := stack[start:]
	if end := strings.Index(rest, "\n\ngoroutine "); end >= 0 {
		return rest[:end]
	}
	return rest
}

func trimFile(file string) string {
	if i := strings.Index(file, module); i >= 0 {
		return file[i+len(module):]
	}
	return file
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
