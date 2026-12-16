#!/usr/bin/env bash
# Fails when total statement coverage of internal/ is below the floor.
# Usage: scripts/coverage-check.sh coverage.out [floor]
set -euo pipefail
profile="${1:?coverage profile required}"
floor="${2:-80}"
total="$(go tool cover -func="$profile" | awk '/^total:/ { sub("%", "", $3); print $3 }')"
echo "coverage: ${total}% (floor ${floor}%)"
awk -v t="$total" -v f="$floor" 'BEGIN { exit (t + 0 >= f + 0) ? 0 : 1 }' || {
  echo "coverage ${total}% is below the ${floor}% floor" >&2
  exit 1
}
