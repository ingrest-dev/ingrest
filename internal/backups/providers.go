package backups

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/randutil"
)

const (
	GroupObject = "object"
	GroupServer = "server"
	GroupDrive  = "drive"
	GroupLocal  = "local"
)

type BackupStorageFieldExample struct {
	Value string `json:"value"`
	Help  string `json:"help,omitempty"`
}

type BackupStorageField struct {
	Name      string                      `json:"name"`
	Help      string                      `json:"help"`
	Type      string                      `json:"type" enum:"string,int,bool,json"`
	Default   string                      `json:"default,omitempty"`
	Required  bool                        `json:"required"`
	Secret    bool                        `json:"secret" doc:"Sent in secret_options, never shown back"`
	Location  bool                        `json:"location" doc:"Changing it clears the stored secret options"`
	Advanced  bool                        `json:"advanced"`
	Exclusive bool                        `json:"exclusive" doc:"Only the listed examples are accepted"`
	Examples  []BackupStorageFieldExample `json:"examples,omitempty"`
}

type BackupStorageProvider struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Group       string                `json:"group" enum:"object,server,drive,local"`
	Kind        string                `json:"kind" enum:"local,s3,sftp,rest,rclone"`
	Backend     string                `json:"backend,omitempty" doc:"rclone backend type"`
	Docs        string                `json:"docs,omitempty"`
	Preset      map[string]string     `json:"preset,omitempty" doc:"Native kinds: field values filled in when the provider is picked"`
	Placeholder map[string]string     `json:"placeholder,omitempty" doc:"Example values for the fields"`
	PathHint    string                `json:"path_hint,omitempty" doc:"rclone: what the path names, e.g. bucket/prefix"`
	Fields      []BackupStorageField  `json:"fields,omitempty"`
	Features    BackupStorageFeatures `json:"features"`
	Encrypt     bool                  `json:"encrypt" doc:"rclone: archive sets are encrypted with rclone crypt by default"`
	Connect     string                `json:"connect,omitempty" enum:"oauth,login" doc:"rclone: the storage is connected to its account with startBackupStorageConnect before it is saved"`
	RedirectURI string                `json:"redirect_uri,omitempty" doc:"oauth: redirect URI to register in the owner's app; rclone means the public client of rclone, no app needed"`
	Serial      bool                  `json:"serial" doc:"The sign-in token changes on every use: one operation at a time, no PITR, connect again after a panel restore"`
}

type field struct {
	name     string
	secret   bool
	location bool
	advanced bool
	required bool
	json     bool
}

type provider struct {
	id, name, group, kind, backend, docs, pathHint string
	preset, placeholder, fixed                     map[string]string
	fields                                         []field
	connect, redirect                              string
	encrypt, noPitr, serial, noProtect             bool
}

const (
	ConnectOAuth = "oauth"
	ConnectLogin = "login"

	redirectLoopback  = "http://127.0.0.1:53682/"
	redirectLocalhost = "http://localhost:53682/"
	redirectOOB       = "urn:ietf:wg:oauth:2.0:oob"
	redirectRclone    = "rclone"
)

func oauthApp() []field {
	return []field{required(loc("client_id")), required(secret("client_secret"))}
}

func loc(name string) field        { return field{name: name, location: true} }
func secret(name string) field     { return field{name: name, secret: true} }
func advanced(name string) field   { return field{name: name, advanced: true} }
func required(f field) field       { f.required = true; return f }
func jsonSecret(name string) field { return field{name: name, secret: true, json: true} }

