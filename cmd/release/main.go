package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
)

var platforms = []string{"linux_amd64", "linux_arm64"}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "manifest":
		err = manifest(os.Args[2:])
	case "components":
		err = componentsCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: release keygen -out DIR | release manifest -version V -channel C -dist DIR -key FILE [-notes FILE] [-security] | release components -key FILE [-in FILE] [-out DIR]")
	os.Exit(2)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	out := fs.String("out", ".", "directory for ingrest.pub and ingrest.key")
	_ = fs.Parse(args)
	pub, sec, err := minisign.GenerateKey()
	if err != nil {
		return err
	}
	keyPath := filepath.Join(*out, "ingrest.key")
	if err := writeNew(keyPath, sec.String()); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(*out, "ingrest.pub"), pub.String()); err != nil {
		return err
	}
	fmt.Printf("wrote %s and ingrest.pub; keep the secret key out of the repository\n", keyPath)
	return nil
}

func writeNew(path, body string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func sha256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

const (
	noticesFile = "THIRD_PARTY_NOTICES.txt"
	installFile = "install.sh"
	sumsFile    = "checksums.txt"
)

func distSums(dist string) ([]string, error) {
	entries, err := os.ReadDir(dist)
	if err != nil {
		return nil, err
	}
	var sums []string
	for _, e := range entries {
		name := e.Name()
		asset := strings.HasPrefix(name, "ingrest_") || strings.HasSuffix(name, ".deb") || strings.HasSuffix(name, ".rpm") || name == noticesFile || name == installFile
		if !e.Type().IsRegular() || !asset {
			continue
		}
		sum, _, err := sha256File(filepath.Join(dist, name))
		if err != nil {
			return nil, err
		}
		sums = append(sums, sum+"  "+name)
	}
	sort.Strings(sums)
	return sums, nil
}

func readNotes(path string) ([]panel.ReleaseNote, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []panel.ReleaseNote
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		kind, text, ok := strings.Cut(line, ":")
		kind = strings.ToLower(strings.TrimSpace(kind))
		if !ok || (kind != "new" && kind != "fix" && kind != "sec") {
			return nil, fmt.Errorf("notes: %q needs a new, fix or sec prefix", line)
		}
		out = append(out, panel.ReleaseNote{Kind: kind, Text: strings.TrimSpace(text)})
	}
	return out, sc.Err()
}

func manifest(args []string) error {
	fs := flag.NewFlagSet("manifest", flag.ExitOnError)
	ver := fs.String("version", "", "release version, as printed by ingrest version")
	channel := fs.String("channel", "stable", "stable or beta")
	dist := fs.String("dist", "dist", "directory with ingrest_<platform> binaries")
	keyPath := fs.String("key", "", "unencrypted minisign secret key")
	notesPath := fs.String("notes", "", "release notes, one per line: new|fix|sec: text")
	security := fs.Bool("security", false, "the release fixes security issues")
	previousPath := fs.String("previous", "", "manifest the channel serves now; carries security_version over (a missing file means none)")
	tag := fs.String("tag", "", "release tag the binaries are attached to; default the version with a v prefix")
	_ = fs.Parse(args)
	if *ver == "" || *keyPath == "" {
		return errors.New("-version and -key are required")
	}
	if !relchan.Published(*ver) {
		return fmt.Errorf("-version %q is not a published semantic version", *ver)
	}
	if *channel != "stable" && *channel != "beta" {
		return errors.New("-channel must be stable or beta")
	}
	if *tag == "" {
		*tag = "v" + strings.TrimPrefix(*ver, "v")
	}
	raw, err := os.ReadFile(*keyPath)
	if err != nil {
		return err
	}
	sk, err := minisign.ParseSecretKey(string(raw))
	if err != nil {
		return err
	}
	notes, err := readNotes(*notesPath)
	if err != nil {
		return err
	}
	sec := *security || slices.ContainsFunc(notes, func(n panel.ReleaseNote) bool { return n.Kind == "sec" })
	previous, err := readPrevious(*previousPath)
	if err != nil {
		return err
	}
	secVer, err := securityVersion(*ver, *channel, sec, previous)
	if err != nil {
		return err
	}
	rel := panel.Release{Version: *ver, Channel: *channel, PublishedAt: time.Now().UTC().Truncate(time.Second), Security: sec, SecurityVersion: secVer, Notes: notes, Schema: store.NewestMigration(), Assets: map[string]panel.ReleaseAsset{}}
	for _, p := range platforms {
		name := "ingrest_" + p
		sum, size, err := sha256File(filepath.Join(*dist, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		rel.Assets[p] = panel.ReleaseAsset{URL: "../" + *tag + "/" + name, SHA256: sum, Size: size}
	}
	if len(rel.Assets) == 0 {
		return fmt.Errorf("no ingrest_<platform> binaries in %s", *dist)
	}
	sums, err := distSums(*dist)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	file := *channel + ".json"
	if err := writeSigned(sk, *dist, file, data, *ver); err != nil {
		return err
	}
	if err := writeSigned(sk, *dist, sumsFile, []byte(strings.Join(sums, "\n")+"\n"), *ver); err != nil {
		return err
	}
	fmt.Printf("wrote %s and %s with signatures in %s\n", file, sumsFile, *dist)
	return nil
}

func writeSigned(sk *minisign.SecretKey, dir, file string, data []byte, ver string) error {
	if err := os.WriteFile(filepath.Join(dir, file), data, 0o600); err != nil {
		return err
	}
	sig := sk.Sign(data, fmt.Sprintf("timestamp:%d\tfile:%s\tversion:%s", time.Now().Unix(), file, ver))
	return os.WriteFile(filepath.Join(dir, file+".minisig"), []byte(sig), 0o600)
}

func readPrevious(path string) (*panel.Release, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r panel.Release
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("previous manifest %s: %w", path, err)
	}
	return &r, nil
}

func securityVersion(ver, channel string, security bool, previous *panel.Release) (string, error) {
	if security {
		return ver, nil
	}
	if previous == nil {
		return "", nil
	}
	if previous.Channel != channel {
		return "", fmt.Errorf("previous manifest is for channel %q, not %q", previous.Channel, channel)
	}
	carried := previous.SecurityVersion
	if previous.Security {
		carried = previous.Version
	}
	if carried == "" || relchan.Newer(carried, ver) {
		return "", nil
	}
	return carried, nil
}
