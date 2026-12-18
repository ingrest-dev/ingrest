package backups

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
)

const (
	keysTextMax   = 256 << 10
	accessTextMax = 1 << 20
	keyBlocksMax  = 32
)

var (
	keysHead   = regexp.MustCompile(`^set: (.+) · storage: (.+) \(([a-z0-9-]+)\)$`)
	accessHead = regexp.MustCompile(`^storage (.+) \(([a-z0-9-]+)\)(?:: restic repositories are (.+)/<set id>)?$`)
	shellVar   = regexp.MustCompile(`^(?:export\s+)?([A-Z_][A-Z0-9_]*)=(.*)$`)
	remoteName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
)

type keyBlock struct {
	Block    int
	Set      string
	Storage  string
	Kind     string
	Repo     string
	Password string
}

type accessBlock struct {
	Block        int
	Name         string
	Kind         string
	Where        string
	RestUser     string
	RestPassword string
	Remotes      []string
}

type accessText struct {
	Blocks   []accessBlock
	Remotes  map[string]rclone.Remote
	Problems map[string]string
}

func shellValue(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return "", nil
	case raw[0] == '\'':
		if v, ok := singleQuoted(raw); ok {
			return v, nil
		}
		if len(raw) >= 2 && raw[len(raw)-1] == '\'' {
			return raw[1 : len(raw)-1], nil
		}
		return "", errors.New("unterminated quote")
	case raw[0] == '"':
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			switch {
			case c == '\\' && i+1 < len(raw) && strings.ContainsRune(`"\$`+"`", rune(raw[i+1])):
				i++
				b.WriteByte(raw[i])
			case c == '"':
				if strings.TrimSpace(raw[i+1:]) != "" {
					return "", errors.New("text after the closing quote")
				}
				return b.String(), nil
			default:
				b.WriteByte(c)
			}
		}
		return "", errors.New("unterminated quote")
	}
	if strings.ContainsAny(raw, " \t'\"\\$`") {
		return "", errors.New("unquoted value with spaces or quotes")
	}
	return raw, nil
}

func singleQuoted(raw string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(raw); {
		switch {
		case raw[i] == '\'':
			end := strings.IndexByte(raw[i+1:], '\'')
			if end < 0 {
				return "", false
			}
			b.WriteString(raw[i+1 : i+1+end])
			i += end + 2
		case strings.HasPrefix(raw[i:], `\'`):
			b.WriteByte('\'')
			i += 2
		default:
			return "", false
		}
	}
	return b.String(), true
}

