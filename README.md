# Ingrest

Self-hosted server panel in one binary: sites on an nginx edge with Lua, Docker and rootless Docker, git deploy, PostgreSQL,
backups, firewall, WAF and rate limits, DNS and egress control, multi-node, MCP.

This repository holds the signed releases. The source code will be published here later.

## Releases

- Every version is a GitHub release `v<version>` with `ingrest_linux_amd64`, `ingrest_linux_arm64` and `checksums.txt`;
  stable releases also ship deb and rpm packages.
- The release `channels` holds the update manifests `stable.json` and `beta.json` with their minisign signatures.
  Installed panels fetch them, verify the signature with the key built into the binary and check the SHA-256 of the binary
  before they replace it.

Public key:

```
untrusted comment: minisign public key
RWRjzrUpILsuewiyHaOtSk94R2TK6TLOkvbnmSQVxRaYQhlhztqQq10f
```

## Install

```sh
curl -fsSLO https://raw.githubusercontent.com/ingrest-dev/ingrest/main/install.sh
sh install.sh
```