var providers = []provider{
	{
		id: "s3-aws", name: "Amazon S3", group: GroupObject, kind: KindS3, docs: "https://docs.aws.amazon.com/AmazonS3/latest/userguide/",
		preset: map[string]string{"endpoint": "https://s3.eu-central-1.amazonaws.com", "region": "eu-central-1"},
	},
	{
		id: "s3-r2", name: "Cloudflare R2", group: GroupObject, kind: KindS3, docs: "https://developers.cloudflare.com/r2/",
		preset: map[string]string{"region": "auto"}, placeholder: map[string]string{"endpoint": "https://<account id>.r2.cloudflarestorage.com"}, noProtect: true,
	},
	{
		id: "s3-b2", name: "Backblaze B2", group: GroupObject, kind: KindS3, docs: "https://www.backblaze.com/docs/cloud-storage-s3-compatible-api",
		placeholder: map[string]string{"endpoint": "https://s3.eu-central-003.backblazeb2.com", "region": "eu-central-003"},
	},
	{
		id: "s3-hetzner", name: "Hetzner Object Storage", group: GroupObject, kind: KindS3, docs: "https://docs.hetzner.com/storage/object-storage/",
		preset: map[string]string{"endpoint": "https://fsn1.your-objectstorage.com", "region": "fsn1"}, noProtect: true,
	},
	{
		id: "s3-wasabi", name: "Wasabi", group: GroupObject, kind: KindS3, docs: "https://docs.wasabi.com/",
		preset: map[string]string{"endpoint": "https://s3.eu-central-1.wasabisys.com", "region": "eu-central-1"},
	},
	{
		id: "s3-do", name: "DigitalOcean Spaces", group: GroupObject, kind: KindS3, docs: "https://docs.digitalocean.com/products/spaces/",
		preset: map[string]string{"endpoint": "https://fra1.digitaloceanspaces.com", "region": "fra1"}, noProtect: true,
	},
	{
		id: "s3-scaleway", name: "Scaleway Object Storage", group: GroupObject, kind: KindS3, docs: "https://www.scaleway.com/en/docs/object-storage/",
		preset: map[string]string{"endpoint": "https://s3.fr-par.scw.cloud", "region": "fr-par"},
	},
	{
		id: "s3-yandex", name: "Yandex Object Storage", group: GroupObject, kind: KindS3, docs: "https://yandex.cloud/docs/storage/",
		preset: map[string]string{"endpoint": "https://storage.yandexcloud.net", "region": "ru-central1"},
	},
	{
		id: "s3-minio", name: "MinIO", group: GroupObject, kind: KindS3, docs: "https://min.io/docs/minio/linux/",
		placeholder: map[string]string{"endpoint": "https://minio.example.com"},
	},
	{
		id: "s3", name: "S3-compatible", group: GroupObject, kind: KindS3,
		placeholder: map[string]string{"endpoint": "https://s3.example.com"},
	},
	{
		id: "azureblob", name: "Azure Blob Storage", group: GroupObject, kind: KindRclone, backend: "azureblob", docs: "https://rclone.org/azureblob/",
		pathHint: "container/prefix", fields: []field{loc("account"), secret("key"), secret("sas_url")},
	},
	{
		id: "gcs", name: "Google Cloud Storage", group: GroupObject, kind: KindRclone, backend: "google cloud storage", docs: "https://rclone.org/googlecloudstorage/",
		pathHint: "bucket/prefix", fields: []field{required(jsonSecret("service_account_credentials")), loc("project_number"), loc("location"), advanced("storage_class")},
		fixed: map[string]string{"bucket_policy_only": "true"},
	},
	{
		id: "swift", name: "OpenStack Swift", group: GroupObject, kind: KindRclone, backend: "swift", docs: "https://rclone.org/swift/",
		placeholder: map[string]string{"auth": "https://keystone.example.com/v3"}, pathHint: "container/prefix", fields: []field{loc("auth"), loc("user"), secret("key"), loc("tenant"), loc("domain"), loc("tenant_domain"), loc("region"), advanced("auth_version")},
	},
	{
		id: "swift-ovh", name: "OVHcloud Object Storage (Swift)", group: GroupObject, kind: KindRclone, backend: "swift", docs: "https://rclone.org/swift/",
		pathHint: "container/prefix", fields: []field{loc("user"), secret("key"), loc("tenant"), loc("region")},
		fixed: map[string]string{"auth": "https://auth.cloud.ovh.net/v3", "auth_version": "3", "domain": "Default", "tenant_domain": "Default"},
	},
	{
		id: "azurefiles", name: "Azure Files", group: GroupObject, kind: KindRclone, backend: "azurefiles", docs: "https://rclone.org/azurefiles/",
		pathHint: "folder", fields: []field{required(loc("share_name")), loc("account"), secret("key"), secret("sas_url"), secret("connection_string")},
	},
	{
		id: "qingstor", name: "QingStor", group: GroupObject, kind: KindRclone, backend: "qingstor", docs: "https://rclone.org/qingstor/",
		pathHint: "bucket/prefix", fields: []field{required(loc("access_key_id")), required(secret("secret_access_key")), loc("zone"), advanced("endpoint")},
	},
	{
		id: "netstorage", name: "Akamai NetStorage", group: GroupObject, kind: KindRclone, backend: "netstorage", docs: "https://rclone.org/netstorage/",
		placeholder: map[string]string{"host": "example-nsu.akamaihd.net/123456"}, pathHint: "folder", fields: []field{loc("host"), loc("account"), secret("secret")},
	},
	{
		id: "storj", name: "Storj", group: GroupObject, kind: KindRclone, backend: "storj", docs: "https://rclone.org/storj/",
		pathHint: "bucket/prefix", fields: []field{required(secret("access_grant"))}, fixed: map[string]string{"provider": "existing"},
	},

	{id: "sftp", name: "SFTP server", group: GroupServer, kind: KindSFTP},
	{
		id: "sftp-hetzner", name: "Hetzner Storage Box", group: GroupServer, kind: KindSFTP, docs: "https://docs.hetzner.com/storage/storage-box/",
		preset: map[string]string{"port": "23"}, placeholder: map[string]string{"host": "u123456.your-storagebox.de", "user": "u123456"},
	},
	{id: "rest", name: "restic REST server", group: GroupServer, kind: KindREST, docs: "https://github.com/restic/rest-server"},
	{
		id: "webdav", name: "WebDAV", group: GroupServer, kind: KindRclone, backend: "webdav", docs: "https://rclone.org/webdav/",
		placeholder: map[string]string{"url": "https://dav.example.com/remote.php/webdav"}, pathHint: "folder", fields: []field{required(loc("url")), loc("vendor"), loc("user"), secret("pass"), secret("bearer_token")},
	},
	{
		id: "smb", name: "SMB / Windows share", group: GroupServer, kind: KindRclone, backend: "smb", docs: "https://rclone.org/smb/",
		placeholder: map[string]string{"host": "nas.lan"}, pathHint: "share/folder", fields: []field{loc("host"), loc("port"), loc("user"), secret("pass"), loc("domain")},
	},
	{
		id: "ftp", name: "FTP / FTPS", group: GroupServer, kind: KindRclone, backend: "ftp", docs: "https://rclone.org/ftp/",
		placeholder: map[string]string{"host": "ftp.example.com"}, pathHint: "folder", fields: []field{loc("host"), loc("port"), loc("user"), secret("pass"), loc("tls"), loc("explicit_tls")},
	},
	{
		id: "sia", name: "Sia", group: GroupServer, kind: KindRclone, backend: "sia", docs: "https://rclone.org/sia/",
		placeholder: map[string]string{"api_url": "http://127.0.0.1:9980"}, pathHint: "folder", fields: []field{required(loc("api_url")), secret("api_password")},
	},
	{
		id: "hdfs", name: "HDFS", group: GroupServer, kind: KindRclone, backend: "hdfs", docs: "https://rclone.org/hdfs/",
		placeholder: map[string]string{"namenode": "namenode.example.com:8020", "username": "root"}, pathHint: "folder", fields: []field{loc("namenode"), loc("username")},
	},
	{
		id: "seafile", name: "Seafile", group: GroupServer, kind: KindRclone, backend: "seafile", docs: "https://rclone.org/seafile/",
		placeholder: map[string]string{"url": "https://seafile.example.com"}, pathHint: "library/folder", fields: []field{loc("url"), loc("user"), secret("pass")},
	},

	{
		id: "nextcloud", name: "Nextcloud", group: GroupDrive, kind: KindRclone, backend: "webdav", docs: "https://rclone.org/webdav/#nextcloud",
		placeholder: map[string]string{"url": "https://cloud.example.com/remote.php/dav/files/<user>"}, pathHint: "folder", encrypt: true, fields: []field{required(loc("url")), required(loc("user")), required(secret("pass"))},
		fixed: map[string]string{"vendor": "nextcloud"},
	},
	{
		id: "owncloud", name: "ownCloud", group: GroupDrive, kind: KindRclone, backend: "webdav", docs: "https://rclone.org/webdav/#owncloud",
		placeholder: map[string]string{"url": "https://cloud.example.com/remote.php/webdav"}, pathHint: "folder", encrypt: true, fields: []field{required(loc("url")), required(loc("user")), required(secret("pass"))},
		fixed: map[string]string{"vendor": "owncloud"},
	},
	{
		id: "yandex-webdav", name: "Yandex Disk (WebDAV)", group: GroupDrive, kind: KindRclone, backend: "webdav", docs: "https://yandex.ru/support/yandex-360/customers/disk/web/ru/webdav",
		placeholder: map[string]string{"user": "you@yandex.ru"}, pathHint: "folder", encrypt: true, fields: []field{required(loc("user")), required(secret("pass"))},
		fixed: map[string]string{"url": "https://webdav.yandex.ru", "vendor": "other"},
	},
	{
		id: "mailru", name: "Mail.ru Cloud", group: GroupDrive, kind: KindRclone, backend: "mailru", docs: "https://rclone.org/mailru/",
		placeholder: map[string]string{"user": "you@mail.ru"}, pathHint: "folder", encrypt: true, fields: []field{loc("user"), secret("pass")},
	},
	{
		id: "mega", name: "MEGA", group: GroupDrive, kind: KindRclone, backend: "mega", docs: "https://rclone.org/mega/",
		placeholder: map[string]string{"user": "you@example.com"}, pathHint: "folder", encrypt: true, fields: []field{loc("user"), secret("pass")},
	},
	{
		id: "koofr", name: "Koofr", group: GroupDrive, kind: KindRclone, backend: "koofr", docs: "https://rclone.org/koofr/",
		placeholder: map[string]string{"user": "you@example.com"}, pathHint: "folder", encrypt: true, fields: []field{loc("user"), secret("password")}, fixed: map[string]string{"provider": "koofr"},
	},
	{
		id: "opendrive", name: "OpenDrive", group: GroupDrive, kind: KindRclone, backend: "opendrive", docs: "https://rclone.org/opendrive/",
		pathHint: "folder", encrypt: true, fields: []field{loc("username"), secret("password")},
	},
	{
		id: "filen", name: "Filen", group: GroupDrive, kind: KindRclone, backend: "filen", docs: "https://rclone.org/filen/",
		placeholder: map[string]string{"email": "you@example.com"}, pathHint: "folder", encrypt: true, fields: []field{loc("email"), secret("password"), secret("api_key")},
	},
	{
		id: "filescom", name: "Files.com", group: GroupDrive, kind: KindRclone, backend: "filescom", docs: "https://rclone.org/filescom/",
		placeholder: map[string]string{"site": "mysite"}, pathHint: "folder", encrypt: true, fields: []field{required(loc("site")), loc("username"), secret("password"), secret("api_key")},
	},
	{
		id: "quatrix", name: "Quatrix", group: GroupDrive, kind: KindRclone, backend: "quatrix", docs: "https://rclone.org/quatrix/",
		placeholder: map[string]string{"host": "example.quatrix.it"}, pathHint: "folder", encrypt: true, fields: []field{loc("host"), required(secret("api_key"))},
	},
	{
		id: "filefabric", name: "Enterprise File Fabric", group: GroupDrive, kind: KindRclone, backend: "filefabric", docs: "https://rclone.org/filefabric/",
		pathHint: "folder", encrypt: true, fields: []field{loc("url"), required(secret("permanent_token")), advanced("root_folder_id")},
	},

	{
		id: "drive", name: "Google Drive", group: GroupDrive, kind: KindRclone, backend: "drive", docs: "https://rclone.org/drive/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLoopback, fields: oauthApp(), fixed: map[string]string{"scope": "drive.file"},
	},
	{
		id: "dropbox", name: "Dropbox", group: GroupDrive, kind: KindRclone, backend: "dropbox", docs: "https://rclone.org/dropbox/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLocalhost, fields: oauthApp(),
	},
	{
		id: "onedrive", name: "Microsoft OneDrive", group: GroupDrive, kind: KindRclone, backend: "onedrive", docs: "https://rclone.org/onedrive/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLocalhost, fields: append(oauthApp(), loc("region"), field{name: "tenant", location: true, advanced: true}),
	},
	{
		id: "box", name: "Box", group: GroupDrive, kind: KindRclone, backend: "box", docs: "https://rclone.org/box/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLoopback, fields: oauthApp(), serial: true, noPitr: true,
	},
	{
		id: "pcloud", name: "pCloud", group: GroupDrive, kind: KindRclone, backend: "pcloud", docs: "https://rclone.org/pcloud/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLocalhost, fields: append(oauthApp(), required(loc("hostname"))),
		placeholder: map[string]string{"hostname": "eapi.pcloud.com"},
	},
	{
		id: "yandex", name: "Yandex Disk", group: GroupDrive, kind: KindRclone, backend: "yandex", docs: "https://rclone.org/yandex/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLoopback, fields: oauthApp(),
	},
	{
		id: "hidrive", name: "HiDrive", group: GroupDrive, kind: KindRclone, backend: "hidrive", docs: "https://rclone.org/hidrive/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectOOB, fields: oauthApp(),
	},
	{
		id: "zoho", name: "Zoho WorkDrive", group: GroupDrive, kind: KindRclone, backend: "zoho", docs: "https://rclone.org/zoho/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLocalhost, fields: append(oauthApp(), required(loc("region"))),
	},
	{
		id: "huaweidrive", name: "Huawei Drive", group: GroupDrive, kind: KindRclone, backend: "huaweidrive", docs: "https://rclone.org/huaweidrive/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectLoopback, fields: oauthApp(),
	},
	{
		id: "jottacloud", name: "Jottacloud", group: GroupDrive, kind: KindRclone, backend: "jottacloud", docs: "https://rclone.org/jottacloud/",
		pathHint: "folder", encrypt: true, connect: ConnectLogin, serial: true, noPitr: true,
	},
	{
		id: "kdrive", name: "Infomaniak kDrive", group: GroupDrive, kind: KindRclone, backend: "kdrive", docs: "https://rclone.org/kdrive/",
		pathHint: "folder", encrypt: true, connect: ConnectOAuth, redirect: redirectRclone, fields: []field{required(loc("drive_id"))},
	},
	{
		id: "protondrive", name: "Proton Drive", group: GroupDrive, kind: KindRclone, backend: "protondrive", docs: "https://rclone.org/protondrive/",
		placeholder: map[string]string{"username": "you@proton.me"}, pathHint: "folder", encrypt: false, connect: ConnectLogin, serial: true, noPitr: true,
		fields: []field{required(loc("username")), required(secret("password")), secret("otp_secret_key"), {name: "mailbox_password", secret: true, advanced: true}},
	},
	{
		id: "pikpak", name: "PikPak", group: GroupDrive, kind: KindRclone, backend: "pikpak", docs: "https://rclone.org/pikpak/",
		placeholder: map[string]string{"user": "you@example.com"}, pathHint: "folder", encrypt: true, connect: ConnectLogin, serial: true, noPitr: true,
		fields: []field{required(loc("user")), required(secret("pass"))},
	},
	{
		id: "internxt", name: "Internxt Drive", group: GroupDrive, kind: KindRclone, backend: "internxt", docs: "https://rclone.org/internxt/",
		placeholder: map[string]string{"email": "you@example.com"}, pathHint: "folder", encrypt: false, connect: ConnectLogin, serial: true, noPitr: true,
		fields: []field{required(loc("email")), required(secret("pass"))},
	},

	{id: "local", name: "Local directory", group: GroupLocal, kind: KindLocal},
}

