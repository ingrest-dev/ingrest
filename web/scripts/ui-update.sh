#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
names=$(ls src/components/ui/*.tsx | xargs -n1 basename | sed 's/\.tsx$//' | tr '\n' ' ')
bunx --bun shadcn add --overwrite --yes $names
if grep -nE '"[~^][0-9]' package.json; then
  echo "package.json gained version ranges: pin them" >&2
  exit 1
fi
git diff --stat -- src/components/ui src/hooks src/lib src/style.css package.json
