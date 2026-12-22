#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
web=$(pwd)
dir=node_modules/.gen-api
mkdir -p "$dir"
cat > "$dir/package.json" <<JSON
{
  "private": true,
  "dependencies": {
    "@hey-api/openapi-ts": "0.99.0",
    "typescript": "6.0.3"
  },
  "overrides": {
    "cross-spawn": "7.1.2",
    "semver@7": "7.8.6"
  }
}
JSON
cat > "$dir/bunfig.toml" <<TOML
telemetry = false

[install]
ignoreScripts = true
minimumReleaseAge = 259200
TOML
sed -e "s#\"../docs/openapi.json\"#\"$web/../docs/openapi.json\"#" -e "s#\"src/api/gen\"#\"$web/src/api/gen\"#" openapi-ts.config.ts > "$dir/openapi-ts.config.ts"
cd "$dir"
if [ "${1:-}" = install ]; then
	DO_NOT_TRACK=1 bun install --silent
	exit 0
fi
[ -x node_modules/.bin/openapi-ts ] || { echo "gen-api: run sh scripts/gen-api.sh install first" >&2 && exit 1; }
./node_modules/.bin/openapi-ts
