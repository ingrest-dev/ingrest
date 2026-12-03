package guard

import (
	"bufio"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

func moduleName(entry string) string {
	name := path.Base(strings.TrimSpace(entry))
	for _, ext := range []string{".xz", ".zst", ".gz"} {
		name = strings.TrimSuffix(name, ext)
	}
	return strings.ReplaceAll(strings.TrimSuffix(name, ".ko"), "-", "_")
}

func trimCompression(p string) string {
	for _, ext := range []string{".xz", ".zst", ".gz"} {
		p = strings.TrimSuffix(p, ext)
	}
	return p
}

func readModuleIndex(dir string) (map[string]string, error) {
	shipped := map[string]bool{}
	order, err := os.ReadFile(dir + "/modules.order")
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(string(order)) {
		shipped[trimCompression(strings.TrimSpace(l))] = true
	}
	f, err := os.Open(dir + "/modules.dep")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		p, _, ok := strings.Cut(sc.Text(), ":")
		if ok && p != "" {
			out[moduleName(p)] = p
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for name, p := range out {
		if !strings.HasPrefix(p, "kernel/") || !shipped[trimCompression(p)] {
			delete(out, name)
		}
	}
	return out, nil
}

type fileStamp struct {
	mtime time.Time
	size  int64
}

type moduleIndex struct {
	dir    string
	mu     sync.Mutex
	stamps [2]fileStamp
	mods   map[string]string
}

func (m *moduleIndex) inTree(name string) bool {
	var stamps [2]fileStamp
	for i, f := range []string{"/modules.dep", "/modules.order"} {
		fi, err := os.Stat(m.dir + f)
		if err != nil {
			return false
		}
		stamps[i] = fileStamp{fi.ModTime(), fi.Size()}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.mods == nil || stamps != m.stamps {
		mods, err := readModuleIndex(m.dir)
		if err != nil {
			m.mods = nil
			return false
		}
		m.mods, m.stamps = mods, stamps
	}
	return m.mods[strings.ReplaceAll(name, "-", "_")] != ""
}

func kernelModules() func(string) bool {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return func(string) bool { return false }
	}
	m := &moduleIndex{dir: "/lib/modules/" + unix.ByteSliceToString(u.Release[:])}
	return m.inTree
}
