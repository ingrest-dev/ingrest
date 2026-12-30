# API compatibility with older nodes

The controller and its UI must work with a node one API level behind (`agent.APILevel`, `internal/agent/compat.go`).
`make apicheck`, part of `make lint` and CI, compares `docs/openapi.json` with `APICHECK_BASE` from the Makefile:
the first release of the previous level. The check runs backwards, as a client of this API talking to that release.

Every change it reports either keeps the old shape working on the node, or is listed here with how the controller copes.
oasdiff reads this file with `--err-ignore`: a line holds the method and path, then the change as oasdiff words it.

When `agent.APILevel` goes up, move `APICHECK_BASE` to the first release of the level now behind, and drop the entries
and adapters of the level that fell out of support.

## Adapted in web/src/api/compat.ts

- DELETE /panel/access/pending removed the required property `host_interfaces/items/addresses` from the response with the `200` status
- DELETE /panel/access/pending the response property `host_interfaces/items/kind` became optional for the status `200`
- GET /mesh removed the required property `interfaces/items/addresses/items/address` from the response with the `200` status
- GET /mesh removed the required property `interfaces/items/addresses/items/family` from the response with the `200` status
- GET /mesh the `interfaces/items/addresses/items` response's property `type` changed from `object` to `string` for status `200`
- GET /panel/access removed the required property `host_interfaces/items/addresses` from the response with the `200` status
- GET /panel/access the response property `host_interfaces/items/kind` became optional for the status `200`
- GET /ssh added the new `inet6` enum value to the `pending/address_family` response property for the response status `200`
- GET /ssh added the new `inet6` enum value to the `pending/previous_family` response property for the response status `200`
- GET /ssh added the new `inet` enum value to the `pending/address_family` response property for the response status `200`
- GET /ssh added the new `inet` enum value to the `pending/previous_family` response property for the response status `200`
- GET /ssh removed the required property `interfaces` from the response with the `200` status
- GET /system/interfaces API path removed without deprecation
- POST /panel/access/confirm removed the required property `host_interfaces/items/addresses` from the response with the `200` status
- POST /panel/access/confirm the response property `host_interfaces/items/kind` became optional for the status `200`
- POST /ssh/confirm added the new `inet6` enum value to the `pending/address_family` response property for the response status `200`
- POST /ssh/confirm added the new `inet6` enum value to the `pending/previous_family` response property for the response status `200`
- POST /ssh/confirm added the new `inet` enum value to the `pending/address_family` response property for the response status `200`
- POST /ssh/confirm added the new `inet` enum value to the `pending/previous_family` response property for the response status `200`
- POST /ssh/confirm removed the required property `interfaces` from the response with the `200` status
- POST /ssh/revert added the new `inet6` enum value to the `pending/address_family` response property for the response status `200`
- POST /ssh/revert added the new `inet6` enum value to the `pending/previous_family` response property for the response status `200`
- POST /ssh/revert added the new `inet` enum value to the `pending/address_family` response property for the response status `200`
- POST /ssh/revert added the new `inet` enum value to the `pending/previous_family` response property for the response status `200`
- POST /ssh/revert removed the required property `interfaces` from the response with the `200` status
- PUT /panel/access removed the enum value `any` of the request property `listen/family`
- PUT /panel/access removed the enum value `any` of the request property `public/family`
- PUT /panel/access removed the request property `public/interfaces`
- PUT /panel/access removed the required property `host_interfaces/items/addresses` from the response with the `200` status
- PUT /panel/access the response property `host_interfaces/items/kind` became optional for the status `200`
- PUT /ssh added the new `inet6` enum value to the `pending/address_family` response property for the response status `200`
- PUT /ssh added the new `inet6` enum value to the `pending/previous_family` response property for the response status `200`
- PUT /ssh added the new `inet` enum value to the `pending/address_family` response property for the response status `200`
- PUT /ssh added the new `inet` enum value to the `pending/previous_family` response property for the response status `200`
- PUT /ssh removed the enum value `ipv4` of the request property `address_family`
- PUT /ssh removed the enum value `ipv6` of the request property `address_family`
- PUT /ssh removed the required property `interfaces` from the response with the `200` status
- PUT /vulns/sources removed the request property `disabled`
- DELETE /panel/access/pending added the required property `host_interfaces/items/addrs` to the response with the `200` status
- GET /mesh widened 'additionalProperties' of the `interfaces/items/addresses/items` response property from `false` to `true` for the status `200`
- GET /panel/access added the required property `host_interfaces/items/addrs` to the response with the `200` status
- GET /ssh added the required property `addresses` to the response with the `200` status
- POST /panel/access/confirm added the required property `host_interfaces/items/addrs` to the response with the `200` status
- POST /ssh/confirm added the required property `addresses` to the response with the `200` status
- POST /ssh/revert added the required property `addresses` to the response with the `200` status
- PUT /panel/access added the required property `host_interfaces/items/addrs` to the response with the `200` status
- PUT /ssh added the required property `addresses` to the response with the `200` status

## Left out by the UI

