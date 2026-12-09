package shield

import (
	"encoding/json"
	"net/netip"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

const ActionWAF = "waf"

type wafAudit struct {
	Transaction struct {
		ClientIP    string `json:"client_ip"`
		TimeStamp   string `json:"time_stamp"`
		UniqueID    string `json:"unique_id"`
		Interrupted *bool  `json:"is_interrupted"`
		Request     struct {
			Method  string            `json:"method"`
			URI     string            `json:"uri"`
			Headers map[string]string `json:"headers"`
		} `json:"request"`
		Response struct {
			Code int `json:"http_code"`
		} `json:"response"`
		Messages []struct {
			Message string `json:"message"`
			Details struct {
				RuleID string `json:"ruleId"`
				Data   string `json:"data"`
			} `json:"details"`
		} `json:"messages"`
	} `json:"transaction"`
}

func wafEvaluation(id string) bool {
	return id == "949110" || id == "959100" || id == "949111" || id == "959101" || strings.HasPrefix(id, "980")
}

func header(h map[string]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func (m *Monitor) handleWAF(line []byte) {
	var a wafAudit
	if json.Unmarshal(line, &a) != nil {
		return
	}
	t := a.Transaction
	site, rest, ok := strings.Cut(t.UniqueID, ":")
	if !ok || site == "" {
		return
	}
	_, peer, _ := strings.Cut(rest, ":")
	ip, err := netip.ParseAddr(t.ClientIP)
	if err != nil {
		return
	}
	ip = ip.Unmap()
	var lines []string
	seen := map[string]bool{}
	threshold := false
	for _, msg := range t.Messages {
		id := msg.Details.RuleID
		if wafEvaluation(id) {
			threshold = threshold || strings.HasPrefix(id, "949") || strings.HasPrefix(id, "959")
			continue
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		lines = append(lines, id+" "+msg.Message)
	}
	blocked := t.Response.Code == 403
	if t.Interrupted != nil {
		blocked = *t.Interrupted
	}
	if !blocked && !threshold {
		return
	}
	at := m.now()
	if ts, err := time.Parse("Mon Jan _2 15:04:05 2006", t.TimeStamp); err == nil {
		at = ts.UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.bucket(at)
	if blocked {
		st.blocked++
	} else {
		st.logged++
	}
	m.hits[hitKey{ActionWAF, at.Truncate(hitsBucket)}]++
	m.record(ShieldEvent{
		At: at, Source: SourceWeb, Action: ActionWAF, LogOnly: !blocked, RuleID: ActionWAF, IP: ip.String(), Site: site,
		Host: textx.Cut(header(t.Request.Headers, "Host"), 255), Method: textx.Cut(t.Request.Method, 16), URI: textx.Cut(t.Request.URI, 1024),
		UserAgent: textx.Cut(header(t.Request.Headers, "User-Agent"), 512), Status: t.Response.Code, Detail: textx.Cut(strings.Join(lines, "\n"), 1024),
	})
	if !blocked {
		return
	}
	scope := m.scopes[site]
	if peer != "" {
		scope = m.banScope(site, peer, t.ClientIP)
	} else if !m.scoped {
		scope = "-"
	}
	if scope != "-" {
		m.trigger(ip, scope, "blocks", m.settings.Blocks, "blocked requests")
	}
}
