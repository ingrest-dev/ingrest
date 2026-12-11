package app

import (
	"log/slog"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/panel"
)

func (a *App) applyDevTimers(d config.Dev) {
	set := d.Timers()
	if len(set) == 0 {
		return
	}
	slog.Warn("dev timers are on: these do not use their production values; never use this in production", "timers", strings.Join(set, ","))
	a.Egress.SetFlushInterval(d.OutboundFlush)
	a.FW.SetConfirmWindow(d.FirewallConfirm)
	a.FW.SetTick(d.FirewallTick)
	a.Alerts.SetEvalInterval(d.AlertsEval)
	a.PG.SetReplicaDownWait(d.ReplicaDownWait)
	a.PG.SetDriftEvery(d.DriftEvery)
	a.PG.SetRestoreFastFail(d.RestoreFastFail)
	a.Vulns.SetKeepDB(d.VulnsDBKeep)
	a.Reboot.SetWaits(d.RebootLeadUnit, d.RebootReturn)
	a.Backups.SetWaits(d.BackupRetry, d.StorageTimeout, d.WalSettle)
	a.Certs.SetACMETimeout(d.ACMETimeout)
	a.Ctrs.SetWaits(d.DockerRemoveWait, d.RecoverEvery)
	panel.SetGuardWait(d.UpdateGuard)
	apps.SetRefsTimeout(d.GitTimeout)
}
