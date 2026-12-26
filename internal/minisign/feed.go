package minisign

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/upstream"
)

const (
	TrustedBotsBase = upstream.TrustedBots
	TrustedBotsKey  = "RWTL/AmYyVkstBnn2TyPujxju9+AjhF7C/NxS4rnLh2IDsUm5xKXurJX"
	FeedSigMax      = 4096
	feedMaxAge      = 14 * 24 * time.Hour
	feedClockSkew   = 24 * time.Hour
)

func VerifyFeed(key, raw string, body []byte, sig string, last int64, now time.Time) (int64, error) {
	pk, err := ParsePublicKey(key)
	if err != nil {
		return 0, err
	}
	trusted, err := pk.VerifyTrusted(body, sig)
	if err != nil {
		return 0, fmt.Errorf("signature check failed: %w", err)
	}
	var ts int64
	var file string
	for f := range strings.SplitSeq(trusted, "\t") {
		if v, ok := strings.CutPrefix(f, "timestamp:"); ok {
			ts, _ = strconv.ParseInt(v, 10, 64)
		}
		if v, ok := strings.CutPrefix(f, "file:"); ok {
			file = v
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return 0, err
	}
	if file != path.Base(u.Path) {
		return 0, fmt.Errorf("the signature is for %q, not this list", file)
	}
	if ts <= 0 {
		return 0, errors.New("the signature has no timestamp")
	}
	if time.Unix(ts, 0).Sub(now) > feedClockSkew {
		return 0, fmt.Errorf("the signature is dated %s, in the future: check the server clock", time.Unix(ts, 0).UTC().Format(time.DateTime))
	}
	if last > now.Unix() {
		last = now.Unix()
	}
	if ts < last {
		return 0, errors.New("the signed list is older than the one in use")
	}
	if now.Sub(time.Unix(ts, 0)) > feedMaxAge {
		return 0, fmt.Errorf("the signed list is from %s, more than %d days old: its publisher stopped updating it", time.Unix(ts, 0).UTC().Format(time.DateOnly), int(feedMaxAge.Hours()/24))
	}
	return min(ts, now.Unix()), nil
}