func providerByID(id string) (provider, bool) {
	i := slices.IndexFunc(providers, func(p provider) bool { return p.id == id })
	if i < 0 {
		return provider{}, false
	}
	return providers[i], true
}

func defaultProvider(kind string) string {
	switch kind {
	case KindS3:
		return "s3"
	case KindSFTP:
		return "sftp"
	case KindREST:
		return "rest"
	case KindLocal:
		return "local"
	}
	return ""
}

func featuresOf(kind, providerID string) BackupStorageFeatures {
	f := storageFeatures(kind)
	if p, ok := providerByID(providerID); ok {
		f.Pitr = f.Pitr && !p.noPitr
		f.Protection = f.Protection && !p.noProtect
	}
	return f
}

func (p provider) providerFilter() string { return p.fixed["provider"] }

func (p provider) option(f field) (rclone.Option, bool) {
	b, ok := rclone.BackendOf(p.backend)
	if !ok {
		return rclone.Option{}, false
	}
	return b.Option(f.name, p.providerFilter())
}

func (p provider) view() BackupStorageProvider {
	out := BackupStorageProvider{
		ID: p.id, Name: p.name, Group: p.group, Kind: p.kind, Backend: p.backend, Docs: p.docs,
		Preset: p.preset, Placeholder: p.placeholder, PathHint: p.pathHint, Features: featuresOf(p.kind, p.id), Encrypt: p.encrypt,
		Connect: p.connect, RedirectURI: p.redirect, Serial: p.connect != "" && p.serial,
	}
	for _, f := range p.fields {
		o, _ := p.option(f)
		typ := o.Type
		switch {
		case f.json:
			typ = "json"
		case typ != "int" && typ != "bool":
			typ = "string"
		}
		v := BackupStorageField{
			Name: f.name, Help: o.Help, Type: typ, Default: o.Default, Required: f.required || o.Required,
			Secret: f.secret || o.Password, Location: f.location, Advanced: f.advanced || (o.Advanced && !f.location && !f.secret && !f.required),
			Exclusive: o.Exclusive,
		}
		for _, e := range o.Examples {
			v.Examples = append(v.Examples, BackupStorageFieldExample{Value: e.Value, Help: e.Help})
		}
		out.Fields = append(out.Fields, v)
	}
	return out
}

