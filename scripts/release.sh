#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

REPO=ingrest-dev/ingrest
KEY="${RELEASE_KEY:-.dev/release/ingrest.key}"
DRY="${RELEASE_DRY:-}"
PUB=packaging/ingrest.pub

usage() {
	echo "usage: scripts/release.sh [build|sign] [stable|beta] | scripts/release.sh components [stable|beta]" >&2
	exit 2
}

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

gh_get() {
	if gh_out="$(gh api "$1" --jq "$2" 2>"$work/gh.err")"; then
		printf '%s' "$gh_out"
		return 0
	fi
	grep -q 'HTTP 404' "$work/gh.err" && return 0
	cat "$work/gh.err" >&2
	return 1
}

verify() {
	if command -v minisign >/dev/null; then
		minisign -Vm "$1" -p "$PUB" -x "$1.minisig"
	else
		echo "minisign is not installed: $1 not verified" >&2
	fi
}

if [ "${1:-}" = components ]; then
	channel="${2:-stable}"
	case "$channel" in stable) files="components.json components-beta.json" ;; beta) files="components-beta.json" ;; *) usage ;; esac
	rm -f dist/components*.json dist/components*.json.minisig
	go run ./cmd/release components -key "$KEY" -in packaging/components.yaml -out dist -channel "$channel"
	upload=""
	for f in $files; do
		verify "dist/$f"
		upload="$upload dist/$f dist/$f.minisig"
	done
	if [ -n "$DRY" ]; then
		echo "dry run: signed $files, not published"
		exit 0
	fi
	gh release view channels -R "$REPO" >/dev/null 2>&1 || { echo "release channels is missing: publish a panel release first" >&2; exit 1; }
	# shellcheck disable=SC2086
	gh release upload channels -R "$REPO" --clobber $upload
	echo "published $files to https://github.com/$REPO/releases/tag/channels"
	exit 0
fi

step=all
case "${1:-}" in build | sign) step=$1 && shift ;; esac
version="${VERSION:-$(scripts/version.sh)}"
channel="${1:-}"
if [ -z "$channel" ]; then
	channel=stable
	case "$version" in *-*) channel=beta ;; esac
fi
case "$channel" in stable | beta) ;; *) usage ;; esac
tag="v$version"

resume=""
if [ -z "$DRY" ] && gh release view "$tag" -R "$REPO" >/dev/null 2>&1; then
	if [ "$step" != sign ]; then
		echo "$tag is already published; tag a new version" >&2
		exit 1
	fi
	resume=1
fi

if [ "$step" != sign ]; then
	packages="deb rpm"
	[ "$channel" = beta ] && packages=""
	make release-build VERSION="$version" CHANNEL="$channel" PACKAGES="$packages"
fi
[ "$step" = build ] && exit 0

served="$work/served"
mkdir -p "$served"
assets="$(gh_get "repos/$REPO/releases/tags/channels" '.assets[].name')"
for c in stable beta; do
	if printf '%s\n' "$assets" | grep -qx "$c.json"; then
		gh release download channels -R "$REPO" -p "$c.json" -D "$served"
	fi
done

go run ./cmd/release manifest -version "$version" -channel "$channel" -dist dist -key "$KEY" -previous "$served/$channel.json" ${NOTES:+-notes "$NOTES"} ${SECURITY:+-security}
if [ "$channel" = stable ]; then
	go run ./cmd/release manifest -version "$version" -channel beta -dist dist -key "$KEY" -previous "$served/beta.json" ${NOTES:+-notes "$NOTES"} ${SECURITY:+-security}
fi
verify dist/checksums.txt
(cd dist && sha256sum -c --quiet checksums.txt)
manifests="dist/$channel.json dist/$channel.json.minisig"
[ "$channel" = stable ] && manifests="$manifests dist/beta.json dist/beta.json.minisig"
for m in $manifests; do
	case "$m" in *.minisig) ;; *) verify "$m" ;; esac
done

if [ -n "$DRY" ]; then
	echo "dry run: $version ($channel) built and signed, not published"
	exit 0
fi

notes="$work/notes.md"
: >"$notes"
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
files="$(find dist -maxdepth 1 -type f \( -name 'ingrest_linux_*' -o -name '*.deb' -o -name '*.rpm' -o -name checksums.txt -o -name checksums.txt.minisig -o -name THIRD_PARTY_NOTICES.txt -o -name install.sh \) | sort)"
if [ -n "$resume" ]; then
	gh release view "$tag" -R "$REPO" --json isDraft,assets >"$work/release.json"
	jq -r '.assets[].name' "$work/release.json" >"$work/assets.txt"
	if grep -qx checksums.txt "$work/assets.txt"; then
		gh release download "$tag" -R "$REPO" -p checksums.txt -O "$work/checksums.txt"
		cmp -s "$work/checksums.txt" dist/checksums.txt || { echo "$tag is already published with other files; tag a new version" >&2; exit 1; }
	fi
	missing=""
	for f in $files; do
		grep -qx "$(basename "$f")" "$work/assets.txt" || missing="$missing $f"
	done
	echo "$tag exists: uploading${missing:- no} missing files and the channel manifests"
	# shellcheck disable=SC2086
	[ -z "$missing" ] || gh release upload "$tag" -R "$REPO" $missing
	if [ "$(jq -r .isDraft "$work/release.json")" = true ]; then
		# shellcheck disable=SC2086
		gh release edit "$tag" -R "$REPO" --draft=false $latest
	fi
else
	# shellcheck disable=SC2086
	gh release create "$tag" -R "$REPO" --target main --title "$tag" --notes-file "$notes" $latest $files
fi
gh release view "$tag" -R "$REPO" --json assets -q '.assets[].name' | grep -qx checksums.txt.minisig

# shellcheck disable=SC2086
gh release upload channels -R "$REPO" --clobber $manifests

echo "published $tag to $channel: https://github.com/$REPO/releases/tag/$tag"
