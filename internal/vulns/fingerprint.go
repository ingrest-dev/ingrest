package vulns

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	dbRefresh = 12 * time.Hour
)

func reportInputs(tg target, rep *report) []string {
	if tg.kind != KindSite || rep == nil {
		return nil
	}
	var out []string
	for _, r := range rep.Results {
		if r.Target == "" || filepath.IsAbs(r.Target) || strings.HasPrefix(filepath.Clean(r.Target), "..") {
			continue
		}
		out = append(out, filepath.Clean(r.Target))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func fingerprint(tg target, inputs []string) string {
	h := sha256.New()
	switch tg.kind {
	case KindImage:
		fmt.Fprintf(h, "img\x00%s", tg.iid)
	case KindHost:
		fmt.Fprintf(h, "host\x00%s", tg.hostStamp)
	case KindContainer:
		fmt.Fprintf(h, "ctr\x00%s\x00%s\x00%s", tg.iid, tg.containerID, tg.started.UTC().Format(time.RFC3339Nano))
	default:
		fmt.Fprintf(h, "site\x00%t\x00%s", tg.php, statKey(tg.path))
		dirs := map[string]bool{}
		for _, in := range inputs {
			p := filepath.Join(tg.path, in)
			fmt.Fprintf(h, "\x00%s=%s", in, statKey(p))
			dirs[filepath.Dir(p)] = true
		}
		for _, d := range slices.Sorted(maps.Keys(dirs)) {
			fmt.Fprintf(h, "\x00%s=%s", d, statKey(d))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func statKey(p string) string {
	fi, err := os.Lstat(p)
	if err != nil {
		return "-"
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}
