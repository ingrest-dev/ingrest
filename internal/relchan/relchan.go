package relchan

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	CheckInterval = time.Hour
	MaxManifest   = 1 << 20
	maxSignature  = 4096
)

var semverRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$`)

func Client() *http.Client {
	return &http.Client{Timeout: 10 * time.Minute}
}

func Get(ctx context.Context, client *http.Client, rawURL string, limit int64, w io.Writer) (int64, error) {
	ctx, guard, stop := httpx.WatchDownload(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "ingrest/"+version.Version)
	resp, err := client.Do(req)
	if err != nil {
		return 0, httpx.StallError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	n, err := io.Copy(w, guard.Reader(io.LimitReader(resp.Body, limit+1)))
	if err != nil {
		return n, httpx.StallError(ctx, err)
	}
	if n > limit {
		return n, fmt.Errorf("GET %s: response is larger than %d bytes", rawURL, limit)
	}
	return n, nil
}

func Fetch(ctx context.Context, client *http.Client, pk *minisign.PublicKey, base, file string) ([]byte, error) {
	var manifest, sig strings.Builder
	if _, err := Get(ctx, client, base+"/"+file, MaxManifest, &manifest); err != nil {
		return nil, err
	}
	if _, err := Get(ctx, client, base+"/"+file+".minisig", maxSignature, &sig); err != nil {
		return nil, err
	}
	trusted, err := pk.VerifyTrusted([]byte(manifest.String()), sig.String())
	if err != nil {
		return nil, fmt.Errorf("manifest %s: %w", file, err)
	}
	if signed := signedFile(trusted); signed != file {
		return nil, fmt.Errorf("manifest %s: the signature is for %q", file, signed)
	}
	return []byte(manifest.String()), nil
}

func signedFile(trusted string) string {
	for _, f := range strings.Fields(trusted) {
		if name, ok := strings.CutPrefix(f, "file:"); ok {
			return name
		}
	}
	return ""
}

func Due(checkedAt *time.Time, now time.Time) bool {
	return checkedAt == nil || now.Sub(*checkedAt) >= CheckInterval
}

func NextCheck(checkedAt *time.Time, now time.Time) time.Time {
	if checkedAt == nil {
		return now
	}
	return checkedAt.Add(CheckInterval)
}

func Published(v string) bool {
	_, pre, ok := parse(v)
	return ok && !slices.Contains(strings.Split(pre, "."), "dev")
}

func Valid(v string) bool {
	_, _, ok := parse(v)
	return ok
}

func parse(v string) ([3]int, string, bool) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return [3]int{}, "", false
	}
	var n [3]int
	for i := range 3 {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return n, m[4], true
}

func Satisfies(v, minimum string) bool {
	n, vpre, ok := parse(v)
	if minimum == "" || !ok {
		return true
	}
	m, pre, ok := parse(minimum)
	if !ok {
		return true
	}
	if pre != "" && m == n && strings.Split(vpre, ".")[0] == "dev" {
		return false
	}
	if !Newer(minimum, v) {
		return true
	}
	return pre == "" && m == n
}

func Same(a, b string) bool {
	return Valid(a) && Valid(b) && !Newer(a, b) && !Newer(b, a)
}

func Newer(candidate, current string) bool {
	c, cpre, ok := parse(candidate)
	if !ok {
		return false
	}
	cur, curpre, ok := parse(current)
	if !ok {
		return true
	}
	for i := range 3 {
		if c[i] != cur[i] {
			return c[i] > cur[i]
		}
	}
	switch {
	case cpre == curpre:
		return false
	case cpre == "":
		return true
	case curpre == "":
		return false
	}
	return comparePre(cpre, curpre) > 0
}

func comparePre(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		if c := compareIdent(x[i], y[i]); c != 0 {
			return c
		}
	}
	return len(x) - len(y)
}

func compareIdent(a, b string) int {
	na, aerr := strconv.ParseUint(a, 10, 64)
	nb, berr := strconv.ParseUint(b, 10, 64)
	switch {
	case aerr == nil && berr == nil:
		return cmp.Compare(na, nb)
	case aerr == nil:
		return -1
	case berr == nil:
		return 1
	}
	return strings.Compare(a, b)
}
