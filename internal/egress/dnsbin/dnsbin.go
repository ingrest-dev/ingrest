package dnsbin

import (
	"bytes"
	"compress/gzip"
	"debug/elf"
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const Name = "ingrest-dns"

//go:embed all:dist
var dist embed.FS

func embedded() []byte {
	b, _ := dist.ReadFile("dist/" + Name + ".gz")
	return b
}

var machines = map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}

func Install(dir string) (string, error) { return install(dir, embedded(), runtime.GOARCH) }

func install(dir string, gz []byte, arch string) (string, error) {
	if len(gz) == 0 {
		return "", nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return "", fmt.Errorf("embedded resolver: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(zr, 64<<20))
	if err != nil {
		return "", fmt.Errorf("embedded resolver: %w", err)
	}
	f, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("embedded resolver: %w", err)
	}
	if want, ok := machines[arch]; !ok || f.Machine != want {
		return "", fmt.Errorf("embedded resolver is built for %s, not %s", f.Machine, arch)
	}
	path := filepath.Join(dir, Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if _, err := fsutil.WriteIfChanged(path, raw, 0o755); err != nil {
		return "", err
	}
	return path, nil
}
