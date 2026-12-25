package upstream

const (
	GitHub = "https://github.com"

	PanelRepo     = GitHub + "/ingrest-dev/ingrest"
	PanelChannels = PanelRepo + "/releases/download/channels"
	EdgeChannels  = GitHub + "/ingrest-dev/edge/releases/download/channels"
	TrustedBots   = GitHub + "/ingrest-dev/trusted-bots/releases/download/bots/"

	Restic       = GitHub + "/restic/restic/releases/download"
	Rclone       = GitHub + "/rclone/rclone/releases/download"
	WalG         = GitHub + "/wal-g/wal-g/releases/download"
	IPLocationDB = GitHub + "/sapics/ip-location-db/releases/download/latest"

	FireHOL = "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/"
	KEV     = "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json"

	DockerScript = "https://get.docker.com"
	DockerStatic = "https://download.docker.com/linux/static/stable/"
)

const (
	GitHubAPI    = "https://api.github.com"
	BitbucketAPI = "https://api.bitbucket.org/2.0"

	OSV     = "https://api.osv.dev"
	EPSS    = "https://api.first.org/data/v1/epss"
	MaxMind = "https://download.maxmind.com/geoip/databases"

	OpenRouter          = "https://openrouter.ai/api/v1"
	OpenRouterDecisions = "https://openrouter.ai/api/alpha/decisions"
	Anthropic           = "https://api.anthropic.com"
	Typesafe            = "https://api.typesafe.ai/v1"

	LetsEncryptHost    = "acme-v02.api.letsencrypt.org"
	LetsEncrypt        = "https://" + LetsEncryptHost + "/directory"
	LetsEncryptStaging = "https://acme-staging-v02.api.letsencrypt.org/directory"
	ZeroSSL            = "https://acme.zerossl.com/v2/DV90"
	GoogleTrust        = "https://dv.acme-v02.api.pki.goog/directory"
	GoogleTrustStaging = "https://dv.acme-v02.test-api.pki.goog/directory"
)

var (
	GitHubAssetHosts = []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com"}
	EdgeImageHosts   = []string{"ghcr.io", "pkg-containers.githubusercontent.com"}
)
