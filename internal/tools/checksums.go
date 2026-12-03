package tools

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
)

var sumLine = regexp.MustCompile(`^([0-9a-f]{64})\s+\*?(\S+)$`)

func SpecSums(ctx context.Context, client *http.Client, s Spec, arches []string) (map[string]string, error) {
	out := map[string]string{}
	files := map[string]map[string]string{}
	for _, arch := range arches {
		url := s.Checksums(arch)
		sums, ok := files[url]
		if !ok {
			var err error
			if sums, err = FetchSums(ctx, client, url); err != nil {
				return nil, fmt.Errorf("%s: %w", s.Name, err)
			}
			files[url] = sums
		}
		asset := path.Base(s.URL(arch))
		sum, ok := sums[asset]
		if !ok {
			return nil, fmt.Errorf("%s: %s is not listed in %s", s.Name, asset, url)
		}
		out[arch] = sum
	}
	return out, nil
}

func FetchSums(ctx context.Context, client *http.Client, url string) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return ParseSums(io.LimitReader(resp.Body, 4<<20))
}

func ParseSums(r io.Reader) (map[string]string, error) {
	sums := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if m := sumLine.FindStringSubmatch(strings.TrimSpace(sc.Text())); m != nil {
			sums[m[2]] = m[1]
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(sums) == 0 {
		return nil, errors.New("no checksums found")
	}
	return sums, nil
}
