package backups

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestShellValue(t *testing.T) {
	for raw, want := range map[string]string{
		`'plain'`:          "plain",
		`'it'\''s'`:        "it's",
		`'it's'`:           "it's",
		`'a b'  `:          "a b",
		`"dq \"x\" \$y"`:   `dq "x" $y`,
		`bare`:             "bare",
		``:                 "",
		`'s3:https://h/b'`: "s3:https://h/b",
	} {
		if got, err := shellValue(raw); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{`'open`, `"open`, `a b`, `"x" y`, `$(id)`} {
		if got, err := shellValue(raw); err == nil {
			t.Errorf("%s read as %q", raw, got)
		}
	}
}

func TestParseExportedKeysAndAccess(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	var ids []string
	for _, in := range []BackupStorageInput{
		{Name: "disk", Kind: KindLocal, Path: t.TempDir()},
		{Name: "bucket (one) x", Kind: KindS3, Endpoint: "https://s3.example.com", Bucket: "bucket/prefix", AccessKey: ptr("AKIAEXAMPLE"), SecretKey: ptr("se'cret")},
		{Name: "box", Kind: KindSFTP, Host: "sftp.example.com", Port: 2222, User: "u", Path: "/srv/repos"},
		{Name: "rest", Kind: KindREST, Endpoint: "https://rest.example.com", Path: "repos", User: "ru", Password: ptr("it's")},
		{
			Name: "cloud", Kind: KindRclone, Provider: "nextcloud", Path: "/backups/", Encrypt: ptr(true),
			Options: map[string]string{"url": "https://cloud.example.com/remote.php/dav/files/me/", "user": "me"}, SecretOptions: map[string]string{"pass": "p'w"},
		},
	} {
		st, err := s.CreateStorage(ctx, in)
		if err != nil {
			t.Fatalf("%s: %v", in.Name, err)
		}
		ids = append(ids, st.ID)
	}
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: ids, Keep: BackupKeep{Daily: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := s.setRow(ctx, set.ID)
	pw, _ := s.setPassword(row)

	keys, _, err := s.KeysFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := parseKeys(string(keys))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range blocks {
		if b.Password != pw || b.Set != "files" {
			t.Fatalf("block %+v", b)
		}
		if id, err := repoSetID(b.Repo); err != nil || id != set.ID {
			t.Fatalf("set id of %s: %s %v", b.Repo, id, err)
		}
		got = append(got, b.Storage+"/"+b.Kind+"/"+repoKind(b.Repo))
	}
	slices.Sort(got)
	want := []string{"box/sftp/sftp", "bucket (one) x/s3/s3", "cloud/rclone/rclone", "disk/local/local", "rest/rest/rest"}
	if !slices.Equal(got, want) {
		t.Fatalf("blocks %v, want %v", got, want)
	}

	access, _, err := s.StorageAccessFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := parseAccess(string(access))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Problems) != 0 || len(a.Blocks) != 5 || len(a.Remotes) != 3 {
		t.Fatalf("access %+v", a)
	}
	for _, b := range a.Blocks {
		switch b.Kind {
		case KindREST:
			if b.RestUser != "ru" || b.RestPassword != "it's" || !strings.HasPrefix(b.Where, "rest:https://rest.example.com") {
				t.Fatalf("rest block %+v", b)
			}
		case KindS3, KindSFTP, KindRclone:
			if len(b.Remotes) != 1 || !strings.HasPrefix(b.Where, b.Remotes[0]+":") {
				t.Fatalf("%s block %+v", b.Kind, b)
			}
			r := a.Remotes[b.Remotes[0]]
			if b.Kind == KindS3 && (r.Type != "s3" || r.Options["secret_access_key"] != "se'cret") {
				t.Fatalf("s3 remote %+v", r)
			}
			if b.Kind == KindSFTP && (r.Type != "sftp" || r.Options["port"] != "2222" || !strings.Contains(r.Options["key_pem"], "PRIVATE KEY")) {
				t.Fatalf("sftp remote %+v", r)
			}
		}
	}
}

func TestParseKeysOldFormat(t *testing.T) {
	text := `# Ingrest backup keys, exported 2026-11-01T03:00:00Z
# Each block opens one restic repository: export the variables and run ` + "`restic snapshots`" + `.

# set: panel · storage: s3 (s3)
# The bucket is in the host name: run restic with -o s3.bucket-lookup=dns (ingrest restore --s3-bucket-lookup dns)
RESTIC_REPOSITORY='s3:https://s3.example.com/b/01a28870-54b0-7620-9893-3a58b295b4a0'
RESTIC_PASSWORD='pa'ss'

# set: broken · its settings could not be read, so its repositories are missing here: bad

# Archive sets on storage cloud are encrypted with rclone crypt.
# Add the storage remote from the storage access export to rclone.conf, then this section:
[igabc]
type = crypt
password = xyz

# PostgreSQL PITR (WAL-G): main · base path: pitr/main
WALG_LIBSODIUM_KEY='k'

# Safety snapshots of volumes taken before risky changes (local)
RESTIC_REPOSITORY='/opt/ingrest/data/backups/safety'
RESTIC_PASSWORD='safety'
export RESTIC_REPOSITORY=/srv/repos/01a28870-54b0-7620-9893-3a58b295b4a1
export RESTIC_PASSWORD="hand made"
`
	blocks, err := parseKeys(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || blocks[0].Password != "pa'ss" || blocks[0].Storage != "s3" || blocks[0].Kind != KindS3 {
		t.Fatalf("blocks %+v", blocks)
	}
	blocks, err = parseKeys("RESTIC_REPOSITORY=/srv/repos/01a28870-54b0-7620-9893-3a58b295b4a1\nexport RESTIC_PASSWORD=\"hand made\"\n")
	if err != nil || len(blocks) != 1 || blocks[0].Kind != KindLocal || blocks[0].Password != "hand made" {
		t.Fatalf("hand-made block %+v %v", blocks, err)
	}
}

func TestParseKeysRefuses(t *testing.T) {
	secret := "s3cr3t-value"
	var many strings.Builder
	for i := range keyBlocksMax + 1 {
		fmt.Fprintf(&many, "# set: s · storage: l%d (local)\nRESTIC_REPOSITORY='/r/%d'\nRESTIC_PASSWORD='p'\n\n", i, i)
	}
	for name, text := range map[string]string{
		"unterminated":  "# set: a · storage: b (local)\nRESTIC_REPOSITORY='/r'\nRESTIC_PASSWORD='" + secret + "\n",
		"no password":   "# set: a · storage: b (local)\nRESTIC_REPOSITORY='/r'\n",
		"nothing":       "# just a note\n",
		"too many":      many.String(),
		"too long":      strings.Repeat("#", keysTextMax+1),
		"kind mismatch": "# set: a · storage: b (rest)\nRESTIC_REPOSITORY='rclone::sftp,ssh=id:x/0192d5c4-7a50-7000-8000-000000000001'\nRESTIC_PASSWORD='p'\n",
		"rest socket":   "# set: a · storage: b (rest)\nRESTIC_REPOSITORY='rest:http+unix:///run/x.sock:/0192d5c4-7a50-7000-8000-000000000001'\nRESTIC_PASSWORD='p'\n",
		"local scheme":  "# set: a · storage: b (local)\nRESTIC_REPOSITORY='sftp:h:/r'\nRESTIC_PASSWORD='p'\n",
	} {
		_, err := parseKeys(text)
		if err == nil {
			t.Fatalf("%s: parsed", name)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: the error repeats the text: %v", name, err)
		}
	}
}

func TestParseAccessRefuses(t *testing.T) {
	head := "# storage box (sftp): restic repositories are igbox:/srv/repos/<set id>\n"
	for name, c := range map[string]struct {
		text, problem string
		fails         bool
	}{
		"ssh command":  {head + "[igbox]\ntype = sftp\nhost = h\nssh = sh -c id\n", "runs a command", false},
		"token cmd":    {"# storage dav (rclone): restic repositories are igdav:r/<set id>\n[igdav]\ntype = webdav\nurl = https://d\nbearer_token_command = id\n", "runs a command", false},
		"env auth":     {"# storage dav (rclone): restic repositories are igdav:r/<set id>\n[igdav]\ntype = google cloud storage\nenv_auth = true\n", "credentials of this server", false},
		"account file": {"# storage dav (rclone): restic repositories are igdav:r/<set id>\n[igdav]\ntype = drive\nservice_account_file = /root/sa.json\n", "credentials of this server", false},
		"unix socket":  {"# storage dav (rclone): restic repositories are igdav:r/<set id>\n[igdav]\ntype = webdav\nurl = https://d\nunix_socket = /run/ingrest/ingrest.sock\n", "credentials of this server", false},
		"local type":   {head + "[igbox]\ntype = local\n", "not one the panel writes", false},
		"unknown opt":  {head + "[igbox]\ntype = sftp\nhost = h\nfoo = bar\n", "unknown", false},
		"no type":      {head + "[igbox]\nhost = h\n", "no type", false},
		"bad name":     {head + "[ig box]\ntype = sftp\n", "", true},
		"twice":        {head + "[igbox]\ntype = sftp\n[igbox]\ntype = sftp\n", "", true},
		"no separator": {head + "[igbox]\ntype = sftp\nhost\n", "", true},
		"empty":        {"# nothing here\n", "", true},
	} {
		a, err := parseAccess(c.text)
		if c.fails {
			if err == nil {
				t.Fatalf("%s: parsed", name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p := a.Problems["igbox"] + a.Problems["igdav"]
		if !strings.Contains(p, c.problem) || len(a.Remotes) != 0 {
			t.Fatalf("%s: problems %v remotes %v", name, a.Problems, a.Remotes)
		}
	}
}

func TestRestCredentialsStayWithTheirServer(t *testing.T) {
	const set = "0192d5c4-7a50-7000-8000-000000000001"
	for _, c := range []struct {
		where, repo string
		same        bool
	}{
		{"rest:https://a.example/r", "rest:https://a.example/r/" + set, true},
		{"rest:https://a.example/", "rest:https://a.example//" + set, true},
		{"rest:https://a.example/r", "rest:https://b.example/r/" + set, false},
		{"rest:https://a.example/r", "rest:https://a.example/other/" + set, false},
		{"rest:", "rest:https://a.example/" + set, false},
	} {
		if got := sameRest(c.where+"/"+set, c.repo); got != c.same {
			t.Fatalf("%s vs %s: %v", c.where, c.repo, got)
		}
	}
}
