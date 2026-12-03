package procs

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/envvars"
)

var shellWords = map[string]bool{
	"cd": true, "export": true, "set": true, "unset": true, "source": true, ".": true, "eval": true, "exec": true,
	"if": true, "for": true, "while": true, "until": true, "case": true, "{": true, "!": true, "ulimit": true, "umask": true, "trap": true,
}

var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

func execable(cmd string) bool {
	if strings.ContainsAny(cmd, "\n;&|()`") {
		return false
	}
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return false
	}
	return !shellWords[fields[0]] && !assignRe.MatchString(fields[0])
}

func shellCommand(sp ProcSpec) string {
	if execable(sp.Command) {
		return "exec " + sp.Command
	}
	return sp.Command
}

func execEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "$", "$$", "%", "%%").Replace(s)
}

func unitEscape(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

func renderUnit(name string, sp ProcSpec, dir string) []byte {
	var b strings.Builder
	desc := sp.Description
	if desc == "" {
		desc = "Ingrest process " + name
	}
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", unitEscape(desc))
	b.WriteString("After=network-online.target\nWants=network-online.target\nStartLimitIntervalSec=0\n\n")
	b.WriteString("[Service]\nType=simple\n")
	{
		user, group, _ := strings.Cut(sp.User, ":")
		if user == "" {
			user = "root"
		}
		fmt.Fprintf(&b, "User=%s\n", user)
		if group != "" {
			fmt.Fprintf(&b, "Group=%s\n", group)
		}
	}
	if sp.Dir != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", unitEscape(sp.Dir))
	} else {
		b.WriteString("WorkingDirectory=~\n")
	}
	fmt.Fprintf(&b, "EnvironmentFile=-%s\n", unitEscape(filepath.Join(dir, name+".env")))
	fmt.Fprintf(&b, "ExecStart=/bin/sh -c \"%s\"\n", execEscape(shellCommand(sp)))
	fmt.Fprintf(&b, "Restart=%s\n", sp.Restart)
	fmt.Fprintf(&b, "RestartSec=%d\n", sp.RestartSec)
	if sp.MemoryMax != "" {
		fmt.Fprintf(&b, "MemoryMax=%s\n", sp.MemoryMax)
	}
	if sp.CPUQuota > 0 {
		fmt.Fprintf(&b, "CPUQuota=%d%%\n", sp.CPUQuota)
	}
	fmt.Fprintf(&b, "SyslogIdentifier=%s\n", name)
	b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	return []byte(b.String())
}

func renderEnv(env []envvars.Entry) []byte {
	var b strings.Builder
	for _, e := range env {
		v := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(e.Value)
		b.WriteString(e.Key + "=\"" + v + "\"\n")
	}
	return []byte(b.String())
}
