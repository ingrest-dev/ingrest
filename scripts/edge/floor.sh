#!/bin/sh
set -eu
root=$(cd "$(dirname "$0")/../.." && pwd)
manifest=https://github.com/ingrest-dev/edge/releases/download/channels/stable.json
code="$root/internal/edge/image.go"

le() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -n 1)" = "$1" ]; }

newest() {
	panel=$("$root/scripts/version.sh")
	panel=${panel%%-*}
	curl -fsSL "$manifest" | jq -r '.images[] | "\(.version) \(.image) \(.min_panel)"' | sort -rV |
		while read -r v img min; do
			if le "$min" "$panel"; then
				echo "$v $img"
				break
			fi
		done
}

if [ "${1:-}" = --check ]; then
	set -- $(newest)
	have=$(sed -n 's/^\tVersion:    "\(.*\)",$/\1/p' "$code")
	[ -n "${1:-}" ] || { echo "no edge image in $manifest fits this panel" >&2; exit 1; }
	if [ "$have" != "$1" ]; then
		echo "edge.Floor is $have, the newest edge image is $1: run make edge-floor" >&2
		exit 1
	fi
	echo "edge.Floor $have is the newest edge image"
	exit 0
fi

image=${1:-}
if [ -z "$image" ]; then
	image=$(newest | cut -d' ' -f2)
	[ -n "$image" ] || { echo "no edge image in $manifest fits this panel" >&2; exit 1; }
fi
case "$image" in
ghcr.io/ingrest-dev/edge@sha256:*) ;;
*) echo "IMAGE must be ghcr.io/ingrest-dev/edge@sha256:<digest>" >&2; exit 2 ;;
esac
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
    "$code"
echo "floor: $version $image, directive table $source"
