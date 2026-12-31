package backups

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/secrets"
)

const (
	digestChunk    = 16 << 20
	maxDigestChunk = 64 << 20
	maxManifest    = 64 << 20
	signatureField = "signature"
)

type manifestSignature struct {
	Key string `json:"key"`
	MAC string `json:"mac"`
}

type manifestDigests struct {
	Chunk int               `json:"chunk"`
	Files map[string]string `json:"files"`
}

type manifestKey struct {
	id  string
	key []byte
}

func newManifestKey(box *secrets.Box) *manifestKey {
	if box == nil {
		return nil
	}
	return &manifestKey{id: hex.EncodeToString(box.Derive("backup-manifest-id", 8)), key: box.Derive("backup-manifest", 32)}
}

func (k *manifestKey) mac(raw []byte) ([]byte, string, error) {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, "", err
	}
	delete(fields, signatureField)
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, "", err
	}
	h := hmac.New(sha256.New, k.key)
	h.Write(body)
	return body, hex.EncodeToString(h.Sum(nil)), nil
}

func (k *manifestKey) seal(m manifest) ([]byte, error) {
	m.Signature = nil
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	_, mac, err := k.mac(raw)
	if err != nil {
		return nil, err
	}
	m.Signature = &manifestSignature{Key: k.id, MAC: mac}
	return json.MarshalIndent(m, "", "  ")
}

func parseManifest(raw []byte, k *manifestKey) (*manifest, error) {
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, damaged("manifest", err)
	}
	if k == nil || m.Signature == nil || m.Signature.Key != k.id {
		m.unsigned = true
		return &m, nil
	}
	body, mac, err := k.mac(raw)
	if err != nil {
		return nil, damaged("manifest", err)
	}
	if subtle.ConstantTimeCompare([]byte(mac), []byte(m.Signature.MAC)) != 1 {
		return nil, fmt.Errorf("%w: manifest: its signature does not match, the file was changed after the backup", ErrDamaged)
	}
	m = manifest{}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, damaged("manifest", err)
	}
	if m.Digests == nil || m.Digests.Chunk <= 0 || m.Digests.Chunk > maxDigestChunk {
		return nil, fmt.Errorf("%w: manifest: signed without file digests", ErrDamaged)
	}
	for i := range m.Items {
		it := &m.Items[i]
		sums, err := base64.StdEncoding.DecodeString(m.Digests.Files[it.File])
		if err != nil || len(sums) == 0 || len(sums)%sha256.Size != 0 {
			return nil, fmt.Errorf("%w: manifest: no digests of %s", ErrDamaged, it.File)
		}
		it.chunk, it.sums = m.Digests.Chunk, sums
	}
	return &m, nil
}

func (m *manifest) belongs(setID, snap string) error {
	if m.unsigned || m.SetID == setID && m.Snapshot == snap {
		return nil
	}
	return fmt.Errorf("%w: manifest: it was written for snapshot %s of set %s", ErrDamaged, m.Snapshot, m.SetID)
}

func (it *BackupItem) relabel(authentic bool, instances map[string]string) {
	_, rest, _ := strings.Cut(it.Key, ":")
	switch it.Kind {
	case SourcePG:
		id, name, _ := strings.Cut(rest, "/")
		instance := instances[id]
		if authentic {
			instance, _ = strings.CutSuffix(it.Label, "/"+name)
		}
		it.Label = cmp.Or(instance, id) + "/" + name
	case SourceVolume:
		_, it.Label, _ = strings.Cut(rest, "/")
	case SourcePath:
		it.Label = it.Paths[0]
	case SourcePanel:
		it.Label = panelLabel
	}
}

type chunkSums struct {
	h    hash.Hash
	n    int
	sums []byte
}

func (c *chunkSums) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		if c.h == nil {
			c.h = sha256.New()
		}
		n := min(len(p), digestChunk-c.n)
		c.h.Write(p[:n])
		c.n += n
		p = p[n:]
		if c.n == digestChunk {
			c.flush()
		}
	}
	return total, nil
}

func (c *chunkSums) flush() {
	c.sums = c.h.Sum(c.sums)
	c.h.Reset()
	c.n = 0
}

func (c *chunkSums) encoded() string {
	if c.n > 0 {
		c.flush()
	}
	return base64.StdEncoding.EncodeToString(c.sums)
}

type digestReader struct {
	src  io.ReadCloser
	file string
	sums []byte
	buf  []byte
	left []byte
	err  error
}

func (d *digestReader) Read(p []byte) (int, error) {
	if len(d.left) == 0 && d.err == nil {
		d.fill()
	}
	if len(d.left) > 0 {
		n := copy(p, d.left)
		d.left = d.left[n:]
		return n, nil
	}
	return 0, d.err
}

func (d *digestReader) fill() {
	n, err := io.ReadFull(d.src, d.buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		d.err = err
		return
	}
	if n == 0 && len(d.sums) == 0 {
		d.err = io.EOF
		return
	}
	sum := sha256.Sum256(d.buf[:n])
	if n == 0 || len(d.sums) == 0 || subtle.ConstantTimeCompare(sum[:], d.sums[:sha256.Size]) != 1 {
		d.err = fmt.Errorf("%w: %s is not the file the backup wrote", ErrDamaged, d.file)
		return
	}
	d.sums, d.left = d.sums[sha256.Size:], d.buf[:n]
}

func (d *digestReader) Close() error { return d.src.Close() }

func openObject(ctx context.Context, st objStore, setID, snap string, it BackupItem) (io.ReadCloser, error) {
	r, err := st.Open(ctx, snapDir(setID, snap)+it.File)
	if err != nil || it.sums == nil {
		return r, err
	}
	return &digestReader{src: r, file: it.File, sums: it.sums, buf: make([]byte, max(1, min(int64(it.chunk), it.Size)))}, nil
}
