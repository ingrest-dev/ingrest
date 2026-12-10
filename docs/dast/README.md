# Dynamic scans (DAST)

Scanners run against a live panel and the sites it serves, on two disposable VMs: one runs the panel, the other the
scanners. Last run: **December 10, 2026**, release `0.2.1`, the published binary (Debian 13, kernel 6.12, Docker 29.10, web
server nginx 1.31.10). Full reports: [2026-12-10/](2026-12-10/).

**Rule:** a run passes only when every alert and every finding, informational ones included, is either fixed or has a
written reason why it is not a finding. The reasons are in the reports next to each alert, with the request that
raised it. A reason that stops matching (another value, another path) fails the run.

## Results

| Scan | Target | Requests | Open |
| --- | --- | ---: | ---: |
| [OWASP ZAP](2026-12-10/zap.md) | the panel: every API operation with four kinds of credentials, the signed-in UI | 288,843 | 0 |
| [ZAP, MCP](#mcp) | the MCP server's 506 tools with a read-only and a write token | | 0 |
| [nuclei](2026-12-10/nuclei.md) | Laravel and SPA sites on the web server, Shield off, on, WAF, HTTPS | 296,351 | 0 |
| [nuclei, WordPress](2026-12-10/wordpress.md) | a WordPress site on the web server, Shield off, on, WAF | 55,582 | 0 |
| [Leak probe](2026-12-10/leaks.md) | secret, agent and source files in site folders | 30,273 | 0 |

Who may call what is checked on every change, apart from these scans, by a contract test
([`contract_test.go`](../../internal/app/contract_test.go)): every API operation is called with no credentials, an
unrelated scope, the read scope on a write, no sudo and a session without a CSRF token; every MCP tool is offered only
with the rights of its operation.

## What runs

### ZAP

[ZAP 2.17.1](https://www.zaproxy.org/) (image pinned by digest), packaged scans. The API passes import the panel's
OpenAPI description ([`docs/openapi.json`](../openapi.json)), so every operation is requested, with bodies built from
its schema and real objects in its path: a site, a container, a PostgreSQL instance, a backup set with a snapshot, a
deployed app, an OAuth client and others are created first.

| Pass | Credentials | Operations reached |
| --- | --- | --- |
| api-anon | none | 3 of 589; the rest refuse |
| api-read | token with read scopes | 204 of 589; the rest refuse |
| api-write | token with write scopes, no sudo | 276 of 580; the rest refuse with `sudo` or `interactive session` |
| api-session | signed-in session with sudo, all but destructive operations | 368 of 375 |
| ui-session | the same session, the UI crawled by a browser (ajax spider) | |
| api-destroy | the same session, destructive operations and deletes, run last | 192 of 192 |

The 7 operations api-session does not reach are sign-in steps (password, TOTP, recovery code, passkey): every probe is
refused because it needs a secret the scanner does not hold. 22 operations are left out because they would end the
scan itself (log out, change the admin password, reboot the host, move the panel port); each is listed with its reason
in the report.

The panel's request limits and sign-in lockout are off for the scanner's address
(`dev.rate_limit_exempt`), otherwise most answers would be 429. Both limits have their own tests.

### MCP

Every MCP tool except `mcp_whoami` and `mcp_get_plan`, which show the connection's own rights and plans, is an API
operation called through the same scope, sudo and audit checks. MCP needs a token; destructive tools also need the
separate `mcp:destructive` scope, without it they only preview with `dry_run` or stay hidden.

With a read-only token the MCP server shows 197 of 506 tools; the other 309 are refused when called by name. With a
write token without the destructive scope it shows 287: the 14 destructive tools among them only preview with
`dry_run` and refuse to run, and the other 219 are refused when called.

### nuclei

[nuclei 3.11.1](https://github.com/projectdiscovery/nuclei) (binary checked by sha256), templates v10.5.4 (tarball
checked by sha256): every `http/` template except fuzzing, OSINT, credential stuffing and the dos, fuzz and intrusive
tags; 400 requests a second, no interactsh. Targets, each with its web root on the project folder, the way a wrong
root exposes a whole project:

- Laravel 13 (`APP_DEBUG=true`) on PHP-FPM, three layouts: root on the project, root on `public/`, a raw
  `try_files` front controller;
- an SPA project tree with secrets and agent files;
- WordPress 7.1 with MariaDB, pretty permalinks, bait files of backup plugins, editors and agents.

Each set runs in modes: Shield off; Shield presets on with a browser User-Agent (the scanner gets banned within
seconds); the WAF (ModSecurity with OWASP CRS 4.30) in block mode; and for the Laravel and SPA sites once more over
HTTPS with HSTS, adding the `ssl/` templates. That pass found only TLS 1.2 and 1.3 offered, no weak ciphers, HSTS on
every site, and the app's cookies marked `Secure`. Its certificate is self-signed, as the test domains have no public
DNS for ACME.

### Leak probe

Our own probe: secret and source files (`.env`, `.git/`, `auth.json`, logs, sessions, an SQLite database, backups and
dumps, PHP source) and 43 AI agent files (`CLAUDE.md`, `AGENTS.md`, `.cursor/`, `.claude/` and others) planted in site
folders, each requested with 50 path variants (encodings, case,
dot segments, trailing characters) plus the absolute form, over raw HTTP/1.1 so no client normalizes the path.
Six sites: static sites with the root on a Laravel and an SPA project and on an SPA's `dist/`, two reverse proxies
to a backend that serves any file (one decodes the path once, one twice), and a PHP-FPM site. A file counts as
leaked when its content comes back. Run with the defaults and again with the dotfiles group of the hidden list off.

## Run it yourself

The scans are Go tests behind the `dast` build tag: [`zap_test.go`](../../test/vm/zap_test.go),
[`nuclei_test.go`](../../test/vm/nuclei_test.go), [`wordpress_test.go`](../../test/vm/wordpress_test.go),
[`leaks_test.go`](../../test/vm/leaks_test.go). They need two disposable Debian 13 VMs reachable as root over SSH and a
command for each that rolls it back to a clean snapshot:

```sh
make dast HOST=root@<panel-vm> HOST2=root@<scanner-vm> RESET='<rollback panel-vm>' RESET2='<rollback scanner-vm>'
```

Reports land in `dast.local/`; the run takes about 1.5 hours. Everything is downloaded during the run: the nuclei
binary and the pinned templates release are checked against sha256 sums, ZAP and the app images (PHP, WordPress, MariaDB,
Composer) are pinned by digest. In the published reports the lab addresses and object ids are
replaced with placeholders (`<panel-ip>`, `<scanner-ip>`, `<lan-ip>`, `<id>`).

## What the scans found

Fixed before this run, each with a test, all in 0.2.1:

- PHP source sent as text when a static site's root held PHP files (found by our leak probe): static sites now answer 404 to `.php`, `.phtml`,
  `.phar` and `.phps` paths (an SPA gets its page) ([#49](https://github.com/ingrest-dev/ingrest/pull/49)).
- Build configs (`vite.config.js`, `webpack.config.js`, `tsconfig.json` and others) served from a project root: now
  hidden ([#44](https://github.com/ingrest-dev/ingrest/pull/44)).
- Answers of 500 to invalid input: replication calls ([#47](https://github.com/ingrest-dev/ingrest/pull/47)),
  NUL bytes in PostgreSQL names ([#48](https://github.com/ingrest-dev/ingrest/pull/48)), PostgreSQL calls while a job
  holds the instance or its server restarts mid-request (now 409 with the reason, or 502,
  [#50](https://github.com/ingrest-dev/ingrest/pull/50)).
- The UI's Content-Security-Policy allowed any inline `<style>`: style elements now need a per-page nonce (style
  attributes stay allowed); unknown `/api/` paths answered with the UI page instead of a JSON 404 ([#40](https://github.com/ingrest-dev/ingrest/pull/40)).
- The UI kept the cached account and server summary in browser storage after the session ended on the server: now
  cleared at once ([#51](https://github.com/ingrest-dev/ingrest/pull/51)).

## Not covered

- An independent audit: these scans and the [security review](../security-review.md) are done by the author.
- Authenticated crawling of the sites themselves: the scanners see the sites as visitors.
- Load and denial of service.
