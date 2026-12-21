#!/bin/sh
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
web="$root/web"

net=none
mounts=""
dir="$web"
while [ $# -gt 0 ]; do
	case "$1" in
	--net) net=bridge ;;
	--ro | --rw)
		path=$(realpath "$2")
		case "$path" in *,* | *:*) echo "web.sh: unsupported path $path" >&2 && exit 2 ;; esac
		mode=""
		[ "$1" = --ro ] && mode=,readonly
		mounts="$mounts --mount type=bind,src=$path,dst=$path$mode"
		shift
		;;
	-C)
		dir=$(realpath "$2")
		shift
		;;
	--) shift && break ;;
	*) break ;;
	esac
	shift
done
[ $# -gt 0 ] || { echo "usage: scripts/web.sh [--net] [--ro PATH]... [--rw PATH]... [-C DIR] command [args]" >&2 && exit 2; }

if [ "${CI:-}" = true ]; then
	cd "$dir"
	exec "$@"
fi

playwright=$(jq -r '.devDependencies.playwright' "$web/package.json")
tag=$({ cat "$root/scripts/web.Dockerfile" && echo "$playwright"; } | sha256sum | cut -c1-16)
image="ingrest-web:$tag"
if ! docker image inspect "$image" >/dev/null 2>&1; then
	docker build -q -t "$image" --build-arg "PLAYWRIGHT=$playwright" - <"$root/scripts/web.Dockerfile" >/dev/null
fi

cache="${XDG_CACHE_HOME:-$HOME/.cache}/ingrest-web"
mkdir -p "$cache/bun"
tty=""
[ -t 0 ] && [ -t 1 ] && tty=-t
ignore=$(git config --global core.excludesFile || echo "${XDG_CONFIG_HOME:-$HOME/.config}/git/ignore")
case "$ignore" in "~/"*) ignore="$HOME/${ignore#"~/"}" ;; esac
[ -f "$ignore" ] && mounts="$mounts --mount type=bind,src=$ignore,dst=/tmp/.config/git/ignore,readonly"
envs=$(env | sed -n 's/^\(INGREST_[A-Z0-9_]*\|AUDIT_[A-Z0-9_]*\|VM_UI[A-Z0-9_]*\|NODE_OPTIONS\)=.*/\1/p')

# shellcheck disable=SC2086
exec docker run --rm -i $tty --init \
	--network "$net" \
	--user "$(id -u):$(id -g)" \
	--cap-drop ALL --security-opt no-new-privileges \
	--shm-size 1g \
	-e HOME=/tmp -e BUN_INSTALL_CACHE_DIR=/cache/bun \
	$(for e in $envs; do printf ' -e %s' "$e"; done) \
	--mount "type=bind,src=$web,dst=$web" \
	--mount "type=bind,src=$root/docs/openapi.json,dst=$root/docs/openapi.json,readonly" \
	--mount "type=bind,src=$root/internal,dst=$root/internal,readonly" \
	--mount "type=bind,src=$root/.git,dst=$root/.git,readonly" \
	--mount "type=bind,src=$root/.gitignore,dst=$root/.gitignore,readonly" \
	--mount "type=bind,src=$cache,dst=/cache" \
	$mounts \
	-w "$dir" \
	"$image" "$@"
