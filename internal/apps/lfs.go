package apps

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"golang.org/x/crypto/ssh"
)

const (
	lfsPointerMax = 1024
	lfsBatchSize  = 100
	lfsMediaType  = "application/vnd.git-lfs+json"
	lfsMaxTotal   = 4 << 30
)

var lfsOidRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

type lfsObject struct {
	Path string `json:"-"`
	Oid  string `json:"oid"`
	Size int64  `json:"size"`
}

type lfsEndpoint struct {
	Href   string            `json:"href"`
	Header map[string]string `json:"header"`
}

func parsePointer(b []byte) (lfsObject, bool) {
	if !bytes.HasPrefix(b, []byte("version https://git-lfs.github.com/spec/")) {
		return lfsObject{}, false
	}
	var o lfsObject
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		switch k {
		case "oid":
			o.Oid = strings.TrimPrefix(v, "sha256:")
		case "size":
			o.Size, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return o, lfsOidRe.MatchString(o.Oid) && o.Size >= 0
}

func lfsPointers(dir string) ([]lfsObject, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var out []lfsObject
	err = filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() && de.Name() == ".git" {
			return filepath.SkipDir
		}
		if !de.Type().IsRegular() {
			return nil
		}
		fi, err := de.Info()
		if err != nil || fi.Size() > lfsPointerMax {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		if o, ok := parsePointer(b); ok {
			o.Path = p
			out = append(out, o)
		}
		return nil
	})
	return out, err
}

func lfsURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("LFS needs an HTTPS or SSH remote: %s", raw)
	}
	u.User = nil
	p := strings.TrimSuffix(u.Path, "/")
	if !strings.HasSuffix(p, ".git") {
		p += ".git"
	}
	u.Path = p + "/info/lfs"
	return u.String(), nil
}

func sshTarget(raw string) (user, host, repoPath string, err error) {
	if m := scpRe.FindStringSubmatch(raw); m != nil {
		return m[1], m[2] + ":22", m[3], nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "ssh" {
		return "", "", "", fmt.Errorf("unsupported remote %s", raw)
	}
	user = "git"
	if u.User != nil && u.User.Username() != "" {
		user = u.User.Username()
	}
	host = u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "22")
	}
	return user, host, strings.TrimPrefix(u.Path, "/"), nil
}

