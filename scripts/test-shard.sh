#!/bin/sh
set -eu

shard=$1
total=$2
shift 2
weights=$(dirname "$0")/test-weights.txt
module=$(go list -m)

go list "$@" | awk -v shard="$shard" -v total="$total" -v module="$module/" -v weights="$weights" '
	BEGIN { while ((getline line < weights) > 0) { split(line, f, " "); w[f[1]] = f[2] } }
	{ p = $0; short = substr(p, 1, length(module)) == module ? substr(p, length(module) + 1) : p; pkg[++n] = p; cost[n] = (short in w) ? w[short] : 3 }
	END {
		for (i = 1; i <= n; i++) order[i] = i
		for (i = 2; i <= n; i++) for (j = i; j > 1 && cost[order[j]] > cost[order[j - 1]]; j--) { t = order[j]; order[j] = order[j - 1]; order[j - 1] = t }
		for (s = 1; s <= total; s++) load[s] = 0
		for (i = 1; i <= n; i++) {
			best = 1
			for (s = 2; s <= total; s++) if (load[s] < load[best]) best = s
			load[best] += cost[order[i]]
			if (best == shard) print pkg[order[i]]
		}
	}'
