# Ingrest

A server panel in one binary with a web UI. It runs sites on nginx, Docker containers, PostgreSQL, backups and the
firewall on Debian or Ubuntu, scans what is running for vulnerabilities and keeps the server updated by your rules.

[Website](https://ingrest.com) · [Docs](https://ingrest.com/docs/) · [Screens](https://ingrest.com/docs/about/screens/) ·
[Releases](https://github.com/ingrest-dev/ingrest/releases) · [Security](SECURITY.md)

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

## Security

Report vulnerabilities privately, see [SECURITY.md](SECURITY.md).

## License

[AGPL-3.0-only](LICENSE).
