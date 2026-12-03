package edge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const AuthDir = "auth"

func IsAuthFile(name string) bool { return strings.HasPrefix(name, AuthDir+"/") }

var powKeyRe = regexp.MustCompile(`(geo \$sh_pow_key \{ default )"(?:[^"\\]|\\.)*"`)

func Redact(name string, data []byte) []byte {
	if !IsAuthFile(name) {
		if bytes.Contains(data, []byte("$sh_pow_key")) {
			return powKeyRe.ReplaceAll(data, []byte(`$1"<hidden>"`))
		}
		return data
	}
	var out bytes.Buffer
	for line := range bytes.Lines(data) {
		user, hash, ok := bytes.Cut(bytes.TrimRight(line, "\n"), []byte(":"))
		if !ok {
			continue
		}
		sum := sha256.Sum256(hash)
		out.Write(user)
		out.WriteString(":<hidden " + hex.EncodeToString(sum[:4]) + ">\n")
	}
	return out.Bytes()
}

func shareAuth(dir string, files map[string][]byte, workerGID int) error {
	var names []string
	for name := range files {
		if IsAuthFile(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	gid := -1
	if os.Geteuid() == 0 {
		gid = workerGID
	}
	dirs := []string{dir, filepath.Join(dir, AuthDir)}
	for _, d := range dirs {
		if err := os.Chown(d, -1, gid); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o750); err != nil {
			return err
		}
	}
	for _, name := range names {
		p := filepath.Join(dir, name)
		if filepath.Dir(p) != dirs[1] {
			continue
		}
		if err := os.Chown(p, -1, gid); err != nil {
			return err
		}
		if err := os.Chmod(p, 0o640); err != nil {
			return err
		}
	}
	return nil
}
