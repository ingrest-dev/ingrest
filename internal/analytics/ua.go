package analytics

import "strings"

var knownBots = []struct{ name, needle string }{
	{"Googlebot", "googlebot"},
	{"Google", "google-"},
	{"Bingbot", "bingbot"},
	{"YandexBot", "yandex"},
	{"DuckDuckBot", "duckduckbot"},
	{"Baiduspider", "baiduspider"},
	{"Applebot", "applebot"},
	{"AhrefsBot", "ahrefsbot"},
	{"SemrushBot", "semrushbot"},
	{"MJ12bot", "mj12bot"},
	{"DotBot", "dotbot"},
	{"PetalBot", "petalbot"},
	{"GPTBot", "gptbot"},
	{"ChatGPT", "chatgpt-user"},
	{"ClaudeBot", "claudebot"},
	{"Claude", "claude-"},
	{"PerplexityBot", "perplexitybot"},
	{"Bytespider", "bytespider"},
	{"CCBot", "ccbot"},
	{"Amazonbot", "amazonbot"},
	{"Meta", "facebookexternalhit"},
	{"Meta", "meta-externalagent"},
	{"Twitterbot", "twitterbot"},
	{"Slackbot", "slackbot"},
	{"TelegramBot", "telegrambot"},
	{"Discordbot", "discordbot"},
	{"UptimeRobot", "uptimerobot"},
	{"Nuclei", "nuclei"},
	{"zgrab", "zgrab"},
	{"Censys", "censys"},
	{"curl", "curl/"},
	{"Wget", "wget/"},
	{"python-requests", "python-requests"},
	{"Python", "python"},
	{"Go", "go-http-client"},
	{"HeadlessChrome", "headlesschrome"},
}

var botHints = []string{"bot", "crawl", "spider", "scan", "slurp", "http-client", "httpclient", "okhttp", "java/", "libwww", "fetch", "monitor", "preview", "probe"}

func Classify(ua string) (browser, bot string) {
	if strings.TrimSpace(ua) == "" || ua == "-" {
		return "", "(empty)"
	}
	low := strings.ToLower(ua)
	for _, b := range knownBots {
		if strings.Contains(low, b.needle) {
			return "", b.name
		}
	}
	for _, h := range botHints {
		if strings.Contains(low, h) {
			return "", "Other bots"
		}
	}
	switch {
	case strings.Contains(ua, "Edg/") || strings.Contains(ua, "EdgA/") || strings.Contains(ua, "EdgiOS/"):
		return "Edge", ""
	case strings.Contains(ua, "OPR/") || strings.Contains(ua, "Opera"):
		return "Opera", ""
	case strings.Contains(ua, "YaBrowser/"):
		return "Yandex Browser", ""
	case strings.Contains(ua, "SamsungBrowser/"):
		return "Samsung Internet", ""
	case strings.Contains(ua, "Firefox/") || strings.Contains(ua, "FxiOS/"):
		return "Firefox", ""
	case strings.Contains(ua, "Chrome/") || strings.Contains(ua, "CriOS/") || strings.Contains(ua, "Chromium/"):
		return "Chrome", ""
	case strings.Contains(ua, "Safari/") && strings.Contains(ua, "Version/"):
		return "Safari", ""
	case strings.HasPrefix(ua, "Mozilla/"):
		return "Other", ""
	}
	return "", "Other bots"
}
