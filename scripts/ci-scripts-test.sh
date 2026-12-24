#!/usr/bin/env bash
# ci-scripts-test: checks check-release-tag.sh and retry.sh against fixtures.
set -euo pipefail
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

printf 'version: 9.9.9\nappVersion: "0.2.0"\n' >"$tmp/quoted.yaml"
printf 'version: 9.9.9\nappVersion: 0.2.0 # comment\n' >"$tmp/plain.yaml"
printf 'version: 9.9.9\nappVersion: "0.1.0"\n' >"$tmp/old.yaml"
printf 'version: 0.2.0\n' >"$tmp/missing.yaml"

# expect pass|fail NAME CMD...
expect() {
  local want=$1 name=$2 got=pass
  shift 2
  "$@" >"$tmp/out" 2>&1 || got=fail
  [ "$got" = "$want" ] || { echo "FAIL $name: want $want, got $got"; cat "$tmp/out"; exit 1; }
  echo "ok   $name"
}
tag() { bash check-release-tag.sh "$@"; }

expect pass "tag equals both charts" tag v0.2.0 "$tmp/quoted.yaml" "$tmp/plain.yaml"
expect fail "second chart disagrees" tag v0.2.0 "$tmp/quoted.yaml" "$tmp/old.yaml"
grep -q 'old.yaml.*0\.1\.0' "$tmp/out" || { echo "FAIL: message does not name the chart"; cat "$tmp/out"; exit 1; }
expect fail "first chart disagrees" tag v0.2.0 "$tmp/old.yaml" "$tmp/quoted.yaml"
expect fail "prerelease of the version" tag v0.2.0-rc1 "$tmp/quoted.yaml"
expect fail "dots are literal" tag v0x2.0 "$tmp/quoted.yaml"
expect fail "tag without the v" tag 0.2.0 "$tmp/quoted.yaml"
expect fail "no appVersion" tag v0.2.0 "$tmp/missing.yaml"
expect fail "chart file missing" tag v0.2.0 "$tmp/nope.yaml"
expect fail "no charts given" tag v0.2.0

export RETRY_DELAY=0
flaky() { bash retry.sh bash -c 'echo x >>"$0"; [ "$(wc -l <"$0")" -ge "$1" ]' "$tmp/$1" "$1"; }
expect pass "retry passes on the third try" flaky 3
expect fail "retry gives up after three" flaky 4
