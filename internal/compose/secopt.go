package compose

import "strings"

func WeakSecurityOpt(o string) bool {
	key, val, _ := strings.Cut(strings.Replace(o, ":", "=", 1), "=")
	switch key {
	case "seccomp":
		return val != "builtin"
	case "apparmor":
		return val != "docker-default"
	case "label":
		return val == "disable" || strings.HasPrefix(val, "type:")
	}
	return strings.Contains(o, "unconfined")
}
