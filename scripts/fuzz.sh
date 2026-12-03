#!/bin/sh
set -eu

TIME=${1:-10m}
MATCH=${2:-.}
LOG=${3:-.dev/fuzz/$(date +%Y%m%d-%H%M%S)}
mkdir -p "$LOG"
rm -f "$LOG/failed"

grep -rl --include='*_test.go' '^func Fuzz' internal cmd | sort | while read -r file; do
	pkg=./$(dirname "$file")
	grep -o '^func Fuzz[A-Za-z0-9_]*' "$file" | cut -c6- | grep -E "$MATCH" | while read -r name; do
		echo "== $pkg $name"
		if go test -run '^$' -fuzz "^$name\$" -fuzztime "$TIME" -parallel "${FUZZ_PARALLEL:-4}" "$pkg" > "$LOG/$name.log" 2>&1; then
			tail -n 1 "$LOG/$name.log"
		else
			echo "FAIL $name: $LOG/$name.log, input in $pkg/testdata/fuzz/$name/"
			echo "$pkg $name" >> "$LOG/failed"
		fi
	done
done
if [ -s "$LOG/failed" ]; then
	echo "failed targets:"
	cat "$LOG/failed"
	exit 1
fi
