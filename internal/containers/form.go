package containers

import (
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/hostname"
	"github.com/ingrest-dev/ingrest/internal/lazyre"
)

type CtrFormPort struct {
	HostIP        string `json:"host_ip,omitempty" maxLength:"45" doc:"Bind address; empty binds all interfaces"`
	HostPort      int    `json:"host_port,omitempty" minimum:"0" maximum:"65535" doc:"0 keeps the port unpublished"`
	ContainerPort int    `json:"container_port" minimum:"1" maximum:"65535"`
	Protocol      string `json:"protocol,omitempty" enum:"tcp,udp" doc:"Default tcp"`
}

type CtrFormEnv struct {
	Key    string `json:"key" maxLength:"256"`
	Value  string `json:"value" maxLength:"32768" doc:"For a secret an empty value keeps the stored one"`
	Secret bool   `json:"secret,omitempty" doc:"Stored sealed and never returned"`
}

type CtrFormMount struct {
	Source   string `json:"source,omitempty" maxLength:"512" doc:"Volume name or absolute host path; empty creates an anonymous volume"`
	Target   string `json:"target" maxLength:"512"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

type CtrFormSite struct {
	Domain string `json:"domain" maxLength:"253"`
	Port   int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Container port the web server proxies to; 0 takes the first container port"`
}

type ContainerForm struct {
	Runtime string         `json:"runtime" pattern:"^docker(@[a-z_][a-z0-9_-]{0,31})?$" doc:"docker or docker@<user> for rootless Docker"`
	Name    string         `json:"name,omitempty" maxLength:"63" doc:"Default: image repository name"`
	Image   string         `json:"image" minLength:"1" maxLength:"512"`
	Command []string       `json:"command,omitempty" maxItems:"64"`
	Restart string         `json:"restart,omitempty" enum:"no,unless-stopped,always,on-failure" doc:"Default unless-stopped"`
	Ports   []CtrFormPort  `json:"ports,omitempty" maxItems:"50"`
	Env     []CtrFormEnv   `json:"env,omitempty" maxItems:"200"`
	Volumes []CtrFormMount `json:"volumes,omitempty" maxItems:"50"`
	Network string         `json:"network,omitempty" maxLength:"128" doc:"Default bridge network of the runtime"`
	CPUs    float64        `json:"cpus,omitempty" minimum:"0" maximum:"1024"`
	Memory  string         `json:"memory,omitempty" maxLength:"16" example:"512m" doc:"Memory limit with an optional k, m or g suffix"`
	PIDs    int64          `json:"pids,omitempty" minimum:"0" maximum:"1000000"`
	Site    *CtrFormSite   `json:"site,omitempty" doc:"Create a proxy site for the container: it follows the container through Docker labels, so re-creating it keeps the site working. The site starts on plain HTTP; attach a certificate with updateSite (tls.certificate)"`
}

