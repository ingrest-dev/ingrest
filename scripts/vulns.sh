#!/bin/bash
set -uo pipefail

govulncheck=${GOVULNCHECK:-govulncheck}
osv=${OSV_SCANNER:-osv-scanner}
cd "$(dirname "$0")/.."
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

"$govulncheck" ./cmd/... ./internal/... >"$out/go.txt" 2>&1
go_rc=$?
"$osv" scan source --format markdown --lockfile go.mod --lockfile web/bun.lock >"$out/osv.md" 2>"$out/osv.err"
osv_rc=$?

case $go_rc in 0 | 3) ;; *) cat "$out/go.txt" >&2; exit 1 ;; esac
case $osv_rc in 0 | 1) ;; *) cat "$out/osv.md" "$out/osv.err" >&2; exit 1 ;; esac

if [ "$go_rc" = 3 ]; then
	printf '## Go code (govulncheck, reachable calls)\n\n```text\n%s\n```\n\n' "$(head -c 30000 "$out/go.txt")"
fi
if [ "$osv_rc" = 1 ]; then
	printf '## Dependencies (osv-scanner: go.mod, web/bun.lock)\n\n%s\n' "$(sed -n '/^Total /,$p' "$out/osv.md" | head -c 30000)"
fi