func StorageProviders() []BackupStorageProvider {
	out := make([]BackupStorageProvider, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.view())
	}
	return out
}

var (
	optionNameRe = regexp.MustCompile(`^[a-z0-9_]+$`)
	intRe        = regexp.MustCompile(`^[0-9]{1,9}$`)
)

func rcloneValue(f BackupStorageField, raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	switch f.Type {
	case "json":
		var tree any
		if err := json.Unmarshal([]byte(v), &tree); err != nil {
			return "", fmt.Errorf("paste valid JSON")
		}
		compact, _ := json.Marshal(tree)
		return string(compact), nil
	case "int":
		if !intRe.MatchString(v) {
			return "", fmt.Errorf("enter a number")
		}
	case "bool":
		if b, err := strconv.ParseBool(v); err != nil {
			return "", fmt.Errorf("true or false")
		} else {
			v = strconv.FormatBool(b)
		}
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return "", fmt.Errorf("one line only")
	}
	if f.Exclusive && len(f.Examples) > 0 && !slices.ContainsFunc(f.Examples, func(e BackupStorageFieldExample) bool { return e.Value == v }) {
		return "", fmt.Errorf("choose one of the listed values")
	}
	return v, nil
}

type rcloneInput struct {
	options map[string]string
	secrets map[string]string
}

