package mcpserver

import (
	"maps"
	"slices"
)

var toolKeywords = map[string]string{
	"sites_patch":              "maintenance mode page basic auth htpasswd password protect users access deny allow redirect alias add domain canonical www headers compression cache suspend disable enable access log static logging",
	"sites_update":             "replace whole spec location route redirect basic auth htpasswd password protect domain alias maintenance",
	"sites_create":             "new site add domain static reverse proxy redirect stream php",
	"sites_get":                "show site spec settings details",
	"sites_get_config":         "nginx server block rendered configuration",
	"sites_update_route_text":  "nginx location route directives",
	"sites_update_conf":        "nginx configuration file edit",
	"sites_get_live":           "status upstream health down cache",
	"sites_check_upstreams":    "502 bad gateway upstream down backend reachable",
	"sites_get_analytics":      "traffic visitors requests stats",
	"sites_list":               "find site by domain name",
	"shield_create_rule":       "waf block deny path url ip country user agent rate limit challenge rule",
	"shield_preview_rule":      "waf block rule test match traffic",
	"shield_set_site_mode":     "shield on off log only challenge site protection",
	"shield_get":               "waf rules presets modes",
	"logs_search":              "access log requests http status path count query trace errors",
	"containers_get_logs":      "container output stdout stderr logs",
	"containers_control":       "start stop restart kill pause container",
	"containers_list":          "find container by name running status",
	"containers_get_env":       "environment variables container",
	"containers_list_events":   "restarts crash exit oom events history",
	"apps_update":              "env environment variables settings memory limit domain build",
	"apps_deploy":              "redeploy rebuild release git pull latest commit",
	"apps_restart":             "restart app",
	"apps_rollback":            "previous release revert undo deploy",
	"apps_list_releases":       "deploy history releases deployments",
	"library_sync_catalog":     "git pull sync catalog commit branch",
	"files_write":              "upload save edit file content robots",
	"files_read":               "open view cat file content robots",
	"files_list":               "ls directory folder contents",
	"disk_get":                 "disk space free usage storage full",
	"vulns_list_advisories":    "cve vulnerability vulnerabilities security findings fixed version severity",
	"vulns_get_images":         "image scan container vulnerabilities",
	"vulns_scan":               "scan now vulnerabilities",
	"firewall_apply":           "open port allow close block port rule",
	"firewall_get_exposure":    "open ports listening reachable",
	"cron_create":              "schedule cron job periodic task timer",
	"postgres_create_database": "new database create db",
	"postgres_create_role":     "user role owner login",
	"postgres_query":           "sql select query run",
	"alerts_create_channel":    "notification webhook telegram slack email channel",
	"alerts_get":               "incidents firing alerts problems",
	"nodes_list":               "servers nodes machines",
	"webserver_reload":         "nginx reload restart apply config",
	"jobs_list":                "background jobs running tasks",
}

var queryExpand = map[string][]string{
	"vulnerability": {"vuln"},
	"cve":           {"vuln"},
	"waf":           {"shield"},
	"htpasswd":      {"auth"},
	"htaccess":      {"auth"},
	"find":          {"list", "search"},
	"query":         {"search"},
	"upload":        {"write"},
	"server":        {"node"},
	"suspend":       {"pause", "disable"},
	"rollout":       {"deploy"},
	"variable":      {"env"},
	"environment":   {"env"},
}

func KeywordTools() []string {
	return slices.Sorted(maps.Keys(toolKeywords))
}
