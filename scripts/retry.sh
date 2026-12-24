#!/usr/bin/env bash
# retry CMD...: run a command up to 3 times. CI wraps module downloads in it, as
# the Go module proxy sometimes drops a stream mid-download.
set -uo pipefail
for attempt in 1 2 3; do
  "$@" && exit 0
  code=$?
  echo "retry: attempt $attempt of 3 failed (exit $code): $*" >&2
  [ "$attempt" = 3 ] || sleep "${RETRY_DELAY:-10}"
done
exit "$code"
