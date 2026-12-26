#!/bin/sh
set -eu

here=$(cd "$(dirname "$0")" && pwd)
template=${TEMPLATE:-starlight}
case $template in
starlight)
	url=https://codeload.github.com/withastro/starlight/tar.gz/refs/tags/@astrojs/starlight@0.43.3
	sum=dffd16abf956ce9d51738d6cbbc8cac7da3bb00b1301ca017466b008232427a6
	dir=starlight--astrojs-starlight-0.43.3/examples/basics
	;;
blog)
	url=https://codeload.github.com/withastro/astro/tar.gz/refs/tags/astro@7.5.1
	sum=1768196e45bc70a90bf5e993faa2c7661ef88909bf4c008cf0652256e2762996
	dir=astro-astro-7.5.1/examples/blog
	;;
*)
	echo "TEMPLATE is starlight or blog" >&2
	exit 1
	;;
esac
node=node:26.15.0-trixie-slim@sha256:d1bc497dd8ceb2b022365a924f667bca16d1cfe64079911ede70f426a8346818
lock=${LOCK:-}
if [ ! -f "$lock" ]; then
	echo "LOCK is the package-lock.json of the template, see README.md, Site" >&2
	exit 1
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

curl -sSfL "$url" -o "$work/src.tgz"
echo "$sum  $work/src.tgz" | sha256sum -c --quiet
mkdir "$work/src"
tar -xzf "$work/src.tgz" -C "$work/src" --strip-components=3 "$dir"
cp "$lock" "$work/src/package-lock.json"

docker run --rm --user "$(id -u):$(id -g)" --cap-drop ALL --security-opt no-new-privileges \
	-e HOME=/tmp -e ASTRO_TELEMETRY_DISABLED=1 -e NPM_CONFIG_UPDATE_NOTIFIER=false -e NPM_CONFIG_FUND=false -e NPM_CONFIG_AUDIT=false \
	-v "$work/src:/src" -v "$here/astro/precompress.mjs:/precompress.mjs:ro" -w /src "$node" sh -ec '
		npm ci --ignore-scripts
		npx astro build
		node /precompress.mjs dist'

tar -czf "$here/astro-$template.tar.gz" -C "$work/src/dist" .
echo "astro-$template.tar.gz $(sha256sum "$here/astro-$template.tar.gz" | cut -d' ' -f1), $(wc -l <"$work/src/dist/paths.txt") files" >&2
