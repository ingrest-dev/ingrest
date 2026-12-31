package realtime

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestOpenPageHearsAboutComputerBackups(t *testing.T) {
	c := api.Change{Scope: auth.ScopeBackupsDevice}
	if !ChangeAllowed(&auth.Principal{Source: auth.SourceUI, SessionID: "s"}, c) {
		t.Fatal("an open page misses the changes a paired app makes")
	}
	if ChangeAllowed(&auth.Principal{Source: auth.SourceToken, TokenID: "t", Scopes: []string{"*"}}, c) {
		t.Fatal("a full token hears about computer backups")
	}
}