var (
	ctrNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
	envKeyRe  = lazyre.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,255}$`)
	volNameRe = lazyre.New(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)
	memRe     = regexp.MustCompile(`^([0-9]{1,9})([bkmg]?)$`)
	nameBadRe = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)
)

func DefaultName(image string) string {
	repo, _, _ := strings.Cut(strings.TrimSpace(image), "@")
	if named, err := reference.ParseNormalizedNamed(repo); err == nil {
		repo = reference.Path(named)
	}
	repo = path.Base(repo)
	if i := strings.LastIndex(repo, ":"); i > 0 {
		repo = repo[:i]
	}
	repo = strings.Trim(nameBadRe.ReplaceAllString(repo, "-"), "-._")
	if !ctrNameRe.MatchString(repo) {
		return "app"
	}
	return repo
}

func parseMemory(v string) (int64, error) {
	m := memRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(v)))
	if m == nil {
		return 0, fmt.Errorf("use a number with an optional k, m or g suffix, such as 512m")
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	switch m[2] {
	case "k":
		n <<= 10
	case "m":
		n <<= 20
	case "g":
		n <<= 30
	}
	if n < 6<<20 {
		return 0, fmt.Errorf("the minimum is 6m")
	}
	return n, nil
}

func validTarget(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) == p && p != "/" && !strings.ContainsAny(p, ":,\x00")
}

func bindAddrs(ip string) []string {
	if ip == "" {
		return []string{"0.0.0.0", "::"}
	}
	return []string{ip}
}

func (f *ContainerForm) normalize() error {
	f.Image = strings.TrimSpace(f.Image)
	if _, err := NormalizeImage(f.Image); err != nil {
		return err
	}
	f.Name = strings.TrimSpace(f.Name)
	if f.Name == "" {
		f.Name = DefaultName(f.Image)
	}
	if !ctrNameRe.MatchString(f.Name) {
		return invalid("name", "use letters, digits, '.', '_' and '-', starting with a letter or digit")
	}
	if f.Restart == "" {
		f.Restart = "unless-stopped"
	}
	if !slices.ContainsFunc(f.Command, func(s string) bool { return s != "" }) {
		f.Command = nil
	}
	seen := map[string]bool{}
	ports := f.Ports[:0]
	for i, p := range f.Ports {
		field := fmt.Sprintf("ports[%d]", i)
		if p.ContainerPort == 0 {
			continue
		}
		if p.Protocol == "" {
			p.Protocol = "tcp"
		}
		p.HostIP = strings.TrimSpace(p.HostIP)
		if p.HostIP != "" {
			ip, err := netip.ParseAddr(p.HostIP)
			if err != nil {
				return invalid(field+".host_ip", "%q is not an IP address", p.HostIP)
			}
			p.HostIP = ip.String()
		}
		if p.HostPort == 0 && p.HostIP != "" {
			return invalid(field+".host_port", "a bind address needs a host port")
		}
		if p.HostPort > 0 {
			for _, ip := range bindAddrs(p.HostIP) {
				key := fmt.Sprintf("%s/%d/%s", ip, p.HostPort, p.Protocol)
				if seen[key] {
					return invalid(field+".host_port", "host port %d/%s is used twice", p.HostPort, p.Protocol)
				}
				seen[key] = true
			}
		}
		ports = append(ports, p)
	}
	f.Ports = ports
	keys := map[string]bool{}
	env := f.Env[:0]
	for i, e := range f.Env {
		e.Key = strings.TrimSpace(e.Key)
		if e.Key == "" {
			if e.Value != "" {
				return invalid(fmt.Sprintf("env[%d].key", i), "enter a variable name")
			}
			continue
		}
		if !envKeyRe().MatchString(e.Key) {
			return invalid(fmt.Sprintf("env[%d].key", i), "%q is not a valid variable name", e.Key)
		}
		if keys[e.Key] {
			return invalid(fmt.Sprintf("env[%d].key", i), "%s is set twice", e.Key)
		}
		keys[e.Key] = true
		env = append(env, e)
	}
	f.Env = env
	targets := map[string]bool{}
	vols := f.Volumes[:0]
	for i, v := range f.Volumes {
		field := fmt.Sprintf("volumes[%d]", i)
		v.Source, v.Target = strings.TrimSpace(v.Source), strings.TrimSpace(v.Target)
		if v.Target == "" {
			if v.Source != "" {
				return invalid(field+".target", "enter the path inside the container")
			}
			continue
		}
		if !validTarget(v.Target) {
			return invalid(field+".target", "%q must be an absolute path", v.Target)
		}
		if targets[v.Target] {
			return invalid(field+".target", "%s is mounted twice", v.Target)
		}
		targets[v.Target] = true
		switch {
		case v.Source == "":
		case strings.HasPrefix(v.Source, "/"):
			if !validTarget(v.Source) {
				return invalid(field+".source", "%q is not a clean absolute path", v.Source)
			}
		case !volNameRe().MatchString(v.Source):
			return invalid(field+".source", "%q is neither a volume name nor an absolute path", v.Source)
		}
		vols = append(vols, v)
	}
	f.Volumes = vols
	f.Network = strings.TrimSpace(f.Network)
	if f.Network != "" && !volNameRe().MatchString(f.Network) {
		return invalid("network", "%q is not a network name", f.Network)
	}
	if f.Network == "host" && len(f.Ports) > 0 {
		return invalid("ports", "ports are not published in the host network")
	}
	f.Memory = strings.ToLower(strings.TrimSpace(f.Memory))
	if f.Memory != "" {
		if _, err := parseMemory(f.Memory); err != nil {
			return invalid("memory", "%v", err)
		}
	}
	if f.Site != nil {
		f.Site.Domain = hostname.Normalize(f.Site.Domain)
		if f.Site.Domain == "" {
			f.Site = nil
		} else {
			if !hostname.Valid(f.Site.Domain) || hostname.Wildcard(f.Site.Domain) {
				return invalid("site.domain", "%q is not a valid domain", f.Site.Domain)
			}
			if f.Site.Port == 0 && len(f.Ports) > 0 {
				f.Site.Port = f.Ports[0].ContainerPort
			}
			if f.Site.Port == 0 {
				return invalid("site.port", "enter the container port the web server should proxy to")
			}
			if f.Network == "host" {
				return invalid("site", "a container in the host network cannot join an upstream through labels")
			}
		}
	}
	return nil
}

func SiteName(container string) string {
	n := strings.Trim(nameBadRe.ReplaceAllString(strings.ToLower(container), "-"), "-")
	n = strings.NewReplacer(".", "-", "_", "-").Replace(n)
	if len(n) > 40 {
		n = strings.TrimRight(n[:40], "-")
	}
	if n == "" {
		return "app"
	}
	return n
}

const siteUpstream = "app"

func siteLabel(site string) string {
	return "ingrest.http.upstreams." + site + "_" + siteUpstream + ".port"
}

func (f ContainerForm) Compose(siteLabels bool) string {
	svc := yaml.Node{Kind: yaml.MappingNode}
	add := func(key string, v any) {
		var n yaml.Node
		_ = n.Encode(v)
		svc.Content = append(svc.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &n)
	}
	add("image", f.Image)
	add("container_name", f.Name)
	add("restart", f.Restart)
	if len(f.Command) > 0 {
		cmd := slices.Clone(f.Command)
		for i := range cmd {
			cmd[i] = composeEscape(cmd[i])
		}
		add("command", cmd)
	}
	if len(f.Ports) > 0 {
		var ports []string
		for _, p := range f.Ports {
			if p.HostPort == 0 {
				continue
			}
			s := fmt.Sprintf("%d:%d", p.HostPort, p.ContainerPort)
			if p.HostIP != "" {
				host := p.HostIP
				if strings.Contains(host, ":") {
					host = "[" + host + "]"
				}
				s = host + ":" + s
			}
			if p.Protocol == "udp" {
				s += "/udp"
			}
			ports = append(ports, s)
		}
		if len(ports) > 0 {
			add("ports", ports)
		}
		var expose []string
		for _, p := range f.Ports {
			if p.HostPort > 0 {
				continue
			}
			s := strconv.Itoa(p.ContainerPort)
			if p.Protocol == "udp" {
				s += "/udp"
			}
			expose = append(expose, s)
		}
		if len(expose) > 0 {
			add("expose", expose)
		}
	}
	if len(f.Env) > 0 {
		env := yaml.Node{Kind: yaml.MappingNode}
		for _, e := range f.Env {
			v := composeEscape(e.Value)
			if e.Secret {
				v = "${" + e.Key + "}"
			}
			env.Content = append(env.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: e.Key}, &yaml.Node{Kind: yaml.ScalarNode, Value: v, Style: quoteStyle(v)})
		}
		svc.Content = append(svc.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "environment"}, &env)
	}
	var named []string
	if len(f.Volumes) > 0 {
		var vols []string
		for _, v := range f.Volumes {
			s := v.Target
			if v.Source != "" {
				s = v.Source + ":" + v.Target
				if !strings.HasPrefix(v.Source, "/") {
					named = append(named, v.Source)
				}
			}
			if v.ReadOnly {
				s += ":ro"
			}
			vols = append(vols, s)
		}
		add("volumes", vols)
	}
	if f.Network == "host" {
		add("network_mode", "host")
	} else if f.Network != "" {
		add("networks", []string{f.Network})
	}
	limits := map[string]any{}
	if f.CPUs > 0 {
		limits["cpus"] = strconv.FormatFloat(f.CPUs, 'f', -1, 64)
	}
	if f.Memory != "" {
		limits["memory"] = f.Memory
	}
	if f.PIDs > 0 {
		limits["pids"] = f.PIDs
	}
	if len(limits) > 0 {
		add("deploy", map[string]any{"resources": map[string]any{"limits": limits}})
	}
	if f.Site != nil && siteLabels {
		add("labels", map[string]string{siteLabel(SiteName(f.Name)): strconv.Itoa(f.Site.Port)})
	}
	root := yaml.Node{Kind: yaml.MappingNode}
	section := func(key string, v any) {
		var n yaml.Node
		_ = n.Encode(v)
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &n)
	}
	services := yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: f.Name}, &svc}}
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "services"}, &services)
	if len(named) > 0 {
		vols := map[string]any{}
		for _, n := range named {
			vols[n] = map[string]bool{"external": true}
		}
		section("volumes", vols)
	}
	if f.Network != "" && f.Network != "host" {
		section("networks", map[string]any{f.Network: map[string]bool{"external": true}})
	}
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	_ = enc.Encode(&root)
	_ = enc.Close()
	return buf.String()
}

func composeEscape(v string) string { return strings.ReplaceAll(v, "$", "$$") }

func quoteStyle(v string) yaml.Style {
	var probe any
	if err := yaml.Unmarshal([]byte(v), &probe); err != nil || probe == nil {
		return yaml.DoubleQuotedStyle
	}
	if _, ok := probe.(string); ok && probe == v {
		return 0
	}
	return yaml.DoubleQuotedStyle
}
