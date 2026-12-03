package rclone

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"sync"
)

//go:embed providers.json
var catalogJSON []byte

type Example struct {
	Value string `json:"value"`
	Help  string `json:"help"`
}

type Option struct {
	Name      string    `json:"name"`
	Help      string    `json:"help"`
	Type      string    `json:"type"`
	Default   string    `json:"default"`
	Required  bool      `json:"required"`
	Password  bool      `json:"password"`
	Advanced  bool      `json:"advanced"`
	Hidden    bool      `json:"hidden"`
	Exclusive bool      `json:"exclusive"`
	Provider  string    `json:"provider"`
	Examples  []Example `json:"examples"`
}

type Backend struct {
	Name    string   `json:"name"`
	Options []Option `json:"options"`
}

var catalog = sync.OnceValue(func() map[string]Backend {
	var list []Backend
	if err := json.Unmarshal(catalogJSON, &list); err != nil {
		panic("rclone catalog: " + err.Error())
	}
	out := make(map[string]Backend, len(list))
	for _, b := range list {
		out[b.Name] = b
	}
	return out
})

func BackendOf(name string) (Backend, bool) {
	b, ok := catalog()[name]
	return b, ok
}

func (b Backend) Option(name, provider string) (Option, bool) {
	i := slices.IndexFunc(b.Options, func(o Option) bool {
		return o.Name == name && (o.Provider == "" || provider == "" || providerMatches(o.Provider, provider))
	})
	if i < 0 {
		return Option{}, false
	}
	return b.Options[i], true
}

func providerMatches(filter, provider string) bool {
	neg := strings.HasPrefix(filter, "!")
	list := strings.Split(strings.TrimPrefix(filter, "!"), ",")
	return slices.Contains(list, provider) != neg
}

var obscureKey = []byte{
	0x9c, 0x93, 0x5b, 0x48, 0x73, 0x0a, 0x55, 0x4d,
	0x6b, 0xfd, 0x7c, 0x63, 0xc8, 0x86, 0xa9, 0x2b,
	0xd3, 0x90, 0x19, 0x8e, 0xb8, 0x12, 0x8a, 0xfb,
	0xf4, 0xde, 0x16, 0x2b, 0x8b, 0x95, 0xf6, 0x38,
}

func Obscure(plain string) string {
	block, err := aes.NewCipher(obscureKey)
	if err != nil {
		panic(err)
	}
	out := make([]byte, aes.BlockSize+len(plain))
	iv := out[:aes.BlockSize]
	_, _ = rand.Read(iv)
	cipher.NewCTR(block, iv).XORKeyStream(out[aes.BlockSize:], []byte(plain))
	return base64.RawURLEncoding.EncodeToString(out)
}

type Remote struct {
	Name    string
	Type    string
	Options map[string]string
}

func RemoteName(storageID string) string {
	return "ig" + strings.ReplaceAll(storageID, "-", "")
}

func (r Remote) Env() []string {
	prefix := "RCLONE_CONFIG_" + strings.ToUpper(r.Name) + "_"
	out := []string{prefix + "TYPE=" + r.Type}
	keys := make([]string, 0, len(r.Options))
	for k := range r.Options {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		out = append(out, prefix+strings.ToUpper(k)+"="+r.Options[k])
	}
	return out
}

func (r Remote) Conf() string {
	var b strings.Builder
	b.WriteString("[" + r.Name + "]\ntype = " + r.Type + "\n")
	keys := make([]string, 0, len(r.Options))
	for k := range r.Options {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString(k + " = " + r.Options[k] + "\n")
	}
	return b.String()
}

func BaseEnv(cacheDir, config string) []string {
	if config == "" {
		config = "/dev/null"
	}
	return []string{
		"RCLONE_CONFIG=" + config,
		"RCLONE_CACHE_DIR=" + cacheDir,
		"RCLONE_STATS=0",
		"RCLONE_LOG_LEVEL=NOTICE",
	}
}
