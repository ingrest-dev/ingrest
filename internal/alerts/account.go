package alerts

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

var riskyScopes = []string{auth.ScopeBackupsDevice, "*", "*:write", "sudo", "mcp:destructive"}

var accountFeed = auditFeed{
	seenKey: "alerts.account_seen", kind: KindAccount, op: "accountAlert", prime: true,
	list: func(ctx context.Context, q *db.Queries, after string) ([]db.AuditLog, error) {
		return q.ListAccountChanges(ctx, after)
	},
	text: accountText,
}

func (s *Service) accountChanges(ctx context.Context) { s.auditPoll(ctx, accountFeed) }

func accountText(lang string, r db.AuditLog) (string, string, string, bool) {
	var d struct {
		Name      string   `json:"name"`
		Scopes    []string `json:"scopes"`
		Added     []string `json:"added"`
		RevokeAPI bool     `json:"revoke_api"`
		Replaced  bool     `json:"replaced"`
	}
	_ = json.Unmarshal([]byte(r.Details), &d)
	actor := r.Actor
	if actor == "" {
		actor = "?"
	}
	by := tr(lang, "account.by", actor)
	if r.IP != "" {
		by = tr(lang, "account.from", actor, r.IP)
	}
	detail := by + " " + tr(lang, "account.unexpected")
	scopes := strings.Join(d.Scopes, " ")
	risky := slices.ContainsFunc(d.Scopes, func(s string) bool { return slices.Contains(riskyScopes, s) })
	link := "/settings#security"
	var title string
	switch r.Operation {
	case "changePassword":
		title = tr(lang, "account.password")
		if d.RevokeAPI {
			detail = tr(lang, "account.revoked") + " " + detail
		}
	case "disableTOTP":
		title = tr(lang, "account.totp_off")
	case "finishTOTPReplace":
		title = tr(lang, "account.totp_on")
		if d.Replaced {
			title = tr(lang, "account.totp_replaced")
		}
	case "finishPasskeyRegistration":
		title = tr(lang, "account.passkey_added", d.Name)
	case "finishPasskeyLogin", "finishPasskeySudo":
		title, detail = tr(lang, "account.passkey_clone"), tr(lang, "account.passkey_clone_detail")+" "+by
	case "deletePasskey":
		title = tr(lang, "account.passkey_deleted")
	case "regenerateRecoveryCodes":
		title = tr(lang, "account.recovery")
	case "createToken":
		if !risky {
			return "", "", "", false
		}
		title, link = tr(lang, "account.createToken", d.Name, scopes), "/tokens"
	case "updateToken":
		added := slices.DeleteFunc(d.Added, func(s string) bool { return !slices.Contains(riskyScopes, s) })
		if len(added) == 0 {
			return "", "", "", false
		}
		title, link = tr(lang, "account.updateToken", d.Name, strings.Join(added, " ")), "/tokens"
	case "pairApp":
		if !slices.Contains(d.Scopes, auth.ScopeBackupsDevice) {
			return "", "", "", false
		}
		title, link = tr(lang, "account.pair_backups", d.Name), "/tokens"
	case "createBackupDevice":
		title, link = tr(lang, "account.backup_device", d.Name), "/backups"
	case "approveOAuthRequest":
		if !risky {
			return "", "", "", false
		}
		title, link = tr(lang, "account.oauth", r.Target, scopes), "/tokens"
	default:
		return "", "", "", false
	}
	return title, detail, link, true
}
