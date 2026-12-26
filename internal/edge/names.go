package edge

import (
	"bytes"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

const (
	defaultBucketName = 46

	serverNamesSize = "server_names_hash_bucket_size"
	sniNamesSize    = "map_hash_bucket_size"
	largeBucket     = " 512;"
)

var serverNames = regexp.MustCompile(`\bserver_name\s+([^;]+);`)

func (m *Manager) fitNames(files map[string][]byte) {
	conf := files[ConfFile]
	long, sized := longServerName(conf), false
	for name, data := range files {
		if strings.HasPrefix(name, "http.d/") {
			long = long || longServerName(data)
			sized = sized || m.siteMaySet(data, serverNamesSize)
		}
	}
	if long && !sized {
		conf = m.fitBlock(conf, "http", serverNamesSize)
	}
	if longSNIName(files["sni.map"]) {
		conf = m.fitBlock(conf, "stream", sniNamesSize)
	}
	files[ConfFile] = conf
}

func (m *Manager) fitBlock(conf []byte, block, directive string) []byte {
	f, err := nginxconf.Parse(conf)
	if err != nil {
		return conf
	}
	n := nginxconf.Find(f.Nodes, block)
	if n == nil || !n.HasBlock || m.maySet(n.Block, directive) {
		return conf
	}
	return slices.Insert(slices.Clone(conf), n.Open+1, []byte(" "+directive+largeBucket)...)
}

func (m *Manager) siteMaySet(data []byte, directive string) bool {
	if !bytes.Contains(data, []byte(directive)) && !bytes.Contains(data, []byte("include")) {
		return false
	}
	f, err := nginxconf.Parse(data)
	return err == nil && m.maySet(f.Nodes, directive)
}

func (m *Manager) maySet(nodes []*nginxconf.Node, directive string) bool {
	return slices.ContainsFunc(nodes, func(n *nginxconf.Node) bool {
		return n.Name == directive || n.Name == "include" && !m.ownInclude(n.Values())
	})
}

func (m *Manager) ownInclude(args []string) bool {
	return len(args) == 1 && (args[0] == m.paths.MimeTypes() || strings.HasPrefix(args[0], m.paths.VersionDir()+string(filepath.Separator)))
}

func withoutFit(conf string) string {
	for _, d := range []string{serverNamesSize, sniNamesSize} {
		conf = strings.ReplaceAll(conf, "{ "+d+largeBucket, "{")
	}
	return conf
}

func longName(name []byte) bool {
	return len(name) > defaultBucketName && !bytes.Contains(name, []byte("~"))
}

func longServerName(conf []byte) bool {
	return slices.ContainsFunc(serverNames.FindAllSubmatch(conf, -1), func(m [][]byte) bool {
		return slices.ContainsFunc(bytes.Fields(m[1]), longName)
	})
}

func longSNIName(table []byte) bool {
	for line := range bytes.Lines(table) {
		if f := bytes.Fields(line); len(f) > 0 && longName(f[0]) {
			return true
		}
	}
	return false
}
