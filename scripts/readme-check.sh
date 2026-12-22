#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

code() {
	awk '/^```/ { inside = !inside; next } inside' "$1" | sed -e 's/^[[:space:]]*#.*$//' -e 's/[[:space:]][[:space:]]*#.*$//' | grep -v '^$' || true
}

targets() {
	{
		grep -oE '\]\([^)]+\)' "$1" | sed -e 's/^](//' -e 's/)$//'
		grep -oE '(href|src|srcset)="[^"]+"' "$1" | sed -e 's/^[a-z]*="//' -e 's/"$//'
	} | sed -E 's%^https://ingrest\.ru(/|$)%https://ingrest.com\1%' | sort
}

shape() {
	printf 'sections %s\n' "$(grep -c '^## ' "$1")"
	printf 'table rows %s\n' "$(grep -c '^|' "$1")"
	printf 'list items %s\n' "$(grep -c '^- ' "$1")"
}

status=0
for tr in README.*.md; do
	for part in code targets shape; do
		"$part" README.md >"$tmp/en"
		"$part" "$tr" >"$tmp/tr"
		if ! diff -u --label README.md --label "$tr" "$tmp/en" "$tmp/tr" >"$tmp/diff"; then
			echo "readme-check: $tr differs from README.md in $part:" >&2
			cat "$tmp/diff" >&2
			status=1
		fi
	done
done
if [ "$status" -ne 0 ]; then
	echo "readme-check: update the translation in the same commit as README.md." >&2
fi
exit "$status"
