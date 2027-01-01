#!/usr/bin/env bash
# scripts/release/bump.sh moves every place that names the version together, and
# --check notices when one is left behind. Runs on a copy of the files it edits.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/test/lib/common.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

for file in scripts/release.env charts/fake-gpu/Chart.yaml docs/guides/install.md; do
    mkdir -p "$WORK/$(dirname "$file")"
    cp "$ROOT/$file" "$WORK/$file"
done
export RELEASE_ROOT=$WORK
bump=$ROOT/scripts/release/bump.sh
old=$(sed -n 's/^RELEASE_VERSION=//p' "$WORK/scripts/release.env")

"$bump" --check > "$WORK/out" 2>&1 || fail 'the repository disagrees with itself' "$(cat "$WORK/out")"
pass 'the places agree on the current version'

"$bump" 9.8.7 > "$WORK/out" 2>&1 || fail 'a newer version was refused' "$(cat "$WORK/out")"
has "$WORK/scripts/release.env" 'RELEASE_VERSION=9.8.7'
has "$WORK/charts/fake-gpu/Chart.yaml" 'version: 9.8.7'
has "$WORK/charts/fake-gpu/Chart.yaml" 'appVersion: v9.8.7'
has "$WORK/docs/guides/install.md" 'The current release is 9.8.7,'
lacks "$WORK/scripts/release.env" "$old"
"$bump" --check > /dev/null || fail 'the bumped files disagree'
pass 'a bump changes every place'

for bad in 9.8.7 9.8.6 1.0 v9.9.9 9.9.9-rc1 01.2.3; do
    if "$bump" "$bad" > /dev/null 2>&1; then fail "version $bad was accepted"; fi
done
has "$WORK/scripts/release.env" 'RELEASE_VERSION=9.8.7'
pass 'the same, an older or a malformed version is refused'

sed -E 's/^appVersion: .*/appVersion: v1.0.0/' "$WORK/charts/fake-gpu/Chart.yaml" > "$WORK/chart.new"
mv "$WORK/chart.new" "$WORK/charts/fake-gpu/Chart.yaml"
if "$bump" --check > /dev/null 2>&1; then fail 'a stale appVersion was not noticed'; fi
if "$bump" 9.9.9 > /dev/null 2>&1; then fail 'bumped from files that disagree'; fi
pass 'a place left behind fails the check'
