package fail2ban

import (
	"bufio"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var banLine = regexp.MustCompile(`^(\S+)\s+\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \+ \S+ = (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})`)

func treeValue(line string) (key, value string, ok bool) {
	line = strings.TrimLeft(line, "|`- \t")
	return strings.Cut(line, ":")
}

func parseVersion(out string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if f := strings.Fields(line); len(f) > 0 {
		return strings.TrimPrefix(f[len(f)-1], "v")
	}
	return ""
}

func parseJails(out string) []string {
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		key, value, ok := treeValue(sc.Text())
		if !ok || strings.TrimSpace(key) != "Jail list" {
			continue
		}
		return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	}
	return []string{}
}

func parseJail(name, out string) Fail2banJail {
	j := Fail2banJail{Name: name, Bans: []Fail2banBan{}}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		key, value, ok := treeValue(sc.Text())
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		n, _ := strconv.Atoi(value)
		switch strings.TrimSpace(key) {
		case "Currently failed":
			j.Failed = n
		case "Total failed":
			j.TotalFailed = n
		case "Currently banned":
			j.Banned = n
		case "Total banned":
			j.TotalBanned = n
		case "Banned IP list":
			for _, ip := range strings.Fields(value) {
				j.Bans = append(j.Bans, Fail2banBan{IP: ip})
			}
		}
	}
	return j
}

func parseBans(out string) []Fail2banBan {
	bans := []Fail2banBan{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := banLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil {
			continue
		}
		b := Fail2banBan{IP: m[1]}
		if t, err := time.ParseInLocation(time.DateTime, m[2], time.Local); err == nil {
			until := t.UTC()
			b.Until = &until
		}
		bans = append(bans, b)
	}
	return bans
}

func parseDropIn(text string) Fail2banSettings {
	out := DefaultSettings()
	out.Increment = false
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		n, err := strconv.Atoi(value)
		switch strings.TrimSpace(key) {
		case "maxretry":
			if err == nil {
				out.MaxRetry = n
			}
		case "findtime":
			if err == nil {
				out.FindTime = n
			}
		case "bantime":
			if err == nil {
				out.BanTime = n
			}
		case "bantime.increment":
			out.Increment = value == "true"
		}
	}
	return out
}
