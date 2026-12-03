#!/bin/sh
set -eu
image=${1:?usage: make edge-floor IMAGE=ghcr.io/ingrest-dev/edge@sha256:...}
case "$image" in
ghcr.io/ingrest-dev/edge@sha256:*) ;;
*) echo "IMAGE must be ghcr.io/ingrest-dev/edge@sha256:<digest>" >&2; exit 2 ;;
esac
root=$(cd "$(dirname "$0")/../.." && pwd)
docker pull -q "$image" >/dev/null
version=$(docker image inspect "$image" --format '{{index .Config.Labels "org.opencontainers.image.version"}}')
table="$root/internal/nginxconf/directives.json"
cid=$(docker create "$image")
trap 'docker rm -f "$cid" >/dev/null' EXIT
docker cp "$cid:/usr/local/nginx/directives.json" - | tar -xOf - >"$table.tmp"
mv "$table.tmp" "$table"
source=$(sed -n 's/^ *"source": "\([0-9a-f]*\)",$/\1/p' "$table")
test -n "$version" && test -n "$source"
sed -i \
    -e "s|^\tVersion:    \".*\",$|\tVersion:    \"$version\",|" \
    -e "s|^\tRef:        ImageRepo + \"@sha256:.*\",$|\tRef:        ImageRepo + \"@${image#*@}\",|" \
    -e "s|^\tDirectives: \".*\",$|\tDirectives: \"$source\",|" \
    "$root/internal/edge/image.go"
echo "floor: $version $image, directive table $source"
