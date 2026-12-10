# OWASP ZAP scan of the panel

Started 2026-12-10T14:31:23Z. ZAP 2.17.1 (`zaproxy/zap-stable:2.17.1@sha256:d0fa70b1d435b883ed66ab97f8b50a5406dc75e9fbaeef80a8884293c8f9437c`), packaged scans, panel request limits and sign-in lockout off
(`dev.rate_limit_exempt` for the scanner and test runner addresses, so answers do not turn into 429; both limits have their own tests), active scan capped at 20 min. API passes import `docs/openapi.json` (SSE operations removed). Pass/fail: any alert, Informational included, without a written reason why it is not a finding.

| Pass | Target | Auth | Operations | Active scan | Took | Alerts (H/M/L/I) |
|---|---|---|---:|---|---:|---|
| spa | main listener, SPA from the entry path | entry cookie | - | - | 14s | 0/0/0/2 |
| api-anon | main listener API | entry cookie, no session | 589 | 100% (68189 requests, FINISHED) | 4m46s | 0/0/1/3 |
| api-read | public port API | token `*:read` | 589 | 100% (67404 requests, FINISHED) | 4m58s | 0/0/2/3 |
| api-write | public port API, DELETEs without the destructive flag left to api-destroy | token `*` (no sudo) | 580 | 100% (66022 requests, FINISHED) | 4m58s | 0/0/2/3 |
| api-session | main listener API, all but destructive operations and DELETEs | signed-in session + CSRF token, sudo on | 375 | 100% (37215 requests, FINISHED) | 2m59s | 2/0/3/4 |
| ui-session | main listener, UI crawled by the ajax spider | signed-in session + CSRF token, sudo on | - | 100% (19799 requests, FINISHED) | 16m32s | 2/0/3/7 |
| api-destroy | main listener API, destructive operations and DELETEs, run last | signed-in session + CSRF token, sudo on | 192 | 100% (30497 requests, FINISHED) | 3m26s | 0/0/4/3 |

### Coverage: api-anon

589 operations, 247 of them on real objects. 66275 requests matched an operation; 3 operations reached their handler, 586 were refused (401/403).

### Coverage: api-read

589 operations, 247 of them on real objects. 65574 requests matched an operation; 204 operations reached their handler, 379 were refused (401/403).

### Coverage: api-write

580 operations, 240 of them on real objects. 64256 requests matched an operation; 276 operations reached their handler, 298 were refused (401/403).

Never reached their handler:

- `acceptFirewallData`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `addFirewallEntry`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `addPgReplica`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `addPgReplication`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `addSSHKey`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `answerBackupStorageConnect`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyFirewall`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyOutboundConnections`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyOutboundDNS`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyPanelUpdate`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyPgSettings`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyRuntimeAgent`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `applyStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `approveMCPApproval`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `approveOAuthRequest`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `backupPgPitr`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `beginPasskeyLogin`: no request
- `beginPasskeyRegistration`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `beginPasskeySudo`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `beginTOTPReplace`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `changeLibraryInstall`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `changePassword`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `changeUsername`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `chmodFiles`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `chownFiles`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `clearCrashes`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `clearOutboundData`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `clearRuntimeFindings`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `clearVulnData`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `clonePgDatabase`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `configureLibraryInstall`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `confirmFirewall`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `confirmPanelAccess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `confirmSSHPort`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `connectPgServer`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `connectTerminalUser`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `containerAction`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `controlFail2ban`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `controlRuntime`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `controlVulnResponse`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `convertGitHubApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `copyFile`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `createAIConnection`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createAlertChannel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createBackupSet`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createBackupStorage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createContainer`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createCronJob`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createDNSCredential`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createGitHubAppManifest`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createLibraryCatalog`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createNodeJoinCode`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createOutboundRule`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createPgDatabase`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createPgInstance`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createPgRole`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createProcess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createShieldRule`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `createSite`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `createStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createTerminalUser`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `createToken`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `createVulnIgnore`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteAIConnection`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteAlertChannel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteAlertRule`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteBackupSet`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteBackupStorage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteCertificate`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteContainer`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteCronJob`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteDNSCredential`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteFiles`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteFirewallEntry`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteGitHubApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteImage`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteLibraryCatalog`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteLibraryLocalApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteNetwork`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteOutboundPolicy`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteOutboundRule`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deletePasskey`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `deletePgDump`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deletePgInstance`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deletePgPitrPrevious`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deletePgPooler`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deletePgReplEndpoint`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deletePgReplica`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteProcess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteRegistry`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteSSHKey`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteSafetySnapshot`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteShieldEdgeBan`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteShieldRule`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteSite`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteTerminalRecording`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `deleteToken`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `deleteTrashItem`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `deleteVolume`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `denyOAuthRequest`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `deployApp`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `disableRootless`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `disableTOTP`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `disconnectTerminalUser`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `downStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `downloadBackupItem`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `downloadPgDump`: 0 
- `dropPgDatabase`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `dropPgRole`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `emptyTrash`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `enableRootless`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `execContainer`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `executePgSql`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `exportBackupKeys`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `exportBackupStorageAccess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `extractArchive`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `fencePgInstance`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `fetchFileURL`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `finishPasskeyLogin`: no request
- `finishPasskeyRegistration`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `finishPasskeySudo`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `finishTOTPReplace`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `forgetAllTrustedDevices`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `forgetTrustedDevice`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `getAccount`: 0 
- `getAppWebhook`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getAuthStatus`: no request
- `getContainerEnv`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getContainerForm`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getMCPSettings`: 0 
- `getOAuthRequest`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `getPanelDoctor`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getPgConfig`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getPgPassword`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getStackFiles`: 0 
- `getStackSeparation`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getStackVersion`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getTerminalRecording`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `getToken`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `importStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `installFail2ban`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `installGeoIPDatabase`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `installLibraryApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `installRuntime`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `joinController`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `keepPgMajor`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `listMCPApprovals`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listMCPTools`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listNotifications`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listOAuthGrants`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listPasskeys`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listSessions`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listTokenScopes`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listTokens`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `listTrustedDevices`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `login`: no request
- `loginRecovery`: no request
- `loginTOTP`: no request
- `logout`: no request
- `moveFile`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `openTerminal`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `orderShieldRules`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `pgInstanceAction`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `pinWebServerImage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `planLibraryChange`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `planLibraryConfigure`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `planStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `preparePgStandby`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `processAction`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `promotePgReplication`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `promotePgStandby`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `prune`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `queryPgDatabase`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `readNotifications`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `rebootHost`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `recreateContainer`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `regenerateRecoveryCodes`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `rejectMCPApproval`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `removeHostSwap`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `removeNode`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `removePgReplication`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `removeWebServer`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `renamePasskey`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `reportUIError`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `restartApp`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `restartOutboundPending`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restartPanel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restoreBackup`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restorePgAccess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restorePgDatabase`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restorePgPitr`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restoreSafetySnapshot`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `restoreTrashItem`: 403 {"title":"Forbidden","status":403,"detail":"confirm with a second factor to continue","cod…
- `resyncPgReplication`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `revertFirewall`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `revertSSHPort`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `revokeAgentController`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `revokeCertificate`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `revokeOtherSessions`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `revokeSession`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `rollbackApp`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `rollbackComponent`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `rollbackConfigVersion`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `rollbackPanelUpdate`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `rollbackPgMajor`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `rollbackWebServerImage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `rotateAppWebhook`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `rotatePgPassword`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `runBackupSet`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `runCleanup`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `runContainerCommand`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `runCronJob`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `runOSAutoUpdates`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `runSystemTask`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `saveLibraryLocalApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `saveOutboundPolicy`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `seedPgStandby`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `separateStack`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setBackupSetEnabled`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setDockerSocket`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setHostSwap`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setHostTuning`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setHostname`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setLogStorage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setPgExtension`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setPgPitr`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setPgReplEndpoint`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setPgStandbyLogin`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setRootlessPorts`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `setSessionTimeouts`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `setShieldAttack`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setShieldChallenge`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setShieldPreset`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setShieldRuleEnabled`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setShieldSiteMode`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setShieldSiteWAF`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setShieldWAF`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `setup`: no request
- `signalPgBackend`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `startBackupStorageConnect`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `stopPanel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `sudoPassword`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `sudoTOTP`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `testAlertChannel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `testCronJob`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `unfencePgInstance`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `uninstallLibraryApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateAIConnection`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateAITask`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateAlertAI`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateAlertChannel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateApp`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateBackupSet`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateBackupStorage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateCertificate`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `updateComponent`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateContainer`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateCronJob`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateDNSCredential`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateEngineConfig`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateFail2ban`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateFirewallEntry`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateLibraryCatalog`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateMCPSettings`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `updateMaintSettings`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateNodeEndpoint`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateOAuthGrant`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `updateOSAutoUpdates`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateOutboundConnectionSettings`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `updateOutboundDNSSettings`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateOutboundRule`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePanelAccess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePanelUpdateSettings`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePgConfig`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePgHba`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePgPooler`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePgRole`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updatePgServer`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateProcess`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateRuntimeSettings`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateSSH`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateShieldAutoban`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `updateShieldRule`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `updateSite`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `updateSiteConf`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateSiteRouteText`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateTerminalSettings`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateToken`: 403 {"title":"Forbidden","status":403,"detail":"this operation requires an interactive session…
- `updateUpdatePolicy`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateVulnAdvisor`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateVulnImages`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateVulnResponse`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateVulnSources`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateWebServerConf`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateWebServerFiles`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `updateWebServerImage`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateWebServerKernel`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `updateWebServerSettings`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…
- `upgradePgInstance`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `upgradePgMajor`: 403 {"title":"Forbidden","status":403,"detail":"token lacks scope sudo","code":"scope"} 
- `writeFile`: 403 {"title":"Forbidden","status":403,"detail":"destructive operations over REST are not cover…

### Coverage: api-session

375 operations, 129 of them on real objects. 35701 requests matched an operation; 368 operations reached their handler, 7 were refused (401/403).

Never reached their handler:

- `finishPasskeyLogin`: 401 {"title":"Unauthorized","status":401,"detail":"login challenge expired or invalid","code":…
- `finishPasskeyRegistration`: 401 {"title":"Unauthorized","status":401,"detail":"login challenge expired or invalid","code":…
- `finishPasskeySudo`: 401 {"title":"Unauthorized","status":401,"detail":"login challenge expired or invalid","code":…
- `login`: 401 {"title":"Unauthorized","status":401,"detail":"invalid credentials","code":"invalid_creden…
- `loginRecovery`: 401 {"title":"Unauthorized","status":401,"detail":"login challenge expired or invalid","code":…
- `loginTOTP`: 401 {"title":"Unauthorized","status":401,"detail":"login challenge expired or invalid","code":…
- `sudoTOTP`: 422 {"title":"Unprocessable Entity","status":422,"detail":"validation failed","errors":[{"mess…

Left out of this pass because they would end the scan itself:

- `POST /account/password` (changePassword): changes the credentials the scan signed in with
- `POST /account/totp/finish` (finishTOTPReplace): changes the second factor the scan uses for sudo
- `POST /auth/logout` (logout): ends the scan's own session
- `POST /panel/update/apply` (applyPanelUpdate): replaces the build under test
- `PUT /account/session-timeouts` (setSessionTimeouts): can shorten the scan's own session to a minute
- `PUT /account/username` (changeUsername): changes the credentials the scan signed in with
- `PUT /firewall` (applyFirewall): can close the panel and SSH ports to the scanner
- `PUT /panel/update` (updatePanelUpdateSettings): can turn on auto-update, which replaces the build under test

### Coverage: api-destroy

192 operations, 117 of them on real objects. 27953 requests matched an operation; 192 operations reached their handler, 1 were refused (401/403).

Left out of this pass because they would end the scan itself:

- `DELETE /account/sessions/{id}` (revokeSession): can revoke the scan's own session
- `DELETE /account/totp` (disableTOTP): changes the second factor the scan uses for sudo
- `POST /firewall/confirm` (confirmFirewall): can close the panel and SSH ports to the scanner
- `POST /panel/access/confirm` (confirmPanelAccess): moves the panel port and entry path away from the scanner
- `POST /panel/restart` (restartPanel): restarts the panel under test
- `POST /panel/stop` (stopPanel): stops the panel under test
- `POST /panel/update/rollback` (rollbackPanelUpdate): replaces the build under test
- `POST /ssh/confirm` (confirmSSHPort): moves the SSH port the test harness uses
- `POST /system/reboot` (rebootHost): reboots the host under test
- `POST /system/updates/auto/run` (runOSAutoUpdates): runs a full OS upgrade on the host under test
- `PUT /panel/access` (updatePanelAccess): moves the panel port and entry path away from the scanner
- `PUT /ssh` (updateSSH): moves the SSH port the test harness uses
- `PUT /system/updates/auto` (updateOSAutoUpdates): can schedule OS upgrades with reboots during the scan
- `PUT /updates/policy` (updateUpdatePolicy): can turn on auto-update, which replaces the build under test

### spa

- Informational `10109` Modern Web Application: 3 instances (not a finding: detection only: the panel UI is a single-page app)
  - GET `https://192.168.1.237:44822/` evidence `<script type="module" crossorigin src="/assets/index-DLZDGwSC.js"></script>`
  - GET `https://192.168.1.237:44822/robots.txt` evidence `<script type="module" crossorigin src="/assets/index-DLZDGwSC.js"></script>`
  - GET `https://192.168.1.237:44822/sitemap.xml` evidence `<script type="module" crossorigin src="/assets/index-DLZDGwSC.js"></script>`
- Informational `10015` Re-examine Cache-control Directives: 4 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - GET `https://192.168.1.237:44822/` param `cache-control` evidence `no-cache`
  - GET `https://192.168.1.237:44822/robots.txt` param `cache-control` evidence `no-cache`
  - GET `https://192.168.1.237:44822/site.webmanifest` param `cache-control`

### api-anon

- Low `100001` Unexpected Content-Type was returned: 1 instances (not a finding: the API scan also requests the server root, which is the panel's HTML page, not an API path)
  - GET `https://192.168.1.237:44822` evidence `text/html`
- Informational `100000` A Client Error response code was returned by the server: 1668 instances (not a finding: 4xx answers to the scanner's own requests: unknown paths, no session or scope, invalid bodies, objects an earlier probe deleted)
  - DELETE `https://192.168.1.237:44822/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616` evidence `401`
  - DELETE `https://192.168.1.237:44822/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616/` evidence `404`
  - DELETE `https://192.168.1.237:44822/api/v1/account/passkeys/01a26039-df86-789c-ac14-72305b7a3f45` evidence `401`
- Informational `10111` Authentication Request Identified: 3 instances (not a finding: detection only: sign-in, first setup and the standby seed (the primary's admin login) carry a user name and password)
  - POST `https://192.168.1.237:44822/api/v1/auth/setup` param `username` evidence `password`
  - POST `https://192.168.1.237:44822/api/v1/postgres/01a26033-8384-776b-ada6-e301c8e3cd3c/standby/seed` param `user` evidence `password`
  - POST `https://192.168.1.237:44822/api/v1/auth/login` param `username` evidence `password`
- Informational `10015` Re-examine Cache-control Directives: 1 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - GET `https://192.168.1.237:44822/api/v1/auth/status` param `cache-control` evidence `no-store`

### api-read

- Low `2` Private IP Disclosure: 12 instances (not a finding: the panel shows its own server's interfaces, containers and networks to the signed-in administrator)
  - GET `https://192.168.1.237:22679/api/v1/agent` evidence `192.168.1.241:42010`
  - GET `https://192.168.1.237:22679/api/v1/alerts` evidence `192.168.1.130`
  - GET `https://192.168.1.237:22679/api/v1/containers` evidence `172.20.0.2`
- Low `10096` Timestamp Disclosure - Unix: 5 instances (not a finding: metrics, jobs and logs carry Unix times by design; only signed-in callers get them)
  - GET `https://192.168.1.237:22679/api/v1/metrics?range=1h` evidence `1796907521`
  - GET `https://192.168.1.237:22679/api/v1/metrics?range=1h` evidence `1796910180`
  - GET `https://192.168.1.237:22679/api/v1/metrics?range=1h` evidence `1796910240`
- Informational `100000` A Client Error response code was returned by the server: 1511 instances (not a finding: 4xx answers to the scanner's own requests: unknown paths, no session or scope, invalid bodies, objects an earlier probe deleted)
  - DELETE `https://192.168.1.237:22679/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616` evidence `403`
  - DELETE `https://192.168.1.237:22679/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616/` evidence `404`
  - DELETE `https://192.168.1.237:22679/api/v1/account/passkeys/01a26039-df86-789c-ac14-72305b7a3f45` evidence `403`
- Informational `10111` Authentication Request Identified: 1 instances (not a finding: detection only: sign-in, first setup and the standby seed (the primary's admin login) carry a user name and password)
  - POST `https://192.168.1.237:22679/api/v1/postgres/01a26033-8384-776b-ada6-e301c8e3cd3c/standby/seed` param `user` evidence `password`
- Informational `10015` Re-examine Cache-control Directives: 5 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - GET `https://192.168.1.237:22679/api/v1/agent` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:22679/api/v1/ai` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:22679/api/v1/alerts` param `cache-control` evidence `no-store`

### api-write

- Low `2` Private IP Disclosure: 12 instances (not a finding: the panel shows its own server's interfaces, containers and networks to the signed-in administrator)
  - GET `https://192.168.1.237:22679/api/v1/agent` evidence `192.168.1.241:42010`
  - GET `https://192.168.1.237:22679/api/v1/alerts` evidence `192.168.1.130`
  - GET `https://192.168.1.237:22679/api/v1/containers` evidence `172.20.0.2`
- Low `10096` Timestamp Disclosure - Unix: 5 instances (not a finding: metrics, jobs and logs carry Unix times by design; only signed-in callers get them)
  - GET `https://192.168.1.237:22679/api/v1/metrics?range=1h` evidence `1796907839`
  - GET `https://192.168.1.237:22679/api/v1/metrics?range=1h` evidence `1796910180`
  - GET `https://192.168.1.237:22679/api/v1/metrics?range=1h` evidence `1796910240`
- Informational `100000` A Client Error response code was returned by the server: 1445 instances (not a finding: 4xx answers to the scanner's own requests: unknown paths, no session or scope, invalid bodies, objects an earlier probe deleted)
  - DELETE `https://192.168.1.237:22679/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616` evidence `403`
  - DELETE `https://192.168.1.237:22679/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616/` evidence `404`
  - DELETE `https://192.168.1.237:22679/api/v1/account/passkeys/01a26039-df86-789c-ac14-72305b7a3f45` evidence `403`
- Informational `10111` Authentication Request Identified: 1 instances (not a finding: detection only: sign-in, first setup and the standby seed (the primary's admin login) carry a user name and password)
  - POST `https://192.168.1.237:22679/api/v1/postgres/01a26033-8384-776b-ada6-e301c8e3cd3c/standby/seed` param `user` evidence `password`
- Informational `10015` Re-examine Cache-control Directives: 5 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - GET `https://192.168.1.237:22679/api/v1/agent` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:22679/api/v1/ai` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:22679/api/v1/alerts` param `cache-control` evidence `no-store`

### api-session

- High `40018` SQL Injection: 1 instances (not a finding: false positive, checked after the pass: an earlier probe of the scan created `zap AND 1=1 --` in `/api/v1/registries` with the probe text stored as a plain name; the `1=1` request then hit the duplicate name (409) while the `1=2` one was new (201))
  - POST `https://192.168.1.237:44822/api/v1/registries` param `name`
- High `40018` SQL Injection - PostgreSQL: 1 instances (not a finding: the panel's SQL console runs the SQL the signed-in administrator sends (sudo required): a PostgreSQL syntax error is its answer to that SQL)
  - POST `https://192.168.1.237:44822/api/v1/postgres/01a26033-8384-776b-ada6-e301c8e3cd3c/databases/postgres/query` param `sql` evidence `unterminated quoted string at or near`
- Low `2` Private IP Disclosure: 12 instances (not a finding: the panel shows its own server's interfaces, containers and networks to the signed-in administrator)
  - GET `https://192.168.1.237:44822/api/v1/account/devices` evidence `192.168.1.130`
  - GET `https://192.168.1.237:44822/api/v1/account/sessions` evidence `192.168.1.241`
  - GET `https://192.168.1.237:44822/api/v1/agent` evidence `192.168.1.241:42010`
- Low `10096` Timestamp Disclosure - Unix: 5 instances (not a finding: metrics, jobs and logs carry Unix times by design; only signed-in callers get them)
  - GET `https://192.168.1.237:44822/api/v1/metrics?range=1h` evidence `1796908137`
  - GET `https://192.168.1.237:44822/api/v1/metrics?range=1h` evidence `1796910180`
  - GET `https://192.168.1.237:44822/api/v1/metrics?range=1h` evidence `1796910240`
- Low `100001` Unexpected Content-Type was returned: 2 instances (not a finding: the API scan also requests the server root, which is the panel's HTML page, not an API path; a terminal recording downloads in asciinema format (`application/x-asciicast`), as the API declares)
  - GET `https://192.168.1.237:44822` evidence `text/html`
  - GET `https://192.168.1.237:44822/api/v1/terminal/recordings/01a26039-df8b-7108-a373-754b01f092cf` evidence `application/x-asciicast`
- Informational `100000` A Client Error response code was returned by the server: 944 instances (not a finding: 4xx answers to the scanner's own requests: unknown paths, no session or scope, invalid bodies, objects an earlier probe deleted)
  - GET `https://192.168.1.237:44822/api/v1` evidence `404`
  - GET `https://192.168.1.237:44822/api/v1/` evidence `404`
  - GET `https://192.168.1.237:44822/api/v1/4681439640215769019` evidence `404`
- Informational `10111` Authentication Request Identified: 2 instances (not a finding: detection only: sign-in, first setup and the standby seed (the primary's admin login) carry a user name and password)
  - POST `https://192.168.1.237:44822/api/v1/auth/setup` param `username` evidence `password`
  - POST `https://192.168.1.237:44822/api/v1/auth/login` param `username` evidence `password`
- Informational `10027` Information Disclosure - Suspicious Comments: 1 instances (not a finding: false positive: ZAP matched the word USERNAME in the JSON field `username` (the registry login); JSON has no comments)
  - GET `https://192.168.1.237:44822/api/v1/registries` evidence `","host":"ghcr.io","username":"","has_password":`
- Informational `10015` Re-examine Cache-control Directives: 5 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - GET `https://192.168.1.237:44822/api/v1/account` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:44822/api/v1/account/devices` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:44822/api/v1/account/passkeys` param `cache-control` evidence `no-store`

### ui-session

- High `6` Path Traversal: 2 instances (not a finding: ZAP sent the URL's last segment `check` as the upstream `name` and got 200, while its 38-character probe name was refused by the 30-character limit on upstream names (422); the reply carries the name and the dial result, no file; the file manager browses the server's own filesystem for its administrator by design: `path` is an absolute host path, and reads outside site folders need sudo)
  - POST `https://192.168.1.237:44822/api/v1/upstreams/check` param `name`
  - GET `https://192.168.1.237:44822/api/v1/files?path=%2F&offset=0&limit=100` param `path` evidence `etc`
- High `110005` Personally Identifiable Information via WebSocket: 10 instances (not a finding: false positive, checked after the pass: every match is the fraction digits of a float in a metrics frame (cpu share, network rate) that passes the Luhn check by chance)
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `2503128911138565`
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `2543903662819458`
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `3506135737540952`
- Low `2` Private IP Disclosure: 7 instances (not a finding: the panel shows its own server's interfaces, containers and networks to the signed-in administrator; the Docker networks form shows 172.30.0.0/16 as an example subnet)
  - GET `https://192.168.1.237:44822/api/v1/alerts` evidence `192.168.1.241`
  - GET `https://192.168.1.237:44822/api/v1/audit?limit=8` evidence `192.168.1.130`
  - GET `https://192.168.1.237:44822/api/v1/containers` evidence `172.23.0.2`
- Low `110006` Private IP Disclosure via WebSocket: 6 instances (not a finding: the realtime channel of a signed-in session carries the same container, process and network data as the API: the panel shows its own server's interfaces, containers and networks to the signed-in administrator)
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `172.17.0.4`
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `172.20.0.2`
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `172.21.0.2`
- Low `10096` Timestamp Disclosure - Unix: 5 instances (not a finding: metrics, jobs and logs carry Unix times by design; only signed-in callers get them)
  - GET `https://192.168.1.237:44822/api/v1/metrics?range=1h` evidence `1796908302`
  - GET `https://192.168.1.237:44822/api/v1/metrics?range=1h` evidence `1796910180`
  - GET `https://192.168.1.237:44822/api/v1/metrics?range=1h` evidence `1796910240`
- Informational `110002` Base64 Disclosure in WebSocket message: 21 instances (not a finding: false positive: every match is a word followed by `=` in a process command line or container option of a realtime frame (`seccomp=`, `propagation=`), not Base64 data)
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `NTIFIER=`
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `address=`
  - GET `https://192.168.1.237:44822/api/v1/ws` evidence `ath=`
- Informational `120000` Information Disclosure - Information in Browser localStorage: 4 instances (not a finding: the UI keeps the server summary and the account settings (no tokens, no secrets) to draw the first screen; they are removed at sign-out, when the panel reports the session ended, and on a new build)
  - GET `https://192.168.1.237:44822/` param `ingrest.cache`
  - GET `https://192.168.1.237:44822/shield` param `ingrest.cache`
  - GET `https://192.168.1.237:44822/sites` param `ingrest.cache`
- Informational `120000` Information Disclosure - Information in Browser sessionStorage: 3 instances (not a finding: the router keeps scroll positions of the pages visited in this tab)
  - GET `https://192.168.1.237:44822/` param `tsr-scroll-restoration-v1_3`
  - GET `https://192.168.1.237:44822/shield` param `tsr-scroll-restoration-v1_3`
  - GET `https://192.168.1.237:44822/sites` param `tsr-scroll-restoration-v1_3`
- Informational `10024` Information Disclosure - Sensitive Information in URL: 1 instances (not a finding: browsers send no headers on a WebSocket, so the terminal takes a ticket in the URL: valid for 30 seconds, bound to the session, spent on first use)
  - GET `https://192.168.1.237:44822/api/v1/terminal/ws?ticket=qp4WrPmGD8OjAZZ5cTNhzM4z0CsffSwU&cols=102&rows=23` param `ticket` evidence `ticket`
- Informational `10109` Modern Web Application: 5 instances (not a finding: detection only: the panel UI is a single-page app)
  - GET `https://192.168.1.237:44822/` evidence `<script type="module" crossorigin src="/assets/index-DLZDGwSC.js"></script>`
  - GET `https://192.168.1.237:44822/robots.txt` evidence `<script type="module" crossorigin src="/assets/index-DLZDGwSC.js"></script>`
  - GET `https://192.168.1.237:44822/shield` evidence `<script type="module" crossorigin src="/assets/index-DLZDGwSC.js"></script>`
- Informational `10015` Re-examine Cache-control Directives: 5 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - GET `https://192.168.1.237:44822/` param `cache-control` evidence `no-cache`
  - GET `https://192.168.1.237:44822/api/v1/auth/status` param `cache-control` evidence `no-store`
  - GET `https://192.168.1.237:44822/robots.txt` param `cache-control` evidence `no-cache`
- Informational `10104` User Agent Fuzzer: 5 instances (not a finding: ZAP compares body hashes, and each answer carries a fresh random value (the UI page its CSP nonce, `POST /api/v1/terminal` a new one-time ticket): status and content match for every User-Agent)
  - GET `https://192.168.1.237:44822` param `Header User-Agent`
  - GET `https://192.168.1.237:44822` param `Header User-Agent`
  - GET `https://192.168.1.237:44822/` param `Header User-Agent`

### api-destroy

- Low `100000` A Server Error response code was returned by the server: 2 instances (not a finding: the fixture node `zapnode` has no agent connected (it exists so node-bound paths resolve): the controller answers 502 `node_unreachable` for it, as its node proxy does for any offline node)
  - POST `https://192.168.1.237:44822/api/v1/replication/promote` evidence `502`
  - POST `https://192.168.1.237:44822/api/v1/replication/remove` evidence `502`
- Low `2` Private IP Disclosure: 1 instances (not a finding: the panel shows its own server's interfaces, containers and networks to the signed-in administrator)
  - DELETE `https://192.168.1.237:44822/api/v1/panel/access/pending` evidence `192.168.1.241`
- Low `10096` Timestamp Disclosure - Unix: 1 instances (not a finding: metrics, jobs and logs carry Unix times by design; only signed-in callers get them)
  - DELETE `https://192.168.1.237:44822/api/v1/vulns/data?dry_run=true` evidence `2000585956`
- Low `100001` Unexpected Content-Type was returned: 1 instances (not a finding: the API scan also requests the server root, which is the panel's HTML page, not an API path)
  - GET `https://192.168.1.237:44822` evidence `text/html`
- Informational `100000` A Client Error response code was returned by the server: 734 instances (not a finding: 4xx answers to the scanner's own requests: unknown paths, no session or scope, invalid bodies, objects an earlier probe deleted)
  - DELETE `https://192.168.1.237:44822/api/v1/account/devices/01a2603a-1ace-7857-ba72-7022097b7616/` evidence `404`
  - DELETE `https://192.168.1.237:44822/api/v1/account/passkeys/01a26039-df86-789c-ac14-72305b7a3f45/` evidence `404`
  - DELETE `https://192.168.1.237:44822/api/v1/account/session-timeouts/` evidence `404`
- Informational `10111` Authentication Request Identified: 1 instances (not a finding: detection only: sign-in, first setup and the standby seed (the primary's admin login) carry a user name and password)
  - POST `https://192.168.1.237:44822/api/v1/postgres/01a26033-8384-776b-ada6-e301c8e3cd3c/standby/seed` param `user` evidence `password`
- Informational `10015` Re-examine Cache-control Directives: 5 instances (not a finding: ZAP wants `no-store, no-cache, must-revalidate` on every text answer: API answers send `no-store`, which keeps them out of every cache on its own; the UI page sends `no-cache` so a new build loads at once and carries no data (that comes from the API); the web manifest is public)
  - DELETE `https://192.168.1.237:44822/api/v1/account/session-timeouts` param `cache-control` evidence `no-store`
  - DELETE `https://192.168.1.237:44822/api/v1/apps/01a26034-b64c-7bdf-a2c3-891ce1065afc?site=true&force=true&volumes=true` param `cache-control` evidence `no-store`
  - DELETE `https://192.168.1.237:44822/api/v1/files/trash` param `cache-control` evidence `no-store`