func normalizeRclone(p provider, in BackupStorageInput) (rcloneInput, error) {
	view := p.view()
	byName := map[string]BackupStorageField{}
	for _, f := range view.Fields {
		byName[f.Name] = f
	}
	out := rcloneInput{options: map[string]string{}, secrets: map[string]string{}}
	for k, raw := range in.Options {
		f, ok := byName[k]
		if !optionNameRe.MatchString(k) || !ok || f.Secret {
			return out, invalid("options."+k, "unknown option for %s", p.name)
		}
		v, err := rcloneValue(f, raw)
		if err != nil {
			return out, invalid("options."+k, "%s", err.Error())
		}
		if v != "" {
			out.options[k] = v
		}
	}
	for k, raw := range in.SecretOptions {
		f, ok := byName[k]
		if !optionNameRe.MatchString(k) || !ok || !f.Secret {
			return out, invalid("secret_options."+k, "unknown secret option for %s", p.name)
		}
		v, err := rcloneValue(f, raw)
		if err != nil {
			return out, invalid("secret_options."+k, "%s", err.Error())
		}
		out.secrets[k] = v
	}
	maps.Copy(out.options, p.fixed)
	return out, nil
}

func requiredMissing(p provider, opts, secrets map[string]string) (string, bool) {
	for _, f := range p.view().Fields {
		if !f.Required || f.Default != "" {
			continue
		}
		if f.Secret && secrets[f.Name] == "" {
			return "secret_options." + f.Name, true
		}
		if !f.Secret && opts[f.Name] == "" {
			return "options." + f.Name, true
		}
	}
	return "", false
}

