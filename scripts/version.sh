#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
if ! d=$(git describe --tags --match 'v[0-9]*' --long --dirty --abbrev=8 2>/dev/null); then
	n=$(git rev-list --count HEAD 2>/dev/null || echo 0)
	sha=$(git rev-parse --short=8 HEAD 2>/dev/null || echo unknown)
	dirty=$(git diff --quiet HEAD 2>/dev/null || echo .dirty)
	echo "0.0.1-dev.$n.g$sha$dirty"
	exit 0
fi
dirty=""
case $d in *-dirty)
	dirty=.dirty
	d=${d%-dirty}
	;;
esac
sha=${d##*-g}
rest=${d%-g*}
n=${rest##*-}
tag=${rest%-*}
tag=${tag#v}
if [ "$n" = 0 ] && [ -z "$dirty" ]; then
	echo "$tag"
	exit 0
fi
case $tag in
*-*) echo "$tag.dev.$n.g$sha$dirty" ;;
*)
	patch=${tag##*.}
	echo "${tag%.*}.$((patch + 1))-dev.$n.g$sha$dirty"
	;;
esac
