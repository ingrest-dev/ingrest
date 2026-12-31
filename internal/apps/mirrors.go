package apps

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/moby/client"
)

const buildkitConfig = "etc/buildkit/buildkitd.toml"

var hubHosts = []string{"docker.io", "index.docker.io", "registry-1.docker.io"}

func buildkitMirrors(ctx context.Context, cli *client.Client) (string, error) {
	res, err := cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return "", err
	}
	if res.Info.RegistryConfig == nil {
		return "", nil
	}
	return mirrorConfig(res.Info.RegistryConfig.Mirrors), nil
}

func mirrorConfig(mirrors []string) string {
	var hosts []string
	var plain strings.Builder
	for _, m := range mirrors {
		u, err := url.Parse(m)
		if err != nil || strings.Trim(u.Path, "/") != "" || slices.Contains(hubHosts, u.Hostname()) || !outside(u.Hostname()) {
			continue
		}
		host := strconv.QuoteToASCII(u.Host)
		if slices.Contains(hosts, host) {
			continue
		}
		hosts = append(hosts, host)
		if u.Scheme == "http" {
			fmt.Fprintf(&plain, "\n[registry.%s]\n  http = true\n", host)
		}
	}
	if len(hosts) == 0 {
		return ""
	}
	return "[registry.\"docker.io\"]\n  mirrors = [" + strings.Join(hosts, ", ") + "]\n" + plain.String()
}

func outside(host string) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		return !a.Unmap().IsLoopback() && !a.Unmap().IsUnspecified()
	}
	return host != "" && host != "localhost" && !strings.HasSuffix(host, ".localhost")
}

func writeBuildkitConfig(ctx context.Context, cli *client.Client, id, conf string) error {
	if conf == "" {
		return nil
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range []*tar.Header{
		{Typeflag: tar.TypeDir, Name: "etc/buildkit/", Mode: 0o755},
		{Typeflag: tar.TypeReg, Name: buildkitConfig, Mode: 0o644, Size: int64(len(conf))},
	} {
		if err := w.WriteHeader(h); err != nil {
			return err
		}
	}
	if _, err := w.Write([]byte(conf)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	_, err := cli.CopyToContainer(ctx, id, client.CopyToContainerOptions{DestinationPath: "/", Content: &b})
	return err
}
