#!/bin/sh
set -eu
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:?results directory}
base=${BASE:-tuned}
modes=${MODES:-"tuned bare defaults perf shield waf1 waf2 skiplog tuned_end"}
jq -rs --arg base "$base" --arg modes "$modes" --rawfile target "$dir/target.txt" -f "$here/report.jq" "$dir/results.jsonl" >"$dir/report.md"