Older nodes still recommend HTTP/3 for a site; `SiteRecommendations.tsx` shows only the recommendations it has a text for.

- GET /sites/{id}/recommendations added the new `http3` enum value to the `hidden/items/fix` response property for the response status `200` (shared schema: `SiteRecommendation`, also at `items/items/fix`)
- GET /sites/{id}/recommendations added the new `http3` enum value to the `hidden/items/key` response property for the response status `200` (shared schema: `SiteRecommendation`, also at `items/items/key`)

## Missing on older nodes

The node shows as older in the UI; these calls fail there until it is updated.

- DELETE /shield/edge-bans/{id} API path removed without deprecation
- DELETE /vulns/data API path removed without deprecation
- GET /vulns/summary API path removed without deprecation
- PATCH /sites/{id} API removed without deprecation
- GET /shield/edge-bans API path removed without deprecation
- GET /system/external-address API path removed without deprecation
- PUT /system/external-address API path removed without deprecation
- POST /alerts/rules/channels API path removed without deprecation
- GET /backups/exports/{kind} API path removed without deprecation
- PUT /backups/exports/{kind}/saved API path removed without deprecation
- DELETE /backups/restore-hold API path removed without deprecation
- DELETE /backups/restore-failed API path removed without deprecation
- DELETE /backups/panel-restore API path removed without deprecation
- GET /backups/panel-restore API path removed without deprecation
- POST /backups/panel-restore/apply API path removed without deprecation
- POST /backups/panel-restore/inspect API path removed without deprecation
- POST /backups/panel-restore/stage API path removed without deprecation
- POST /backups/sets/{id}/restore/plan API path removed without deprecation
- GET /backups/sets/{id}/snapshots/{snapshot}/files API path removed without deprecation
- GET /backups/restore-copies API path removed without deprecation
- DELETE /backups/restore-copies/{id} API path removed without deprecation
- POST /backups/sets/{id}/panel-restore API path removed without deprecation
- POST /backups/foreign/contents API path removed without deprecation
- POST /backups/foreign/files API path removed without deprecation
- POST /backups/foreign/plan API path removed without deprecation
- POST /backups/foreign/restore API path removed without deprecation
- POST /backups/migrate/import API path removed without deprecation
- POST /backups/migrate/inventory API path removed without deprecation
- GET /backups/device/sources API path removed without deprecation
- POST /backups/device API path removed without deprecation
- GET /backups/device/{id} API path removed without deprecation
- PUT /backups/device/{id} API path removed without deprecation
- DELETE /backups/device/{id} API path removed without deprecation
- POST /backups/device/{id}/run API path removed without deprecation
- GET /backups/device-offers API path removed without deprecation
- POST /backups/device-offers API path removed without deprecation
- DELETE /backups/device-offers/{id} API path removed without deprecation
- GET /metrics/processes API path removed without deprecation
- POST /backups/safety/{snapshot}/restore the request property `volume` became required
- POST /alerts/rules/preview removed the enum value `controller_outdated` of the request property `kind`
- POST /alerts/rules removed the enum value `controller_outdated` of the request property `kind`
- PUT /alerts/rules/{id} removed the enum value `controller_outdated` of the request property `kind`
- POST /alerts/rules/preview removed the enum value `new_asn` of the request property `params/mode`
- POST /alerts/rules/preview removed the enum value `token_new_ip` of the request property `kind`
- POST /alerts/rules removed the enum value `new_asn` of the request property `params/mode`
- POST /alerts/rules removed the enum value `token_new_ip` of the request property `kind`
- PUT /alerts/rules/{id} removed the enum value `new_asn` of the request property `params/mode`
- PUT /alerts/rules/{id} removed the enum value `token_new_ip` of the request property `kind`
- POST /alerts/rules/preview removed the enum value `dev_settings` of the request property `kind`
- POST /alerts/rules removed the enum value `dev_settings` of the request property `kind`
- PUT /alerts/rules/{id} removed the enum value `dev_settings` of the request property `kind`
- POST /sites the `spec/raw` request property's maxLength was decreased to `16384`
- PUT /sites/{id} the `spec/raw` request property's maxLength was decreased to `16384`
- POST /backups/sets the request property `spec/keep/daily` became required
- POST /backups/sets the request property `spec/keep/hourly` became required
- POST /backups/sets the request property `spec/keep/monthly` became required
- POST /backups/sets the request property `spec/keep/weekly` became required
- POST /backups/sets the request property `spec/keep/yearly` became required
- PUT /backups/sets/{id} the request property `spec/keep/daily` became required
- PUT /backups/sets/{id} the request property `spec/keep/hourly` became required
- PUT /backups/sets/{id} the request property `spec/keep/monthly` became required
- PUT /backups/sets/{id} the request property `spec/keep/weekly` became required
- PUT /backups/sets/{id} the request property `spec/keep/yearly` became required

## Sent only when chosen

Options added since that release. The UI leaves them out until the user picks them, so an older node refuses only the call
that uses one; the rule preview sends conditions and sites alone.

