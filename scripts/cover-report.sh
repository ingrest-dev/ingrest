#!/bin/sh
set -eu

ROOT=$1
OUT=$2
MODULE=github.com/ingrest-dev/ingrest
KEY="internal/(auth|server|api|agent|panel|minisign|secrets|firewall|sshd|backups|postgres)/"

newest() { ls -d "$ROOT"/"$1"-* 2>/dev/null | sort | tail -n 1; }
join() { paste -sd, -; }

UNIT=$(newest unit)
VM=$(newest vm)
[ -n "$UNIT" ] || [ -n "$VM" ] || { echo "no coverage data in $ROOT: run make cover and/or make vmtest-par COVER=1" >&2; exit 1; }
VMDIRS=""
[ -z "$VM" ] || VMDIRS=$(find "$VM" -mindepth 2 -maxdepth 2 -type d -exec sh -c 'ls "$1"/covmeta.* >/dev/null 2>&1' _ {} \; -print | sort | join)

ALL=$(printf '%s\n' "$UNIT" $(echo "$VMDIRS" | tr , ' ') | grep -v '^$' | join)
[ -n "$ALL" ] || { echo "no covmeta files under $VM" >&2; exit 1; }
WORK=$ROOT/report-$(date +%Y%m%d-%H%M%S)
mkdir -p "$WORK/merged"
go tool covdata merge -i="$ALL" -o "$WORK/merged"

percent() {
	[ -n "$2" ] || return 0
	go tool covdata percent -i="$2" | awk -v m="$MODULE/" -v f="$WORK/$1.pct" '
		$1 ~ m { p=$1; sub(m, "", p); v=$3; sub("%", "", v); print p, v > f }'
}
: > "$WORK/unit.pct"
: > "$WORK/vm.pct"
percent unit "$UNIT"
percent vm "$VMDIRS"
percent all "$WORK/merged"

total() {
	[ -n "$2" ] || { echo "-"; return; }
	go tool covdata textfmt -i="$2" -o "$WORK/$1.out"
	go tool cover -func="$WORK/$1.out" | awk '/^total:/ { print $NF }'
}
TU=$(total unit "$UNIT")
TV=$(total vm "$VMDIRS")
TA=$(total all "$WORK/merged")
go tool cover -html="$WORK/all.out" -o "$WORK/coverage.html"

VMTESTS=0
[ -z "$VM" ] || VMTESTS=$(find "$VM" -mindepth 1 -maxdepth 1 -type d | wc -l)

{
	printf '# Coverage %s\n\n' "$(date '+%F %H:%M')"
	printf 'Commit %s. Unit data `%s`, VM data `%s` (%s test dirs). HTML: `%s/coverage.html`.\n\n' \
		"$(git rev-parse --short HEAD)" "${UNIT:-none}" "${VM:-none}" "$VMTESTS" "$WORK"
	UC=$(cat "$UNIT/COMMIT" 2>/dev/null || echo unknown)
	VC=$(cat "$VM/COMMIT" 2>/dev/null || echo unknown)
	if [ -n "$UNIT" ] && [ -n "$VM" ] && [ "$UC" != "$VC" ]; then
		printf '**Unit data is from %s, VM data from %s.** Packages changed in between merge as two versions: their Together column is wrong. Rerun both on one commit.\n\n' "$UC" "$VC"
	fi
	printf 'Not counted: processes killed by SIGKILL or power loss in VM tests, `ingrest-edge-proxy` (read-only root), `ingrest-dns`.\n\n'
	printf '| Total | Unit | VM | Together |\n| --- | --- | --- | --- |\n| statements | %s | %s | %s |\n\n' "$TU" "$TV" "$TA"
	printf '| Package | Unit | VM | Together | VM adds |\n| --- | --- | --- | --- | --- |\n'
	awk '
		FILENAME ~ /unit.pct$/ { u[$1]=$2; next }
		FILENAME ~ /vm.pct$/ { v[$1]=$2; next }
		{ a[$1]=$2 }
		END {
			for (p in a) {
				uu = (p in u) ? u[p] : 0; vv = (p in v) ? v[p] : 0
				printf "%s|%.1f|%.1f|%.1f|%.1f\n", p, uu, vv, a[p], a[p]-uu
			}
		}' "$WORK/unit.pct" "$WORK/vm.pct" "$WORK/all.pct" 2>/dev/null |
		sort -t'|' -k4 -n | awk -F'|' '{ printf "| %s | %s%% | %s%% | %s%% | %+.1f |\n", $1, $2, $3, $4, $5 }'
	printf '\n## Functions at 0%% in security-critical packages\n\n'
	go tool cover -func="$WORK/all.out" | grep -E "$KEY" | awk '$NF == "0.0%" { f=$1; sub("'"$MODULE"'/", "", f); print "- `" f "` " $2 }'
} > "$OUT"
echo "$OUT"
