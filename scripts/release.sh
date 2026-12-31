#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

REPO=ingrest-dev/ingrest
KEY="${RELEASE_KEY:-.dev/release/ingrest.key}"
PUB="${RELEASE_PUB:-packaging/ingrest.pub}"
DRY="${RELEASE_DRY:-}"
dist="${DIST:-dist}"

usage() {
	echo "usage: scripts/release.sh [web|build|manifest|sign|publish] [stable|beta] | scripts/release.sh components [build|sign|publish] [stable|beta]" >&2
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
	trusted="$(minisign -VQm "$1" -p "$PUB" -x "$1.minisig")" || { echo "$1 has no valid signature of $PUB" >&2; exit 1; }
	tab="$(printf '\t')"
	case "$tab$trusted$tab" in *"${tab}file:$(basename "$1")$tab"*) ;; *) echo "$1: signature of another file" >&2 && exit 1 ;; esac
}

sign() {
	rm -f "$dist/$1.minisig"
	minisign -S -s "$KEY" -m "$dist/$1" -x "$dist/$1.minisig" -c "signature from ingrest" -t "$(printf 'timestamp:%s\tfile:%s\t%s' "$(date +%s)" "$1" "$2")"
	verify "$dist/$1"
}

if [ "${1:-}" = components ]; then
	shift
	step=all
	case "${1:-}" in build | sign | publish) step=$1 && shift ;; esac
	channel="${1:-stable}"
	case "$channel" in stable) files="components.json components-beta.json" ;; beta) files="components-beta.json" ;; *) usage ;; esac
	case "$step" in all | build)
		rm -f "$dist"/components*.json "$dist"/components*.json.minisig
		go run ./cmd/release components -in packaging/components.yaml -out "$dist" -channel "$channel"
		;;
	esac
	case "$step" in all | sign)
		for f in $files; do
			serial="$(jq -er 'select(.kind == "components" and (.entries | length) > 0) | .serial' "$dist/$f")"
			sign "$f" "serial:$serial"
		done
		;;
	esac
	case "$step" in all | publish) ;; *) exit 0 ;; esac
	upload=""
	for f in $files; do
		verify "$dist/$f"
		upload="$upload $dist/$f $dist/$f.minisig"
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
case "${1:-}" in web | build | manifest | sign | publish) step=$1 && shift ;; esac
if [ "$step" = web ]; then
	make web
	exit 0
fi
version="${VERSION:-$(scripts/version.sh)}"
channel="${1:-}"
if [ -z "$channel" ]; then
	channel=stable
	case "$version" in *-*) channel=beta ;; esac
fi
case "$channel" in stable) channels="stable beta" ;; beta) channels=beta ;; *) usage ;; esac
tag="v$version"

if [ "$step" = all ]; then
	if [ -z "$DRY" ] && gh release view "$tag" -R "$REPO" >/dev/null 2>&1; then
		echo "$tag is already published; tag a new version" >&2
		exit 1
	fi
	make release-build VERSION="$version" CHANNEL="$channel"
fi
if [ "$step" = build ]; then
	make release-bin VERSION="$version" CHANNEL="$channel"
	exit 0
fi

case "$step" in all | manifest)
	served="$work/served"
	mkdir -p "$served"
	assets="$(gh_get "repos/$REPO/releases/tags/channels" '.assets[].name')"
	for c in $channels; do
		if printf '%s\n' "$assets" | grep -qx "$c.json"; then
			gh release download channels -R "$REPO" -p "$c.json" -p "$c.json.minisig" -D "$served"
			verify "$served/$c.json"
		fi
		go run ./cmd/release manifest -version "$version" -channel "$c" -dist "$dist" -previous "$served/$c.json" ${NOTES:+-notes "$NOTES"} ${SECURITY:+-security}
	done
	;;
esac
[ "$step" = manifest ] && exit 0

case "$step" in all | sign)
	cmp scripts/install.sh "$dist/install.sh"
	(cd "$dist" && sha256sum -c --quiet --strict checksums.txt)
	for c in $channels; do
		jq -e --arg v "$version" --arg c "$c" '.version == $v and .channel == $c and (.assets | length) > 0' "$dist/$c.json" >/dev/null ||
			{ echo "$dist/$c.json is not the $c manifest of $version" >&2; exit 1; }
		jq -r '.assets[] | "\(.url) \(.sha256)"' "$dist/$c.json" >"$work/manifest.txt"
		while read -r url sum; do
			name="${url#"../$tag/"}"
			grep -qxF "$sum  $name" "$dist/checksums.txt" || { echo "$dist/$c.json: $url does not match checksums.txt" >&2; exit 1; }
		done <"$work/manifest.txt"
	done
	sign checksums.txt "version:$version"
	for c in $channels; do
		sign "$c.json" "version:$version"
	done
	;;
esac
[ "$step" = sign ] && exit 0

verify "$dist/checksums.txt"
(cd "$dist" && sha256sum -c --quiet --strict checksums.txt)
manifests=""
for c in $channels; do
	verify "$dist/$c.json"
	manifests="$manifests $dist/$c.json $dist/$c.json.minisig"
done

if [ -n "$DRY" ]; then
	echo "dry run: $version ($channel) built and signed, not published"
	exit 0
fi

resume=""
gh release view "$tag" -R "$REPO" >/dev/null 2>&1 && resume=1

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
files="$(find "$dist" -maxdepth 1 -type f \( -name 'ingrest_linux_*' -o -name checksums.txt -o -name checksums.txt.minisig -o -name THIRD_PARTY_NOTICES.txt -o -name install.sh \) | sort)"
if [ -n "$resume" ]; then
	gh release view "$tag" -R "$REPO" --json isDraft,assets >"$work/release.json"
	jq -r '.assets[].name' "$work/release.json" >"$work/assets.txt"
	if grep -qx checksums.txt "$work/assets.txt"; then
		gh release download "$tag" -R "$REPO" -p checksums.txt -O "$work/checksums.txt"
		cmp -s "$work/checksums.txt" "$dist/checksums.txt" || { echo "$tag is already published with other files; tag a new version" >&2; exit 1; }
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
