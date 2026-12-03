package shield

import (
	"fmt"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/sites"
)

const wafRuleBase = 10000

func (g *Guard) wafProfile(s sites.Site) (WAFSite, bool) {
	if !guardable(s) {
		return WAFSite{}, false
	}
	p, ok := g.cfg.WAF.Sites[s.ID]
	return p, ok
}

func (g *Guard) wafActive(s sites.Site) bool {
	_, ok := g.wafProfile(s)
	return ok && g.env.WAFModule && g.env.CRS != "" && g.env.WAFRules != ""
}

func (g *Guard) wafUsed(list []sites.Site) bool {
	for _, s := range list {
		if g.wafActive(s) {
			return true
		}
	}
	return false
}

func (g *Guard) WAFInactive() string {
	switch {
	case len(g.cfg.WAF.Sites) == 0:
		return ""
	case !g.env.WAFModule:
		return "module"
	case g.env.CRS == "":
		return "crs"
	}
	return ""
}

func (g *Guard) Extra(list []sites.Site) map[string][]byte {
	out := map[string][]byte{}
	if g.wafUsed(list) {
		out[WAFFile] = []byte(g.wafRules(list))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (g *Guard) wafRules(list []sites.Site) string {
	var w strings.Builder
	line := func(format string, args ...any) {
		fmt.Fprintf(&w, format, args...)
		w.WriteByte('\n')
	}
	line("SecRuleEngine On")
	line("SecRequestBodyAccess On")
	line("SecRequestBodyLimit 13107200")
	line("SecRequestBodyNoFilesLimit 1048576")
	line("SecRequestBodyLimitAction ProcessPartial")
	line("SecResponseBodyAccess Off")
	line("SecArgumentSeparator &")
	line("SecCookieFormat 0")
	line("SecStatusEngine Off")
	line("SecTmpDir /tmp")
	line("SecDataDir /tmp")
	line("SecAuditEngine RelevantOnly")
	line(`SecAuditLogRelevantStatus "^$"`)
	line("SecAuditLogParts ABHZ")
	line("SecAuditLogType Serial")
	line("SecAuditLogFormat JSON")
	line("SecAuditLog %s", g.env.WAFLog)
	line(`SecDefaultAction "phase:1,log,auditlog,pass"`)
	line(`SecDefaultAction "phase:2,log,auditlog,pass"`)
	line(`SecAction "id:900990,phase:1,pass,nolog,t:none,setvar:tx.crs_setup_version=%d"`, g.env.CRSVersion)
	line(`SecRule REQUEST_PROTOCOL "@beginsWith HTTP/3" "id:900991,phase:1,pass,nolog,t:none,ctl:ruleRemoveById=920280"`)
	line(`SecRule REQUEST_HEADERS:Content-Type "^application/(?:[a-z0-9.+-]+\+)?json" "id:200001,phase:1,pass,nolog,t:none,t:lowercase,ctl:requestBodyProcessor=JSON"`)
	line(`SecRule REQBODY_ERROR "!@eq 0" "id:200002,phase:2,deny,status:400,log,auditlog,t:none,msg:'Failed to parse request body',logdata:'%%{reqbody_error_msg}',chain"`)
	line(`    SecRule REQBODY_PROCESSOR "!@streq MULTIPART" "t:none"`)
	line(`SecRule REQBODY_ERROR "!@eq 0" "id:200004,phase:2,deny,status:400,log,auditlog,t:none,msg:'Failed to parse request body',logdata:'%%{reqbody_error_msg}',chain"`)
	line(`    SecRule INBOUND_DATA_ERROR "@eq 0" "t:none"`)
	line(`SecRule MULTIPART_STRICT_ERROR "!@eq 0" "id:200003,phase:2,deny,status:400,log,auditlog,t:none,msg:'Multipart request body failed strict validation',chain"`)
	line(`    SecRule INBOUND_DATA_ERROR "@eq 0" "t:none"`)
	line(`SecRule MULTIPART_BOUNDARY_QUOTED|MULTIPART_BOUNDARY_WHITESPACE|MULTIPART_DATA_BEFORE|MULTIPART_HEADER_FOLDING|MULTIPART_INVALID_QUOTING|MULTIPART_INVALID_HEADER_FOLDING|MULTIPART_MISSING_SEMICOLON|MULTIPART_INVALID_PART|MULTIPART_FILE_LIMIT_EXCEEDED|MULTIPART_LF_LINE "!@eq 0" "id:200005,phase:2,deny,status:400,log,auditlog,t:none,msg:'Multipart request body is malformed'"`)
	id := wafRuleBase
	next := func() int { id++; return id }
	var active []sites.Site
	for _, s := range list {
		if !g.wafActive(s) {
			continue
		}
		active = append(active, s)
		p, _ := g.wafProfile(s)
		line("# site: %s", s.Name)
		actions := fmt.Sprintf("setvar:tx.blocking_paranoia_level=%d,setvar:tx.detection_paranoia_level=%d,setvar:tx.inbound_anomaly_score_threshold=%d,setvar:tx.outbound_anomaly_score_threshold=%d",
			p.Paranoia, p.Paranoia, p.Inbound, p.Outbound)
		if p.Mode == WAFDetect {
			actions += ",ctl:ruleEngine=DetectionOnly"
		}
		line(`SecRule UNIQUE_ID "@beginsWith %s:" "id:%d,phase:1,pass,nolog,t:none,%s"`, s.Name, next(), actions)
	}
	for i, e := range g.cfg.WAF.Exclusions {
		ctl := fmt.Sprintf("ctl:ruleRemoveById=%d", e.Rule)
		if e.Target != "" {
			ctl = fmt.Sprintf("ctl:ruleRemoveTargetById=%d;%s", e.Rule, e.Target)
		}
		var scope []sites.Site
		for _, s := range active {
			if len(e.Sites) == 0 || containsID(e.Sites, s.ID) {
				scope = append(scope, s)
			}
		}
		if len(scope) == 0 {
			continue
		}
		line("# field: waf.exclusions[%d]", i)
		if len(e.Sites) == 0 {
			if e.Path == "" {
				line(`SecAction "id:%d,phase:1,pass,nolog,t:none,%s"`, next(), ctl)
			} else {
				line(`SecRule REQUEST_FILENAME "@beginsWith %s" "id:%d,phase:1,pass,nolog,t:none,t:normalizePath,%s"`, e.Path, next(), ctl)
			}
			continue
		}
		for _, s := range scope {
			if e.Path == "" {
				line(`SecRule UNIQUE_ID "@beginsWith %s:" "id:%d,phase:1,pass,nolog,t:none,%s"`, s.Name, next(), ctl)
				continue
			}
			line(`SecRule UNIQUE_ID "@beginsWith %s:" "id:%d,phase:1,pass,nolog,t:none,chain"`, s.Name, next())
			line(`    SecRule REQUEST_FILENAME "@beginsWith %s" "t:none,t:normalizePath,%s"`, e.Path, ctl)
		}
	}
	line("Include %s/*.conf", g.env.CRS)
	return w.String()
}

func containsID(list []string, id string) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}
