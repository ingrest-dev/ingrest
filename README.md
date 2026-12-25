<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screens/banner-dark.png">
    <img alt="Ingrest" src="docs/screens/banner-light.png" width="100%">
  </picture>
</h1>

<p align="center">
  <a href="README.md">English</a> |
  <a href="README.ru.md">Русский</a>
</p>

A self-hosted server panel for Debian and Ubuntu that keeps the server patched. It scans what actually runs for
vulnerabilities and updates the OS, nginx, PostgreSQL, containers and itself by your rules, with health checks and
rollback for all but OS packages. It also runs sites, Docker apps, PostgreSQL, backups and the firewall. One Go binary
with a web UI.

[Website](https://ingrest.com) · [Docs](https://ingrest.com/docs/) · [Screens](https://ingrest.com/docs/about/screens/) ·
[Releases](https://github.com/ingrest-dev/ingrest/releases) · [Security](SECURITY.md)

[![CI](https://img.shields.io/github/actions/workflow/status/ingrest-dev/ingrest/ci.yml?branch=main&event=push&style=for-the-badge&label=CI)](https://github.com/ingrest-dev/ingrest/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![Release](https://img.shields.io/github/v/release/ingrest-dev/ingrest?style=for-the-badge&label=release&color=2f6feb)](https://github.com/ingrest-dev/ingrest/releases/latest)
[![License](https://img.shields.io/badge/license-AGPL--3.0-blue?style=for-the-badge)](LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/ingrest-dev/ingrest?style=for-the-badge&logo=go&logoColor=white&label=Go&color=00add8)](go.mod)
[![OpenSSF Scorecard](https://img.shields.io/ossf-scorecard/github.com/ingrest-dev/ingrest?style=for-the-badge&label=openssf%20scorecard)](https://scorecard.dev/viewer/?uri=github.com/ingrest-dev/ingrest)
[![OpenSSF Best Practices](https://img.shields.io/cii/level/18285?style=for-the-badge&label=openssf%20best%20practices)](https://www.bestpractices.dev/projects/18285)
[![As seen on Open Source Alternatives](https://www.opensourcealternatives.to/badge-osa.svg)](https://www.opensourcealternatives.to)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screens/dashboard-dark.png">
  <img alt="Dashboard" src="docs/screens/dashboard-light.png">
</picture>

## Install

Debian 12 or 13, Ubuntu 24.04 or 26.04, amd64 or arm64, systemd and root access.

```sh
curl -fsSL https://github.com/ingrest-dev/ingrest/releases/latest/download/install.sh | sudo sh
```

The installer prints one-time links for creating the administrator. Options, what the installer changes and how to
uninstall: [Install](https://ingrest.com/docs/start/install/). It checks the minisign signature of the release
before the checksum. On a new server it upgrades system packages first (`INGREST_UPGRADE=0` skips that); run again
over an installed panel, it leaves them as they are.

## Why it exists

I wrote Ingrest for my own servers. Since I moved them to it, I worry about them a lot less: I see who scans them and
what gets blocked, I get site traffic from the server logs without any JS on the sites, and I set the nftables
firewall by hand and trust it: a change that cuts my access comes back on its own unless I confirm it. The web server
runs in its own locked-down container, so a hole in nginx should not become a hole in the server.

It runs my servers now. I depend on it every day, so I will keep maintaining it whether or not it gets popular.

## Status

The public history starts at 0.2.0 (December 3, 2026); about
2,700 commits were made in a private repository before that. I maintain it alone and write it with Claude.

It is built so that the panel cannot take the server down with it:

- **The panel is not in the data path.** Sites are served by the nginx edge (its own container and systemd units),
  apps and PostgreSQL run as Docker containers, and firewall rules, once you turn the firewall on, stay loaded in
  nftables and come back at boot. If the panel crashes or is stopped, they keep running; a VM test kills the panel
  and checks that the site still serves ([`TestPanelCrash`](test/vm/failure_test.go)). While it is down,
  certificate renewal, scheduled backups, WAL archiving, alerts and updates wait for it.
- **Nothing is locked in.** Backups are restic repositories and WAL-G archives; the Backups page exports their keys
  for the stock `restic` and `wal-g` tools. Site configs are plain nginx files in `/opt/ingrest/edge/conf/current/`,
  stacks are `compose.yml` files in `/srv/stacks/`. `ingrest uninstall --keep-web` removes the panel and leaves the
  web server serving your sites.
- **After install, nothing updates without your rule.** Every area defaults to notify, panel updates included.

| Risk | What limits it | What you do |
| --- | --- | --- |
| One maintainer, a young public history | The panel is not in the data path and nothing is locked in (above). No account, licence check or telemetry; it does not need ingrest.com to run. | Read the way out below. |
| No external audit yet | 135 VM scenario tests before each release, an authorization contract test over every API operation, internal security reviews of the whole code by several AI reviewers ([docs/security-review.md](docs/security-review.md)), dynamic scans of a live panel with no open findings ([docs/dast](docs/dast/README.md)). | Reach the panel only over a private network (Tailscale, NetBird or WireGuard). |
| A bad update | Nothing updates without your rule; the panel, nginx, PostgreSQL and containers update with health checks and rollback. OS packages and Docker Engine have no rollback. | Keep updates on notify until you have seen a few. |
| Runs as root | After install the panel listens on two random ports, the UI behind a random path. The firewall, other servers, runtime security and vulnerability scans stay off until you turn them on. nginx runs in its own container under AppArmor. | Turn on only what you use. |

If I stop maintaining it, nothing switches off. Release manifests do not expire: without new releases the panel keeps
running the version you have. The way out stays the same: `ingrest uninstall --keep-web` keeps the sites serving from
the same nginx container (the firewall and certificate renewal go with the panel), apps stay compose projects, backups
open with the stock `restic` and `wal-g`. The code is AGPL-3.0.

A good fit now: servers you run yourself, from a VPS with a few sites to a small fleet. Not yet a fit: a contract
that needs a vendor SLA or an external audit, or a team that needs several admin accounts (the panel has one
administrator plus scoped API tokens).

## Security

A server panel runs as root, so access to it is access to the server. What guards each way in (browser, API, MCP,
terminal, other servers), how the web server is confined and how updates are verified:
[Security model](https://ingrest.com/docs/about/security-model/).

What a break-in reaches:

| Broken part | What it gets | What it does not get |
| --- | --- | --- |
| nginx (a request handler) | Its process in the `ingrest-edge` container, the host network, the document roots of the sites, logs and cache. | Starting any program (AppArmor), TLS private keys (only the nginx master reads them), hidden files such as `.env` and `.git`, a writable root filesystem, capabilities beyond the six nginx needs (nine with the QUIC eBPF option: BPF, NET_ADMIN, PERFMON), the Docker socket. |
| An app deployed from git | Its containers, its volumes, its networks. | Privileged mode, host namespaces, added capabilities and devices, host paths, the Docker socket, macvlan and ipvlan networks: the deploy refuses them unless you switch on host access for a repository you trust. Volumes and networks outside the app, such as those of a database: the deploy refuses any you have not allowed by name. Previews get neither. |
| Another server joined to this panel | Its own server. | Calls to this panel: only the panel opens requests over the tunnel; replies from the node are filtered. |
| The panel | The server: it runs as root. | Little, so it is hard to reach: keep the UI on a private network. Risky actions ask for the password again (sudo); API tokens carry scopes. |

Runtime security (Tetragon, off until you turn it on) reports nginx starting a program, kernel module and eBPF
program loads, kexec, web shells, writes to site code and persistence. It reports; it does not block.

In LXC or OpenVZ containers the edge runs without its AppArmor profile and runtime security has no kernel of its own
to watch: use a VM or a dedicated server for the full model.

Report vulnerabilities privately, see [SECURITY.md](SECURITY.md).

What leaves the server: no telemetry, no account, no licence check. On its own the panel only fetches: the signed
release channels from GitHub every hour, the GeoIP database, and the latest Docker version. Release channel requests carry the
User-Agent `ingrest/<version>`; none of them carries anything about your server. Vulnerability scanning, the WAF rule set and
certificates fetch more once you turn them on: [Security model](https://ingrest.com/docs/about/security-model/).

## Verify a release

The panel checks every update against a signed manifest on its own. To check a download by hand:

```sh
base=https://github.com/ingrest-dev/ingrest/releases/latest/download
curl -fsSLO "$base/checksums.txt" -O "$base/checksums.txt.minisig" -O "$base/ingrest_linux_amd64"
minisign -Vm checksums.txt -P RWRjzrUpILsuewiyHaOtSk94R2TK6TLOkvbnmSQVxRaYQhlhztqQq10f
sha256sum -c --ignore-missing checksums.txt
```

The installer runs the same check with `openssl`, so `minisign` is not needed on the server:
[`scripts/install.sh`](scripts/install.sh).

## How it is tested

- About 3,300 Go tests run with the race detector on every change, plus 22 fuzz targets and property tests; about 900 web
  unit and browser test cases. Fixes replay edit sequences from the UI and check invariants after each step.
- 135 scenario tests on disposable VMs ([`test/vm`](test/vm), `make vmtest`) before each release: install, upgrade, panel
  self-update and the rollback of a release that never starts, reboot, chaos (panel killed, Docker down, disk full,
  a crash during deploy or backup), backup restore on a fresh VM, multi-node, replicas, the WAF, the web server under
  AppArmor, browser flows on a real panel.
- Supply chain: images are pinned by digest and tools by a per-arch checksum
  ([`internal/components/channel.go`](internal/components/channel.go) rejects anything else), the release channel
  is signed with minisign, and a panel update is verified before it is installed.
- An authorization contract test runs every API operation with wrong, narrow and exact rights; mutation testing
  of auth, server, firewall and multi-node code. Details and coverage numbers: [docs/testing.md](docs/testing.md).
- Several AI reviewers (Claude, CodeRabbit, DeepSeek) went through the whole code, area by area; the latest full
  passes found no high or critical issues. These reviews are internal, not an independent audit:
  [docs/security-review.md](docs/security-review.md). CodeQL on every change, dependency scans every 6 hours.
- Dynamic scans of a live panel and its sites (release 0.2.1, December 2026): OWASP ZAP over every API operation with four kinds of
  credentials and through the UI, nuclei and a leak probe against Laravel, WordPress and SPA sites with Shield off and
  on, over HTTP and HTTPS. Every alert, informational ones included, is fixed or has a written reason:
  [docs/dast](docs/dast/README.md).
- Web server benchmark (December 2026): every Ingrest setting against a hand-tuned nginx from the same image on
  the same 2 vCPU VM, from sites as created to Shield and the WAF, with scripts to rerun it:
  [docs/bench](docs/bench/README.md).

## Check it yourself

These run in under a minute with Go 1.27 after `go mod download`, no VMs needed:

```sh
# every API operation and MCP tool with no, wrong, narrow and exact rights
go test ./internal/app -run 'TestEveryOperationKeepsItsAuthContract|TestEveryMCPToolNeedsTheRightsOfItsOperation'
# the installer refuses a tampered checksum file, a foreign key and an edited signature
go test ./cmd/release -run TestInstaller
# random sequences of firewall edits; the loaded ruleset must equal a fresh render after each step
go test ./internal/firewall -run TestFirewallRandomEdits
```

## What it manages

- Sites: reverse proxy, static files, redirects, TCP/UDP streams on an nginx edge with Lua; ACME certificates.
- Shield: WAF, rate limits, proof-of-work challenge, trusted bots, rules by IP, country and ASN.
- Firewall on nftables, port forwards, fail2ban; outbound DNS and connection control.
- Apps: git deploy with Railpack or Compose, Docker and rootless Docker containers, an app library.
- PostgreSQL: managed instances, pooler, point-in-time recovery, replicas.
- Backups with restic, rclone and WAL-G, with restore checks.
- Vulnerability scans of containers, sites and the host (Trivy).
- Runtime security (Tetragon): reports kernel module and eBPF program loads, nginx starting programs, web shells.
- Updates of the OS, Docker, nginx, PostgreSQL, containers and the panel, per-area rules.
- Metrics, logs, alerts to Telegram, email, webhooks and other channels; audit log with a hash chain.
- Several servers from one panel; REST API and MCP server.
- Agent skills to install and run it from Claude Code, Codex and other agents:
  [ingrest-dev/skills](https://github.com/ingrest-dev/skills), also on [skills.sh](https://skills.sh/ingrest-dev/skills).

<table>
  <tr>
    <td>
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="docs/screens/sites-dark.png">
        <img alt="Sites" src="docs/screens/sites-light.png">
      </picture>
    </td>
    <td>
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="docs/screens/vulns-dark.png">
        <img alt="Vulnerabilities" src="docs/screens/vulns-light.png">
      </picture>
    </td>
  </tr>
</table>

## Build

Go 1.27 and bun 1.5.

```sh
make web build    # bin/ingrest with the UI embedded
make test
make lint
```

## License

[AGPL-3.0-only](LICENSE).