- POST /apps removed the request property `spec/run/external_networks`
- POST /apps removed the request property `spec/run/external_volumes`
- POST /backups/safety/{snapshot}/restore removed the request property `item`
- POST /backups/sets/{id}/restore removed the request property `accept_unsigned`
- POST /backups/sets/{id}/restore removed the request property `subpaths`
- POST /files/mkdir removed the request property `parents`
- POST /postgres/{id}/databases/{database}/execute removed the request property `superuser`
- POST /shield/rules/preview removed the request property `action`
- POST /shield/rules/preview removed the request property `ban`
- POST /shield/rules/preview removed the request property `disabled`
- POST /shield/rules/preview removed the request property `limit`
- POST /shield/rules/preview removed the request property `log_only`
- POST /shield/rules/preview removed the request property `name`
- POST /sites removed the request property `spec/logs/skip_static`
- POST /sites removed the request property `spec/static/front_controller`
- PUT /apps/{id} removed the request property `spec/run/external_networks`
- PUT /apps/{id} removed the request property `spec/run/external_volumes`
- PUT /firewall removed the request property `asn_block`
- PUT /sites/{id} removed the request property `spec/logs/skip_static`
- PUT /sites/{id} removed the request property `spec/static/front_controller`

## Ignored by older nodes

An operation without a body there skips the request body: the call works as before, without the new check.

- POST /sites/{id}/generator-update removed the request body

## Not forwarded

`/account`, `/agent`, `/auth`, `/mcp`, `/oauth`, `/pair`, `/replication`, `/summary` and `/tokens` are controller-only: they are never sent to a node, so the node's own UI serves them.

- GET /auth/status added the optional property `csrf_token` to the response with the `200` status
- POST /replication/promote removed the request property `primary_node`
- POST /account/download-link API path removed without deprecation
- GET /agent removed the required property `controllers/items/outdated` from the response with the `200` status
- POST /agent/controllers removed the required property `outdated` from the response with the `200` status
- GET /mcp/calls API path removed without deprecation
- GET /mcp/approvals removed the required property `items/items/kind` from the response with the `200` status
- POST /mcp/approvals/{id}/approve removed the required property `kind` from the response with the `200` status
- POST /mcp/approvals/{id}/reject removed the required property `kind` from the response with the `200` status
- POST /mcp/approvals/{id}/window API path removed without deprecation
- GET /mcp/windows API path removed without deprecation
- PUT /mcp/windows/{id} API path removed without deprecation
- DELETE /mcp/windows/{id} API path removed without deprecation
- PUT /mcp/settings removed the request property `window`
- GET /oauth/grants removed the required property `items/items/blocked_sources` from the response with the `200` status
- GET /oauth/grants removed the required property `items/items/sources` from the response with the `200` status
- PUT /oauth/grants/{id} API removed without deprecation
- GET /tokens removed the required property `items/items/blocked_sources` from the response with the `200` status
- GET /tokens removed the required property `items/items/sources` from the response with the `200` status
- POST /tokens removed the required property `item/blocked_sources` from the response with the `201` status
- POST /tokens removed the required property `item/sources` from the response with the `201` status
- POST /tokens removed the request property `blocked_sources`
- POST /tokens removed the request property `sources`
- GET /tokens/{id} removed the required property `blocked_sources` from the response with the `200` status
- GET /tokens/{id} removed the required property `sources` from the response with the `200` status
- PUT /tokens/{id} removed the required property `blocked_sources` from the response with the `200` status
- PUT /tokens/{id} removed the required property `sources` from the response with the `200` status
- PUT /tokens/{id} removed the request property `blocked_sources`
- PUT /tokens/{id} removed the request property `sources`
- POST /tokens the `allowed_cidrs` request property's maxItems was decreased to `50`
- PUT /tokens/{id} the `allowed_cidrs` request property's maxItems was decreased to `50`
- GET /summary API path removed without deprecation
- POST /pair API path removed without deprecation
- POST /pair/codes API path removed without deprecation
- GET /pair/codes/{id} API path removed without deprecation
- DELETE /pair/codes/{id} API path removed without deprecation

## Spec only: older nodes already send these media types

Streamed downloads declare their media types since `api.Op.Produces`; the handlers set the same `Content-Type` before.

- GET /audit/export removed the media type `application/jsonl` for the response with the status `200`
- GET /audit/export removed the media type `text/csv` for the response with the status `200`
- GET /backups/keys removed the media type `text/plain` for the response with the status `200`
- GET /backups/sets/{id}/snapshots/{snapshot}/download removed the media type `application/octet-stream` for the response with the status `200`
- GET /backups/storage-access removed the media type `text/plain` for the response with the status `200`
- GET /files/download removed the media type `application/octet-stream` for the response with the status `200`
- GET /logs/download removed the media type `text/plain` for the response with the status `200`
- GET /metrics/prometheus removed the media type `text/plain` for the response with the status `200`
- GET /postgres/dumps/{dump}/download removed the media type `application/octet-stream` for the response with the status `200`
