#!/usr/bin/env bash
# check-release-tag TAG CHART_YAML...: fail unless TAG is v<appVersion> of every
# chart. A chart's appVersion is its default image tag, so a release whose tag
# differs would leave the chart pointing at an image that release never published.
set -euo pipefail
[ $# -ge 2 ] || { echo "usage: $0 TAG CHART_YAML..." >&2; exit 2; }
tag=$1
shift
status=0
for chart in "$@"; do
  app=$(sed -nE 's/^appVersion:[[:space:]]*"?([^"#[:space:]]+).*/\1/p' "$chart")
  if [ -z "$app" ] || [ "$tag" != "v$app" ]; then
    echo "tag $tag does not match $chart appVersion '$app'" >&2
    status=1
  fi
done
exit "$status"
