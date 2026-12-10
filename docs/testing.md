# How Ingrest is tested

## On every change (CI)

- About 2,900 Go tests with the race detector; `golangci-lint`, also over the VM tests.
- About 900 web unit and browser test cases, web lint.
- CodeQL, dependency scans every 6 hours.

Kinds of tests worth knowing about:

- **Authorization contract.** One table test runs every registered API operation with no credentials, an unrelated
  scope, read rights on a write, no sudo, a bad CSRF token and the exact rights, then the same through MCP tools
  ([`internal/app/contract_test.go`](../internal/app/contract_test.go)). A new endpoint is covered without a new test.
- **Edit chains.** Property tests ([rapid](https://github.com/flyingmutant/rapid)) apply random sequences of UI edits
  to sites, the firewall, Shield rules, outbound rules and backup sets, and check invariants after every step: the
  loaded nftables ruleset equals a fresh render, dry runs change nothing, a refused edit leaves no trace.
- **Fuzzing.** 22 fuzz targets over outside input: nginx config parse and patch, Shield rule render, log queries,
  responses and enrollment messages from other servers, firewall and outbound rules, fail2ban and container output.
  A failing input stays in `testdata/fuzz` as a regression seed.
- **Release signing.** The installer's signature check is run against a signed release and against a tampered
  checksum file, a foreign key, an edited trusted comment and a pinned version that differs
  ([`cmd/release/install_test.go`](../cmd/release/install_test.go)).

## Before each release (VM suite)

120 scenario tests on three disposable VMs, about 1.5 hours in parallel ([`test/vm`](../test/vm),
`make vmtest-par`). The release checklist requires every lane to pass. They cover:

- install, upgrade from the previous release, panel self-update and the rollback of a release that never starts;
- reboot, and chaos: the panel killed, Docker down, a full disk, a crash during a deploy or a backup;
- backup restore on a fresh VM, multi-node, PostgreSQL replicas;
- the WAF, the web server under AppArmor, browser flows on a real panel.

The VM suite needs real VMs, so it does not run in GitHub Actions.

## Dynamic scans

OWASP ZAP against the panel (every API operation with no credentials, read and write tokens and a signed-in session,
plus the UI in a browser), nuclei against Laravel, WordPress and SPA sites on the web server with Shield off and on,
over HTTP and HTTPS, and a leak probe for secret, source and AI agent files in site folders. A run passes only when
every alert is fixed or has a written reason why it is not a finding: [dast/README.md](dast/README.md).

## Measured (November 2026)

- **Coverage** (November 25): 70.1% of Go statements by unit tests, 46.0% by the VM suite, 77.2% together.
- **Mutation testing** (Gremlins, November 27): the share of planted code changes that some test catches: auth 93.3%,
  firewall 87.9%, server 77.6%, agent 77.2%. The gaps it found got tests.