func (s *Service) buildRclone(in BackupStorageInput, old *storageView) (storageConfig, storageSecret, error) {
	p, _ := providerByID(in.Provider)
	cfg := storageConfig{Provider: p.id, Backend: p.backend, Path: in.Path, Encrypt: p.encrypt}
	sec := storageSecret{}
	if old != nil {
		sec = old.secret
		if old.cfg.Provider != p.id {
			return cfg, sec, invalid("provider", "the provider of an rclone storage cannot be changed")
		}
		if in.Encrypt != nil && *in.Encrypt != old.cfg.Encrypt {
			return cfg, sec, invalid("encrypt", "encryption is chosen when the storage is created")
		}
		cfg.Encrypt = old.cfg.Encrypt
	} else if in.Encrypt != nil {
		cfg.Encrypt = *in.Encrypt
	}
	ri, err := normalizeRclone(p, in)
	if err != nil {
		return cfg, sec, err
	}
	cfg.Options = ri.options
	secrets := maps.Clone(sec.Options)
	if secrets == nil || old != nil && locationChanged(p, old.cfg.Options, cfg.Options) {
		secrets = map[string]string{}
	}
	for k, v := range ri.secrets {
		if v == "" {
			delete(secrets, k)
		} else {
			secrets[k] = v
		}
	}
	if field, missing := requiredMissing(p, cfg.Options, secrets); missing {
		return cfg, sec, invalid(field, "required for %s", p.name)
	}
	sec.Options = nil
	if len(secrets) > 0 {
		sec.Options = secrets
	}
	if cfg.Encrypt && sec.CryptPass == "" {
		sec.CryptPass, sec.CryptSalt = randutil.Token(32), randutil.Token(32)
	}
	return cfg, sec, nil
}

func (v storageView) rcloneRemote() rclone.Remote {
	if v.kind == KindS3 {
		return v.s3Remote()
	}
	opts := maps.Clone(v.cfg.Options)
	if opts == nil {
		opts = map[string]string{}
	}
	p, _ := providerByID(v.cfg.Provider)
	byName := map[string]BackupStorageField{}
	for _, f := range p.view().Fields {
		byName[f.Name] = f
	}
	for k, val := range v.secret.Options {
		if f, ok := byName[k]; ok && f.Secret && passwordOption(p, k) {
			val = rclone.Obscure(val)
		}
		opts[k] = val
	}
	return rclone.Remote{Name: rclone.RemoteName(v.id), Type: v.cfg.Backend, Options: opts}
}

func passwordOption(p provider, name string) bool {
	i := slices.IndexFunc(p.fields, func(f field) bool { return f.name == name })
	if i < 0 {
		return false
	}
	o, _ := p.option(p.fields[i])
	return o.Password
}

func locationChanged(p provider, a, b map[string]string) bool {
	for _, f := range p.fields {
		if f.location && a[f.name] != b[f.name] {
			return true
		}
	}
	return false
}
