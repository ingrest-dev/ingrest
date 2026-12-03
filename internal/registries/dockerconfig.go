package registries

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/distribution/reference"
)

type Auth struct {
	Host     string
	Username string
	Password string
}

var dockerHubHosts = map[string]bool{"docker.io": true, "index.docker.io": true, "registry-1.docker.io": true}

func (a Auth) Serves(host string) bool {
	return a.Host == host || dockerHubHosts[a.Host] && dockerHubHosts[host]
}

func ForImages(auths []Auth, images []string) []Auth {
	var out []Auth
	for _, a := range auths {
		for _, img := range images {
			named, err := reference.ParseNormalizedNamed(img)
			if err == nil && a.Serves(reference.Domain(named)) {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

func WriteDockerConfig(dir string, auths []Auth) error {
	out := map[string]map[string]string{}
	for _, a := range auths {
		host := a.Host
		if dockerHubHosts[host] {
			host = "https://index.docker.io/v1/"
		}
		out[host] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(a.Username + ":" + a.Password))}
	}
	buf, err := json.Marshal(map[string]any{"auths": out})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "config.json"), buf, 0o600)
}
