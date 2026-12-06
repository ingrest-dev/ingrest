#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

base=${1:?usage: apicheck.sh <release tag>}
allow=docs/api-compat.md
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

if ! git rev-parse -q --verify "refs/tags/$base" >/dev/null; then
	git fetch -q --no-tags --depth=1 origin "refs/tags/$base:refs/tags/$base"
fi
git show "$base:docs/openapi.json" >"$tmp/release.json"

if ! "${OASDIFF:-oasdiff}" breaking --fail-on ERR --err-ignore "$allow" --warn-ignore "$allow" -f singleline docs/openapi.json "$tmp/release.json" >"$tmp/out"; then
	grep -v '^$' "$tmp/out" >&2
	echo "apicheck: a client of this API breaks against $base (a node one API level behind)." >&2
	echo "Keep the old shape working on the node, or cope with it in the controller and list it in $allow (rules at its top)." >&2
	exit 1
fi
