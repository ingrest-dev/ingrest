#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

out=${OUT:-docs.local/reports/quality-$(date +%F).md}
pkgs=(./cmd/... ./internal/...)
cbm=${CBM:-$(command -v codebase-memory-mcp || true)}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

golangci-lint run -c .golangci.quality.yml --output.json.path "$tmp/lint.json" --output.text.path /dev/null "${pkgs[@]}" >/dev/null 2>"$tmp/lint.err" || true
if [ ! -s "$tmp/lint.json" ]; then
  cat "$tmp/lint.err" >&2
  exit 1
fi

jq '.Issues |= map(select(.FromLinter != "dupl" or (
  (.Text | capture("`(?<f>[^:`]+):(?<s>[0-9]+)")) as $o | [.Pos.Filename, .Pos.Line] <= [$o.f, ($o.s | tonumber)]
)))' "$tmp/lint.json" >"$tmp/lint.dedup.json" && mv "$tmp/lint.dedup.json" "$tmp/lint.json"

if command -v deadcode >/dev/null; then
  deadcode "${pkgs[@]}" 2>/dev/null | grep -Ev '^internal/(store/db|.*test)/' >"$tmp/dead.txt" || true
else
  echo "deadcode is not installed: go install golang.org/x/tools/cmd/deadcode@<version>" >"$tmp/dead.txt"
fi

web_tools=""
if [ -x web/node_modules/.bin/jscpd ] && [ -x web/node_modules/.bin/knip ]; then
  web_tools=1
  scripts/web.sh --ro cmd --ro .jscpd.json --rw "$tmp" -C "$root" \
    web/node_modules/.bin/jscpd --config .jscpd.json --output "$tmp/jscpd" >/dev/null 2>"$tmp/jscpd.err" || true
  scripts/web.sh node_modules/.bin/knip --reporter json --no-exit-code --no-progress >"$tmp/knip.json" 2>"$tmp/knip.err" || true
  for f in "$tmp/jscpd/jscpd-report.json" "$tmp/knip.json"; do
    if ! jq -e . "$f" >/dev/null 2>&1; then
      cat "$tmp/jscpd.err" "$tmp/knip.err" >&2
      exit 1
    fi
  done
fi

similar=""
if [ -n "$cbm" ] && [ -x "$cbm" ]; then
  "$cbm" cli --quiet index_repository --repo-path "$root" --name ingrest --mode full >/dev/null 2>&1 || true
  "$cbm" cli --quiet query_graph --project ingrest --format json --query "MATCH (a)-[r:SIMILAR_TO]->(b)
    WHERE (a.file_path STARTS WITH 'internal/' OR a.file_path STARTS WITH 'cmd/')
      AND (b.file_path STARTS WITH 'internal/' OR b.file_path STARTS WITH 'cmd/')
      AND NOT a.file_path ENDS WITH '_test.go' AND NOT b.file_path ENDS WITH '_test.go'
      AND NOT a.file_path CONTAINS 'store/db/' AND NOT b.file_path CONTAINS 'store/db/'
      AND NOT a.file_path CONTAINS 'testdata/' AND NOT b.file_path CONTAINS 'testdata/'
    RETURN a.qn, a.file_path, a.start_line, a.end_line, b.qn, b.file_path, b.start_line, r.jaccard
    ORDER BY r.jaccard DESC LIMIT 1000" 2>/dev/null >"$tmp/similar.json" || true
  similar=$(jq -r '.rows[]? | select((.[7] | tonumber) >= 0.9) | "- `\(.[1]):\(.[2])` \(.[0] | split(".")[-1]) (\((.[3] | tonumber) - (.[2] | tonumber) + 1) lines) ≈ `\(.[5]):\(.[6])` \(.[4] | split(".")[-1]), jaccard \(.[7])"' "$tmp/similar.json" 2>/dev/null || true)
fi