func textLines(text string) []string {
	return strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

func parseKeys(text string) ([]keyBlock, error) {
	if len(text) > keysTextMax {
		return nil, fmt.Errorf("the keys are longer than %d KiB", keysTextMax>>10)
	}
	var out []keyBlock
	var cur *keyBlock
	skip, n := false, 0
	flush := func() error {
		defer func() { cur = nil }()
		if cur == nil || cur.Repo == "" && cur.Password == "" {
			return nil
		}
		if cur.Repo == "" || cur.Password == "" {
			return fmt.Errorf("keys block %d: RESTIC_REPOSITORY or RESTIC_PASSWORD is missing", cur.Block)
		}
		if !slices.ContainsFunc(out, func(k keyBlock) bool { return k.Repo == cur.Repo }) {
			out = append(out, *cur)
		}
		if len(out) > keyBlocksMax {
			return fmt.Errorf("the keys hold more than %d repositories", keyBlocksMax)
		}
		return nil
	}
	for _, line := range textLines(text) {
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			if err := flush(); err != nil {
				return nil, err
			}
			skip = false
		case strings.HasPrefix(t, "#"):
			note := strings.TrimSpace(strings.TrimPrefix(t, "#"))
			if m := keysHead.FindStringSubmatch(note); m != nil {
				if err := flush(); err != nil {
					return nil, err
				}
				n++
				cur, skip = &keyBlock{Block: n, Set: m[1], Storage: m[2], Kind: m[3]}, false
				continue
			}
			if cur != nil && strings.HasPrefix(note, "The bucket is in the host name") {
				continue
			}
			if err := flush(); err != nil {
				return nil, err
			}
			skip = true
		default:
			m := shellVar.FindStringSubmatch(t)
			if m == nil || skip || m[1] != "RESTIC_REPOSITORY" && m[1] != "RESTIC_PASSWORD" {
				continue
			}
			if cur == nil {
				n++
				cur = &keyBlock{Block: n}
			}
			v, err := shellValue(m[2])
			if err != nil {
				return nil, fmt.Errorf("keys block %d: the value of %s cannot be read: %w", cur.Block, m[1], err)
			}
			if m[1] == "RESTIC_REPOSITORY" {
				cur.Repo = v
			} else {
				cur.Password = v
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("no restic repository was found in the keys")
	}
	for i := range out {
		kind := repoKind(out[i].Repo)
		if out[i].Kind != "" && out[i].Kind != kind {
			return nil, fmt.Errorf("keys block %d: the repository does not match the kind of its storage", out[i].Block)
		}
		if kind == KindREST && !strings.HasPrefix(out[i].Repo, "rest:https://") && !strings.HasPrefix(out[i].Repo, "rest:http://") {
			return nil, fmt.Errorf("keys block %d: a REST repository needs an http or https address", out[i].Block)
		}
		out[i].Kind = kind
	}
	return out, nil
}

func repoKind(repo string) string {
	for _, k := range []string{KindS3, KindSFTP, KindREST, KindRclone} {
		if strings.HasPrefix(repo, k+":") {
			return k
		}
	}
	return KindLocal
}

var builtinRemoteOptions = map[string][]string{
	"s3":   {"provider", "endpoint", "access_key_id", "secret_access_key", "no_check_bucket", "region", "force_path_style", "version_at"},
	"sftp": {"host", "port", "user", "key_pem"},
}

func restoreBackends() map[string]bool {
	out := map[string]bool{"s3": true, "sftp": true}
	for _, p := range providers {
		if p.backend != "" {
			out[p.backend] = true
		}
	}
	return out
}

func checkRemote(r rclone.Remote) error {
	if r.Type == "" {
		return errors.New("it has no type")
	}
	if !restoreBackends()[r.Type] {
		return errors.New("its type is not one the panel writes")
	}
	builtin, isBuiltin := builtinRemoteOptions[r.Type]
	b, ok := rclone.BackendOf(r.Type)
	if !ok && !isBuiltin {
		return errors.New("its type is unknown")
	}
	for k := range r.Options {
		if hostOption(k) {
			return fmt.Errorf("option %s runs a command or uses files or credentials of this server", k)
		}
		if isBuiltin {
			if !slices.Contains(builtin, k) {
				return fmt.Errorf("an option is unknown for %s", r.Type)
			}
			continue
		}
		if _, ok := b.Option(k, r.Options["provider"]); !ok {
			return fmt.Errorf("an option is unknown for %s", r.Type)
		}
	}
	return nil
}

func hostOption(k string) bool {
	switch k {
	case "ssh", "env_auth", "use_msi", "use_az", "use_kerberos", "unix_socket":
		return true
	}
	return strings.HasPrefix(k, "msi_") || strings.HasSuffix(k, "_command") || strings.HasSuffix(k, "_file") ||
		strings.HasSuffix(k, "_path") || strings.HasSuffix(k, "_ccache")
}

func parseAccess(text string) (*accessText, error) {
	if len(text) > accessTextMax {
		return nil, fmt.Errorf("the storage access is longer than %d KiB", accessTextMax>>10)
	}
	out := &accessText{Remotes: map[string]rclone.Remote{}, Problems: map[string]string{}}
	var cur *accessBlock
	var sec *rclone.Remote
	n := 0
	endSection := func() {
		if sec == nil {
			return
		}
		if sec.Type != "crypt" {
			if err := checkRemote(*sec); err != nil {
				out.Problems[sec.Name] = fmt.Sprintf("access block %d: remote %s: %v", n, sec.Name, err)
			} else {
				out.Remotes[sec.Name] = *sec
			}
			if cur != nil {
				cur.Remotes = append(cur.Remotes, sec.Name)
			}
		}
		sec = nil
	}
	flush := func() {
		endSection()
		if cur != nil {
			out.Blocks = append(out.Blocks, *cur)
			cur = nil
		}
	}
	for _, line := range textLines(text) {
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			endSection()
		case strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";"):
			note := strings.TrimSpace(t[1:])
			if m := accessHead.FindStringSubmatch(note); m != nil {
				flush()
				n++
				cur = &accessBlock{Block: n, Name: m[1], Kind: m[2], Where: m[3]}
				continue
			}
			if cur == nil {
				continue
			}
			if m := shellVar.FindStringSubmatch(note); m != nil && (m[1] == "RESTIC_REST_USERNAME" || m[1] == "RESTIC_REST_PASSWORD") {
				v, err := shellValue(m[2])
				if err != nil {
					return nil, fmt.Errorf("access block %d: the value of %s cannot be read: %w", cur.Block, m[1], err)
				}
				if m[1] == "RESTIC_REST_USERNAME" {
					cur.RestUser = v
				} else {
					cur.RestPassword = v
				}
			}
		case strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"):
			endSection()
			name := strings.TrimSpace(t[1 : len(t)-1])
			if !remoteName.MatchString(name) {
				return nil, fmt.Errorf("access block %d: a remote name has characters other than letters, digits and _", n)
			}
			if _, dup := out.Remotes[name]; dup {
				return nil, fmt.Errorf("access block %d: remote %s is listed twice", n, name)
			}
			sec = &rclone.Remote{Name: name, Options: map[string]string{}}
		case sec != nil:
			k, v, ok := strings.Cut(t, "=")
			if !ok {
				return nil, fmt.Errorf("access block %d: remote %s has a line without =", n, sec.Name)
			}
			k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
			if k == "type" {
				sec.Type = v
			} else {
				sec.Options[k] = v
			}
		}
	}
	flush()
	if len(out.Blocks) == 0 && len(out.Remotes) == 0 && len(out.Problems) == 0 {
		return nil, errors.New("no storage was found in the storage access")
	}
	return out, nil
}

func repoSetID(repo string) (string, error) {
	id := path.Base(strings.TrimRight(repo, "/"))
	if _, err := uuid.Parse(id); err != nil || len(id) != 36 {
		return "", errors.New("the repository path does not end with a set id")
	}
	return id, nil
}
