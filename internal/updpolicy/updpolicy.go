package updpolicy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/osupdates"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	Key = "updates.policy"

	WhenNotify = "notify"
	WhenWindow = "window"
	WhenNow    = "now"

	panelKey = "panel.update"
	osKey    = "osupdates.auto"
)

var (
	whats   = []string{relchan.WhatSecurity, relchan.WhatPatch, relchan.WhatMinor, relchan.WhatAll}
	osWhats = []string{osupdates.ScopeSecurity, osupdates.ScopeDistro, osupdates.ScopeAll}
	whens   = []string{WhenNotify, WhenWindow, WhenNow}
)

type KindPolicy struct {
	What string `json:"what" enum:"security,patch,minor,all" doc:"Which new versions count: security releases only, or also patch, minor or any releases"`
	When string `json:"when" enum:"notify,window,now" doc:"notify: show and alert only; window: install in the maintenance window; now: install as soon as a check finds it"`
}

type OSKindPolicy struct {
	What string `json:"what" enum:"security,distro,all" doc:"security: security updates only, on Debian also stable point releases; distro: every update of the distribution, like apt upgrade over its own repositories; all: every configured repository, except docker-ce and its packages from Docker's repository, which follow the docker policy"`
	When string `json:"when" enum:"notify,window,now" doc:"notify: show and alert only; window: install in the maintenance window; now: install by the apt timer"`
}

type UpdatePolicy struct {
	Window       string       `json:"window" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" doc:"Start of the daily one-hour maintenance window, server time"`
	Reboot       bool         `json:"reboot" doc:"Reboot at the end of the window when OS updates need it"`
	RemoveUnused bool         `json:"remove_unused" doc:"Remove old kernels and dependencies left by OS updates"`
	Panel        KindPolicy   `json:"panel"`
	Deps         KindPolicy   `json:"deps" doc:"Web server, PostgreSQL, pgbouncer and panel containers (Tetragon, Trivy, BuildKit, Railpack); PostgreSQL and pgbouncer install only in the window, now counts as window for them"`
	Tools        KindPolicy   `json:"tools" doc:"Host tools restic, rclone and wal-g; defaults to the deps policy until saved"`
	OS           OSKindPolicy `json:"os" doc:"OS packages through unattended-upgrades"`
	Docker       KindPolicy   `json:"docker" doc:"Docker Engine: notify or window, an update restarts every container"`
}

func Validate(p UpdatePolicy) error {
	if _, err := relchan.ParseWindow(p.Window); err != nil {
		return &fielderr.Error{Field: "window", Msg: err.Error()}
	}
	for name, k := range map[string]KindPolicy{"panel": p.Panel, "deps": p.Deps, "tools": p.Tools, "os": {What: relchan.WhatSecurity, When: p.OS.When}, "docker": p.Docker} {
		if !slices.Contains(whats, k.What) {
			return &fielderr.Error{Field: name + ".what", Msg: "must be security, patch, minor or all"}
		}
		if !slices.Contains(whens, k.When) {
			return &fielderr.Error{Field: name + ".when", Msg: "must be notify, window or now"}
		}
	}
	if !slices.Contains(osWhats, p.OS.What) {
		return &fielderr.Error{Field: "os.what", Msg: "must be security, distro or all"}
	}
	if p.Docker.When == WhenNow {
		return &fielderr.Error{Field: "docker.when", Msg: "Docker Engine restarts every container: notify or window"}
	}
	return nil
}

func Load(ctx context.Context, st *store.Store) (UpdatePolicy, error) {
	raw, err := st.Q.GetSetting(ctx, Key)
	if errors.Is(err, sql.ErrNoRows) {
		return derive(ctx, st)
	}
	if err != nil {
		return UpdatePolicy{}, err
	}
	p, err := derive(ctx, st)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return p, fmt.Errorf("%s: %w", Key, err)
	}
	var stored struct {
		Tools *KindPolicy `json:"tools"`
	}
	if json.Unmarshal([]byte(raw), &stored) == nil && stored.Tools == nil {
		p.Tools = p.Deps
	}
	return p, nil
}

func Save(ctx context.Context, st *store.Store, p UpdatePolicy) error {
	if err := Validate(p); err != nil {
		return err
	}
	return store.SaveJSON(ctx, st.Q, Key, p)
}

func fromAuto(auto string) KindPolicy {
	switch auto {
	case "security":
		return KindPolicy{What: relchan.WhatSecurity, When: WhenNow}
	case "window":
		return KindPolicy{What: relchan.WhatMinor, When: WhenWindow}
	}
	return KindPolicy{What: relchan.WhatMinor, When: WhenNotify}
}

func PanelAuto(k KindPolicy) string {
	switch k.When {
	case WhenWindow:
		return "window"
	case WhenNow:
		return "security"
	}
	return "off"
}

func derive(ctx context.Context, st *store.Store) (UpdatePolicy, error) {
	var panel struct {
		Auto string `json:"auto"`
	}
	os := struct {
		Enabled      bool   `json:"enabled"`
		Reboot       bool   `json:"reboot"`
		RemoveUnused bool   `json:"remove_unused"`
		Scope        string `json:"scope"`
	}{RemoveUnused: true}
	if _, err := store.LoadJSON(ctx, st.Q, panelKey, &panel); err != nil {
		return UpdatePolicy{}, err
	}
	if _, err := store.LoadJSON(ctx, st.Q, osKey, &os); err != nil {
		return UpdatePolicy{}, err
	}
	p := UpdatePolicy{
		Window: relchan.DefaultWindow, Reboot: os.Reboot, RemoveUnused: os.RemoveUnused,
		Panel: fromAuto(panel.Auto), Deps: fromAuto(panel.Auto), Tools: fromAuto(panel.Auto),
		OS:     OSKindPolicy{What: osupdates.ScopeOf(os.Scope), When: WhenNotify},
		Docker: KindPolicy{What: relchan.WhatPatch, When: WhenNotify},
	}
	if os.Enabled {
		p.OS.When = WhenNow
	}
	return p, nil
}

func (p UpdatePolicy) Win() relchan.Window { return relchan.MustWindow(p.Window) }

func (k KindPolicy) Takes(current, candidate string, security bool) bool {
	return !relchan.Older(candidate, current) && relchan.Allows(k.What, security, relchan.Delta(current, candidate))
}