mkdir -p "$(dirname "$out")"
{
  echo "# Quality report"
  echo
  echo "Generated $(date '+%F %H:%M') at $(git rev-parse --short HEAD)$(git diff --quiet || echo ' (dirty tree)'). Tests and generated code are excluded."
  echo
  echo "## Summary"
  echo
  echo "| Check | Findings |"
  echo "|---|---|"
  jq -r '.Issues | group_by(.FromLinter) | .[] | "| \(.[0].FromLinter) | \(length) |"' "$tmp/lint.json"
  echo "| deadcode | $(grep -c 'unreachable func' "$tmp/dead.txt" || true) |"
  if [ -n "$web_tools" ]; then
    echo "| jscpd clones | $(jq -r '.duplicates | "\(length) (" + (group_by(.format) | map("\(.[0].format) \(length)") | join(", ")) + "), \(map(.lines) | add // 0) lines"' "$tmp/jscpd/jscpd-report.json") |"
    echo "| knip (web) | $(jq -r '[.issues[]] | "files \(map(.files | length) | add // 0), dependencies \(map((.dependencies + .devDependencies + .unlisted + .unresolved + .binaries) | length) | add // 0), exports \(map(.exports | length) | add // 0), types \(map(.types | length) | add // 0), duplicate exports \(map(.duplicates | length) | add // 0)"' "$tmp/knip.json") |"
  fi
  if [ -n "$cbm" ]; then
    echo "| similar functions | $(printf '%s' "$similar" | grep -c . || true) |"
  fi
  echo
  echo "## Packages by findings"
  echo
  echo "| Package | Total | Linters |"
  echo "|---|---|---|"
  jq -r '.Issues | map({pkg: (.Pos.Filename | split("/")[:-1] | join("/")), l: .FromLinter})
    | group_by(.pkg) | map({pkg: .[0].pkg, n: length, by: (group_by(.l) | map("\(.[0].l) \(length)") | join(", "))})
    | sort_by(-.n) | .[] | "| `\(.pkg)` | \(.n) | \(.by) |"' "$tmp/lint.json"
  for l in $(jq -r '.Issues | map(.FromLinter) | unique | .[]' "$tmp/lint.json"); do
    echo
    echo "## $l"
    echo
    jq -r --arg l "$l" '.Issues | map(select(.FromLinter == $l)) | sort_by(.Pos.Filename, .Pos.Line) | .[] | "- `\(.Pos.Filename):\(.Pos.Line)` \(.Text | gsub("\n"; " "))"' "$tmp/lint.json"
  done
  echo
  echo "## Unreachable functions (deadcode)"
  echo
  sed 's/^/- /' "$tmp/dead.txt"
  if [ -n "$web_tools" ]; then
    echo
    echo "## Copy-paste (jscpd: Go and web, tests and generated code excluded)"
    echo
    jq -r --arg root "$root/" '.duplicates | sort_by(-.lines, .firstFile.name) | .[]
      | "- \(.lines) lines `\(.firstFile.name | ltrimstr($root)):\(.firstFile.start)` = `\(.secondFile.name | ltrimstr($root)):\(.secondFile.start)`"' "$tmp/jscpd/jscpd-report.json"
    echo
    echo "## Unused in web (knip, stock components/ui excluded)"
    for kind in files dependencies devDependencies unlisted unresolved binaries exports types duplicates; do
      list=$(jq -r --arg k "$kind" '.issues[] | .file as $f | (.[$k] // [])[]
        | if type == "array" then "- `web/\($f)` \(map(.name) | join(" = "))"
          elif .line then "- `web/\($f):\(.line)` \(.name)"
          else "- `web/\(.name)`" end' "$tmp/knip.json")
      if [ -n "$list" ]; then
        echo
        echo "### $kind"
        echo
        printf '%s\n' "$list"
      fi
    done
  else
    echo
    echo "jscpd and knip skipped: run bun install in web/."
  fi
  if [ -n "$cbm" ]; then
    echo
    echo "## Similar functions (codebase-memory-mcp, jaccard >= 0.9)"
    echo
    printf '%s\n' "$similar"
  fi
} >"$out"

echo "$out"
