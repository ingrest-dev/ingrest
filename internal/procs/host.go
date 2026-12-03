package procs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

var showProps = []string{"LoadState", "ActiveState", "SubState", "Result", "MainPID", "NRestarts", "ActiveEnterTimestamp", "MemoryCurrent", "CPUUsageNSec", "ExecMainStatus", "UnitFileState"}

type Host interface {
	WriteFile(path string, data []byte, perm os.FileMode) error
	ReadFile(path string) ([]byte, error)
	Remove(path string) error
	Systemctl(ctx context.Context, args ...string) error
	Show(ctx context.Context, units []string) (map[string]map[string]string, error)
	Journal(ctx context.Context, unit string, lines int, after string) ([]ProcLogLine, error)
	CheckUser(spec string) error
	DirExists(path string) bool
}

type OSHost struct{}

func (OSHost) WriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, data, perm)
}

func (OSHost) CheckUser(spec string) error {
	name, group, _ := strings.Cut(spec, ":")
	if _, err := user.Lookup(name); err != nil {
		return invalid("spec.user", "no such user %s", name)
	}
	if group != "" {
		if _, err := user.LookupGroup(group); err != nil {
			return invalid("spec.user", "no such group %s", group)
		}
	}
	return nil
}

func (OSHost) DirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func (OSHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (OSHost) Remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (OSHost) Systemctl(ctx context.Context, args ...string) error { return systemd.Run(ctx, args...) }

func (OSHost) Show(ctx context.Context, units []string) (map[string]map[string]string, error) {
	return systemd.Show(ctx, showProps, units...)
}

func (OSHost) Journal(ctx context.Context, unit string, lines int, after string) ([]ProcLogLine, error) {
	args := []string{"--output=json", "--no-pager", "--unit=" + unit, "--lines=" + strconv.Itoa(lines)}
	if after != "" {
		args = append(args, "--after-cursor="+after)
	}
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out := []ProcLogLine{}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if l, ok := journalLine(sc.Bytes()); ok {
			out = append(out, l)
		}
	}
	if err := cmd.Wait(); err != nil && len(out) == 0 {
		return out, fmt.Errorf("journalctl: %w", err)
	}
	return out, nil
}

func journalLine(raw []byte) (ProcLogLine, bool) {
	var e map[string]any
	if json.Unmarshal(raw, &e) != nil {
		return ProcLogLine{}, false
	}
	str := func(k string) string {
		switch v := e[k].(type) {
		case string:
			return v
		case []any:
			b := make([]byte, 0, len(v))
			for _, x := range v {
				if f, ok := x.(float64); ok && f >= 0 && f < 256 {
					b = append(b, byte(f))
				}
			}
			return string(b)
		}
		return ""
	}
	l := ProcLogLine{Message: str("MESSAGE"), Cursor: str("__CURSOR"), Priority: 6}
	if us, err := strconv.ParseInt(str("__REALTIME_TIMESTAMP"), 10, 64); err == nil {
		l.Time = time.UnixMicro(us).UTC()
	}
	if p, err := strconv.Atoi(str("PRIORITY")); err == nil {
		l.Priority = p
	}
	return l, true
}
