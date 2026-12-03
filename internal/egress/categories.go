package egress

import (
	"math"
	"strings"
)

var categories = map[string][]string{
	"telemetry": {
		"telemetry.nextjs.org", "telemetry.astro.build", "telemetry.laravel.com", "sentry.io", "ingest.sentry.io", "segment.io", "segment.com", "mixpanel.com", "amplitude.com",
		"app-measurement.com", "google-analytics.com", "analytics.google.com", "bugsnag.com", "datadoghq.com", "newrelic.com", "nr-data.net", "posthog.com", "rollbar.com", "honeycomb.io", "scarf.sh",
		"dc.services.visualstudio.com", "telemetry.n8n.io", "telemetry.grafana.com", "stats.grafana.org",
	},
	"cdn": {
		"cloudfront.net", "fastly.net", "fastly.com", "akamaized.net", "akamai.net", "edgekey.net", "edgesuite.net", "cloudflare.com", "cloudflare.net", "jsdelivr.net", "unpkg.com", "cdnjs.com", "b-cdn.net", "azureedge.net",
	},
	"cloud": {
		"amazonaws.com", "storage.googleapis.com", "googleapis.com", "azure.com", "blob.core.windows.net", "digitaloceanspaces.com", "docker.io", "docker.com", "ghcr.io", "github.com", "githubusercontent.com", "npmjs.org", "pypi.org", "debian.org", "ubuntu.com",
	},
	"payments": {
		"stripe.com", "paypal.com", "braintreegateway.com", "adyen.com", "checkout.com", "yookassa.ru", "yoomoney.ru", "cloudpayments.ru", "tinkoff.ru", "squareup.com", "paddle.com",
	},
	"mining": {
		"minexmr.com", "supportxmr.com", "nanopool.org", "2miners.com", "f2pool.com", "hashvault.pro", "moneroocean.stream", "nicehash.com", "unmineable.com", "herominers.com", "c3pool.com", "kryptex.network", "xmrpool.eu", "pool.minergate.com", "coinhive.com",
	},
}

var categoryOf = func() map[string]string {
	out := map[string]string{}
	for cat, list := range categories {
		for _, d := range list {
			out[d] = cat
		}
	}
	return out
}()

func Category(name string) string {
	name = strings.ToLower(name)
	for name != "" {
		if c, ok := categoryOf[name]; ok {
			return c
		}
		_, rest, ok := strings.Cut(name, ".")
		if !ok {
			return ""
		}
		name = rest
	}
	return ""
}

func entropy(s string) float64 {
	if s == "" {
		return 0
	}
	var seen [256]int
	for i := range len(s) {
		seen[s[i]]++
	}
	var h float64
	n := float64(len(s))
	for _, c := range seen {
		if c > 0 {
			p := float64(c) / n
			h -= p * math.Log2(p)
		}
	}
	return h
}

func suspiciousName(name string) bool {
	label, _, _ := strings.Cut(name, ".")
	if len(label) < 20 || strings.Contains(label, "-") {
		return false
	}
	digits := 0
	for i := range len(label) {
		if label[i] >= '0' && label[i] <= '9' {
			digits++
		}
	}
	return digits*7 >= len(label) && entropy(label) >= 3.5
}
