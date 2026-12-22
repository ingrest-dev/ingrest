# Security review before the public release

Before 0.2.0 went public (November 27 – December 3, 2026), seven areas of the panel were reviewed against a written
threat model. This is an internal review: I did it with AI agents (Claude). It is not an independent audit.

## Method

For each area:

1. A threat model: who attacks, what they already hold, what they want.
2. The code is split into slices of about 2,000 lines, each tied to one attacker goal. An agent reads each slice and
   returns file and line, the attack and its confidence. Agents do not edit code.
3. I check every finding by reading the code; measured only when reading cannot decide.
4. Each fix is its own commit with a test that replays the attack. Tests and linters run before the batch lands.

## Areas and results

| Area | Attacker |
| --- | --- |
| Perimeter before sign-in: entry path, TLS, login, setup, passkeys and TOTP, rate limits, CSRF, OAuth | anyone on the internet, no password |
| Privilege escalation inside the panel: scopes and sudo, API tokens, MCP, streams, file transfer, terminal | holder of a narrow token or session |
| Files, git deploy, builds, compose policy | a token without root scopes, a compromised app |
| Edge: nginx config render, Shield and WAF Lua, the ACME proxy | any site visitor, a site owner |
| Self-update and supply chain: signatures, channels, downgrade and replay, rollback | a forged release server or mirror |
| Secrets: sealed values, backup keys, leaks into logs, audit, API errors, MCP output | a reader of backups or logs |
| Multi-node: enrollment, the agent tunnel, what a compromised node can reach | a compromised node, a leaked join code |

Each fix has a test that replays the attack; an accepted finding is a documented trade-off. The installer signature
check was added after the review.
Findings not fixed yet are tracked privately until they are, as [SECURITY.md](../SECURITY.md) asks of outside reports.

## Before that

- An authorization contract test runs every registered API operation with no credentials, an unrelated scope, read
  rights on a write, no sudo, a bad CSRF token and the exact rights, and the same through MCP tools
  ([`internal/app/contract_test.go`](../internal/app/contract_test.go)).
- Fuzzing of outside input, property tests of edit sequences and mutation testing: [testing.md](testing.md).

## After the review

- Dynamic scans (DAST) of a live panel and its sites with OWASP ZAP, nuclei and a leak probe; what they found is
  fixed: [dast/README.md](dast/README.md).
- CodeRabbit Deep Scan of the whole repository (December 12, 2026): no high or critical findings. Every medium finding
  was checked against the code; the real ones were fixed in 0.2.3. Low findings were not triaged one by one.
- A second review of the whole code with DeepSeek found no high or critical issues.
