package runtimes

import (
	"bufio"
	"bytes"
	"slices"
	"strings"
)

type Family string

const (
	FamilyApt   Family = "apt"
	FamilyDnf   Family = "dnf"
	FamilyOther Family = "other"
)

type OSInfo struct {
	ID       string
	Like     []string
	Version  string
	Codename string
	Pretty   string
}

func ParseOSRelease(data []byte) OSInfo {
	var o OSInfo
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			o.ID = strings.ToLower(v)
		case "ID_LIKE":
			o.Like = strings.Fields(strings.ToLower(v))
		case "VERSION_ID":
			o.Version = v
		case "VERSION_CODENAME":
			o.Codename = v
		case "PRETTY_NAME":
			o.Pretty = v
		}
	}
	return o
}

func (o OSInfo) is(ids ...string) bool {
	for _, id := range ids {
		if o.ID == id || slices.Contains(o.Like, id) {
			return true
		}
	}
	return false
}

func (o OSInfo) Family() Family {
	switch {
	case o.is("debian", "ubuntu"):
		return FamilyApt
	case o.is("fedora", "rhel", "centos"):
		return FamilyDnf
	}
	return FamilyOther
}

func (o OSInfo) DockerScript() bool {
	return slices.Contains([]string{"debian", "ubuntu", "raspbian", "fedora", "centos", "rhel"}, o.ID)
}
