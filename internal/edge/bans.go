package edge

const (
	BanVar      = "$ingrest_banned"
	BanScopeVar = "$ingrest_ban_scope"
	BanDict     = "ingrest_bans"
)

var BanLines = []string{
	"set_by_lua_block " + BanVar + ` { return require("ingrest.bans").check() }`,
	"if (" + BanVar + ") { return 403; }",
}

var OldBanLines = []string{"if (" + BanVar + ") { return 444; }"}
