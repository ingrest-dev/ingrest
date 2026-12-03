package shield

type Preset struct {
	Key   string       `json:"key"`
	Name  string       `json:"name"`
	Rules []ShieldRule `json:"rules"`
}

var Presets = []Preset{
	{Key: "generic", Name: "Generic", Rules: []ShieldRule{
		{Managed: "generic/secrets", Name: "Secret scanners", Action: ActionBlock, Ban: true, Conditions: []ShieldCondition{
			{Field: "file", Op: "in", Values: []string{FileHidden}},
		}},
		{Managed: "generic/scanners", Name: "Vulnerability scanners", Action: ActionBlock, Ban: true, Conditions: []ShieldCondition{
			{Field: "user_agent", Op: "matches", Values: []string{`(?i)(sqlmap|nikto|nuclei|zgrab|masscan|nmap|wpscan|dirbuster|gobuster|feroxbuster|ffuf|acunetix|netsparker|jorgee)`}},
		}},
	}},
	{Key: "wordpress-probes", Name: "Anti-WP probes", Rules: []ShieldRule{
		{Managed: "wordpress-probes/paths", Name: "WordPress probes", Action: ActionBlock, Ban: true, Conditions: []ShieldCondition{
			{Field: "path", Op: "matches", Values: []string{`(?i)^/(wp-login\.php|wp-admin|xmlrpc\.php|wp-content/|wp-includes/|wp-json/)`}},
		}},
	}},
	{Key: "api", Name: "Rate limit", Rules: []ShieldRule{
		{Managed: "api/limit", Name: "Rate limit per address", Action: ActionLimit, Limit: &ShieldLimit{Requests: 600, Per: "minute"}, Conditions: []ShieldCondition{
			{Field: "path", Op: "starts", Values: []string{"/"}},
		}},
	}},
}

const (
	FileHidden       = "hidden"
	legacyProbePaths = `(?i)/(\.env|\.git/|\.svn/|\.hg/|\.aws/|\.ssh/|\.htpasswd|\.ds_store|id_rsa|[^/]+\.(sql|bak|old|swp)$|phpinfo\.php|server-status)`
)

func upgradeSecrets(r *ShieldRule) {
	if r.Managed != "generic/secrets" || len(r.Conditions) != 1 {
		return
	}
	if c := r.Conditions[0]; c.Field == "path" && c.Op == "matches" && len(c.Values) == 1 && c.Values[0] == legacyProbePaths {
		r.Conditions = []ShieldCondition{{Field: "file", Op: "in", Values: []string{FileHidden}}}
	}
}

func findPreset(key string) *Preset {
	for i := range Presets {
		if Presets[i].Key == key {
			return &Presets[i]
		}
	}
	return nil
}

func PresetOf(managed string) string {
	for i := 0; i < len(managed); i++ {
		if managed[i] == '/' {
			return managed[:i]
		}
	}
	return managed
}
