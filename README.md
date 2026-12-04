# Ingrest

A server panel in one binary with a web UI. It runs sites on nginx, Docker containers, PostgreSQL, backups and the
firewall on Debian or Ubuntu, scans what is running for vulnerabilities and keeps the server updated by your rules.

[Website](https://ingrest.com) · [Docs](https://ingrest.com/docs/) · [Screens](https://ingrest.com/docs/about/screens/) ·
[Releases](https://github.com/ingrest-dev/ingrest/releases) · [Security](SECURITY.md)

[![CI](https://img.shields.io/github/actions/workflow/status/ingrest-dev/ingrest/ci.yml?branch=main&event=push&style=for-the-badge&label=CI)](https://github.com/ingrest-dev/ingrest/actions/workflows/ci.yml?query=branch%3Amain+event%3Apush)
[![Release](https://img.shields.io/github/v/release/ingrest-dev/ingrest?style=for-the-badge&label=release&color=2f6feb)](https://github.com/ingrest-dev/ingrest/releases/latest)
[![License](https://img.shields.io/badge/license-AGPL--3.0-blue?style=for-the-badge)](LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/ingrest-dev/ingrest?style=for-the-badge&logo=go&logoColor=white&label=Go&color=00add8)](go.mod)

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
uninstall: [Install](https://ingrest.com/docs/start/install/).

## Security

A server panel runs as root, so access to it is access to the server. What guards each way in (browser, API, MCP,
terminal, other servers), how the web server is confined and how updates are verified:
[Security model](https://ingrest.com/docs/about/security-model/).

Report vulnerabilities privately, see [SECURITY.md](SECURITY.md).

## How it is built

Ingrest is written by one author with Claude. About 2,700 commits were made in a private repository; the public
history starts at 0.2.0.

- Every change lands with tests; fixes replay edit sequences from the UI and check invariants after each step.
- 2,700 Go tests and 22 fuzz targets; about 950 web unit and browser tests.
- 120 scenario tests on disposable VMs before each release: install, update and rollback, firewall, multi-node,
  backups and restores, the web server under AppArmor, browser flows on a real panel.
- A security review of every area before the public release; CodeQL on every change, dependency scans every 6 hours.

## What it manages

- Sites: reverse proxy, static files, redirects, TCP/UDP streams on an nginx edge with Lua; ACME certificates.
- Shield: WAF, rate limits, proof-of-work challenge, trusted bots, rules by IP, country and ASN.
- Firewall on nftables, port forwards, fail2ban; outbound DNS and connection control.
- Apps: git deploy with Railpack or Compose, Docker and rootless Docker containers, an app library.
- PostgreSQL: managed instances, pooler, point-in-time recovery, replicas.
- Backups with restic, rclone and WAL-G, with restore checks.
- Vulnerability scans of containers, sites and the host (Trivy), runtime security (Tetragon).
- Updates of the OS, Docker, nginx, PostgreSQL, containers and the panel, per-area rules.
- Metrics, logs, alerts to Telegram, email, webhooks and other channels; audit log with a hash chain.
- Several servers from one panel; REST API and MCP server.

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

Go 1.27 and bun 1.4.

```sh
make web build    # bin/ingrest with the UI embedded
make test
make lint
```

## License

[AGPL-3.0-only](LICENSE).
