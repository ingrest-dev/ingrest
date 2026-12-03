#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

REPO=ingrest-dev/ingrest
KEY="${RELEASE_KEY:-.dev/release/ingrest.key}"

gh_get() {
	if gh_out="$(gh api "$1" --jq "$2" 2>"$notes.err")"; then
		printf '%s' "$gh_out"
		return 0
	fi
	grep -q 'HTTP 404' "$notes.err" && return 0
	cat "$notes.err" >&2
	return 1
}

if [ "${1:-}" = components ]; then
	channel="${2:-stable}"
	case "$channel" in stable) files="components.json components-beta.json" ;; beta) files="components-beta.json" ;; *) echo "usage: scripts/release.sh components [stable|beta]" >&2 && exit 2 ;; esac
	rm -f dist/components*.json dist/components*.json.minisig
	go run ./cmd/release components -key "$KEY" -in packaging/components.yaml -out dist -channel "$channel"
	gh release view channels -R "$REPO" >/dev/null 2>&1 || { echo "release channels is missing: publish a panel release first" >&2; exit 1; }
	upload=""
	for f in $files; do upload="$upload dist/$f dist/$f.minisig"; done
	# shellcheck disable=SC2086
	gh release upload channels -R "$REPO" --clobber $upload
	echo "published $files to https://github.com/$REPO/releases/tag/channels"
	exit 0
fi

channel="${1:-stable}"
case "$channel" in stable | beta) ;; *) echo "usage: scripts/release.sh [stable|beta|components [stable|beta]]" >&2 && exit 2 ;; esac
version="$(scripts/version.sh)"
tag="v$version"

if gh release view "$tag" -R "$REPO" >/dev/null 2>&1; then
	echo "$tag is already published; tag a new version" >&2
	exit 1
fi

notes="$(mktemp)"
served="$(mktemp -d)"
trap 'rm -rf "$notes" "$notes.err" "$served"' EXIT
assets="$(gh_get "repos/$REPO/releases/tags/channels" '.assets[].name')"
for c in stable beta; do
	if printf '%s\n' "$assets" | grep -qx "$c.json"; then
		gh release download channels -R "$REPO" -p "$c.json" -D "$served"
	fi
done

packages="deb rpm"
[ "$channel" = beta ] && packages=""
make release VERSION="$version" CHANNEL="$channel" PACKAGES="$packages" RELEASE_KEY="$KEY" PREVIOUS="$served/$channel.json" ${NOTES:+NOTES="$NOTES"} ${SECURITY:+SECURITY=1}
if [ "$channel" = stable ]; then
	go run ./cmd/release manifest -version "$version" -channel beta -dist dist -key "$KEY" -previous "$served/beta.json" ${NOTES:+-notes "$NOTES"} ${SECURITY:+-security}
fi

if [ -n "${NOTES:-}" ]; then
	sed -n 's/^[[:space:]]*\(new\|fix\|sec\)[[:space:]]*:[[:space:]]*\(.*\)$/- \1: \2/p' "$NOTES" >"$notes"
fi
printf '\nVerify: `sha256sum -c checksums.txt`; `checksums.txt.minisig` signs it with the key in `packaging/ingrest.pub`. Panels verify the signed manifest in the release `channels`.\n' >>"$notes"

gh release view channels -R "$REPO" >/dev/null 2>&1 ||
	gh release create channels -R "$REPO" --target main --prerelease --latest=false --title channels \
		--notes "Update manifests (stable.json, beta.json) and their minisign signatures. Panels read them; do not download by hand."

latest=--latest
pre=""
case "$version" in *-*) pre=1 ;; esac
[ "$channel" = beta ] && pre=1
if [ -n "$pre" ]; then
	published="$(gh release view channels -R "$REPO" --json assets --jq '.assets[].name')"
	printf '%s\n' "$published" | grep -qx stable.json && latest="--prerelease --latest=false"
fi
assets="$(find dist -maxdepth 1 -type f \( -name 'ingrest_linux_*' -o -name '*.deb' -o -name '*.rpm' -o -name checksums.txt -o -name checksums.txt.minisig -o -name THIRD_PARTY_NOTICES.txt -o -name install.sh \) | sort)"
# shellcheck disable=SC2086
gh release create "$tag" -R "$REPO" --target main --title "$tag" --notes-file "$notes" $latest $assets

manifests="dist/$channel.json dist/$channel.json.minisig"
[ "$channel" = stable ] && manifests="$manifests dist/beta.json dist/beta.json.minisig"
# shellcheck disable=SC2086
gh release upload channels -R "$REPO" --clobber $manifests

echo "published $tag to $channel: https://github.com/$REPO/releases/tag/$tag"
