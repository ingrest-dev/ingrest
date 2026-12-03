# Security policy

Found a vulnerability in Ingrest? Report it to us privately and keep the details private until a fix is out.

## How to report

- **GitHub:** a [private vulnerability report](https://github.com/ingrest-dev/ingrest/security/advisories/new). This is
  the main channel: the discussion and the fix stay in one place.
- **Email:** security@ingrest.com, if GitHub does not work for you.

Do not open public issues about vulnerabilities. Write in English or Russian.

Include the version (`ingrest version`), the system, steps to reproduce and what the vulnerability allows. Attach a
proof of concept if you have one.

## Supported versions

Fixes are released for the latest stable version and the latest beta. Older versions get no fixes: update the panel.

## Timeline

- We acknowledge a report within 3 business days.
- We assess it and tell you our decision within 7 days.
- We publish the details once a fix is released, or 90 days after the report unless we agree otherwise.

## In scope

- The panel binary and its API, MCP and CLI.
- The `install.sh` installer.
- The `ghcr.io/ingrest-dev/edge` web server image: our build, config and Lua code. Flaws in nginx itself and its
  modules go to their projects.
- Release signing and verification.

## Out of scope

- Library apps from the built-in and third-party catalogs and their images, unless the flaw is in how the panel
  installs them.
- Third-party images of service containers: PostgreSQL, PgBouncer, Tetragon, Trivy, BuildKit, Railpack. Report their
  vulnerabilities to their projects; the panel only installs their updates by your rules. Report to us if the flaw is in
  how the panel runs and configures them.
- Insecure settings chosen by the user.
- DoS and flooding, social engineering, physical access to the server.
- Scanner reports without proof that the vulnerability can be exploited.

## Rules for researchers

Test only on your own Ingrest installs. Do not touch other people's servers or data, and do not disrupt services. If
you act in good faith and follow these rules, we will not pursue claims against you and will ask others not to.

## Publishing fixes

A fix ships in a new release. We publish a GitHub Security Advisory, request a CVE when needed and mention the fix in
the release notes. If automatic updates are on for the panel, a release with a security fix installs at any chosen
version level, unless it changes the major version.

There are no monetary rewards. With your consent, we credit the reporter in the advisory and the release notes.