func (c *Credentials) lfsAuthenticate(ctx context.Context, src AppSource) (lfsEndpoint, error) {
	user, host, repo, err := sshTarget(src.URL)
	if err != nil {
		return lfsEndpoint{}, err
	}
	signer, err := ssh.ParsePrivateKey(c.PrivateKey)
	if err != nil {
		return lfsEndpoint{}, err
	}
	cfg := &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: c.hostKeyCallback, Timeout: 20 * time.Second}
	conn, err := (&net.Dialer{Timeout: 20 * time.Second}).DialContext(ctx, "tcp", host)
	if err != nil {
		return lfsEndpoint{}, err
	}
	sc, chans, reqs, err := ssh.NewClientConn(conn, host, cfg)
	if err != nil {
		_ = conn.Close()
		return lfsEndpoint{}, err
	}
	client := ssh.NewClient(sc, chans, reqs)
	defer func() { _ = client.Close() }()
	sess, err := client.NewSession()
	if err != nil {
		return lfsEndpoint{}, err
	}
	defer func() { _ = sess.Close() }()
	var stderr bytes.Buffer
	sess.Stderr = &stderr
	out, err := sess.Output("git-lfs-authenticate '" + strings.ReplaceAll(repo, "'", "") + "' download")
	if err != nil {
		return lfsEndpoint{}, fmt.Errorf("git-lfs-authenticate: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var ep lfsEndpoint
	if err := json.Unmarshal(out, &ep); err != nil || ep.Href == "" {
		return lfsEndpoint{}, errors.New("git-lfs-authenticate returned no endpoint")
	}
	return ep, nil
}

func lfsEndpointFor(ctx context.Context, src AppSource, cred *Credentials) (lfsEndpoint, error) {
	if src.Auth == "key" {
		return cred.lfsAuthenticate(ctx, src)
	}
	href, err := lfsURL(src.URL)
	if err != nil {
		return lfsEndpoint{}, err
	}
	ep := lfsEndpoint{Href: href, Header: map[string]string{}}
	if (src.Auth == "token" || src.Auth == AuthGitHubApp) && cred.Token != "" {
		ep.Header["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(tokenUser(src.Provider)+":"+cred.Token))
	}
	return ep, nil
}

type lfsBatchResponse struct {
	Objects []struct {
		Oid     string `json:"oid"`
		Size    int64  `json:"size"`
		Actions struct {
			Download *lfsEndpoint `json:"download"`
		} `json:"actions"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"objects"`
	Message string `json:"message"`
}

func FetchLFS(ctx context.Context, dir string, src AppSource, cred *Credentials, logf func(string, ...any)) error {
	objs, err := lfsPointers(dir)
	if err != nil || len(objs) == 0 {
		return err
	}
	var total int64
	for _, o := range objs {
		total += o.Size
	}
	if total > lfsMaxTotal {
		return fmt.Errorf("LFS objects take %s, more than the %s limit", fsutil.HumanBytes(total), fsutil.HumanBytes(lfsMaxTotal))
	}
	logf("Git LFS: %d objects, %s", len(objs), fsutil.HumanBytes(total))
	ep, err := lfsEndpointFor(ctx, src, cred)
	if err != nil {
		return fmt.Errorf("git lfs: %w", err)
	}
	hc := &http.Client{Timeout: 30 * time.Minute}
	for start := 0; start < len(objs); start += lfsBatchSize {
		chunk := objs[start:min(start+lfsBatchSize, len(objs))]
		if err := lfsBatch(ctx, hc, ep, chunk); err != nil {
			return fmt.Errorf("git lfs: %w", err)
		}
	}
	return nil
}

func lfsBatch(ctx context.Context, hc *http.Client, ep lfsEndpoint, objs []lfsObject) error {
	body, _ := json.Marshal(map[string]any{"operation": "download", "transfers": []string{"basic"}, "objects": objs, "hash_algo": "sha256"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(ep.Href, "/")+"/objects/batch", bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range ep.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", lfsMediaType)
	req.Header.Set("Content-Type", lfsMediaType)
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	var br lfsBatchResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&br); err != nil && res.StatusCode == http.StatusOK {
		return fmt.Errorf("batch response: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("batch request: %s %s", res.Status, br.Message)
	}
	byOid := map[string][]lfsObject{}
	for _, o := range objs {
		byOid[o.Oid] = append(byOid[o.Oid], o)
	}
	for _, o := range br.Objects {
		targets := byOid[o.Oid]
		if len(targets) == 0 {
			continue
		}
		if o.Error != nil {
			return fmt.Errorf("%s: %d %s", targets[0].Path, o.Error.Code, o.Error.Message)
		}
		if o.Actions.Download == nil {
			return fmt.Errorf("%s: the server returned no download link", targets[0].Path)
		}
		if err := lfsDownload(ctx, hc, *o.Actions.Download, targets); err != nil {
			return err
		}
		delete(byOid, o.Oid)
	}
	for _, t := range byOid {
		return fmt.Errorf("%s: missing in the batch response", t[0].Path)
	}
	return nil
}

func lfsDownload(ctx context.Context, hc *http.Client, link lfsEndpoint, targets []lfsObject) error {
	o := targets[0]
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.Href, nil)
	if err != nil {
		return err
	}
	for k, v := range link.Header {
		req.Header.Set(k, v)
	}
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: download %s", o.Path, res.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(o.Path), ".lfs-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(res.Body, o.Size+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != o.Size || hex.EncodeToString(h.Sum(nil)) != o.Oid {
		return fmt.Errorf("%s: the downloaded object does not match its pointer", o.Path)
	}
	for _, t := range targets {
		fi, err := os.Stat(t.Path)
		if err != nil {
			return err
		}
		if err := copyFile(tmp.Name(), t.Path, fi.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
