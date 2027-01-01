#!/usr/bin/env bash
# scripts/release/bump.sh moves every place that names the version together, and
# --check notices when one is left behind. Runs on a copy of the files it edits.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/test/lib/common.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

for file in scripts/release.env charts/fake-gpu/Chart.yaml docs/guides/install.md README.md; do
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
has "$WORK/docs/guides/install.md" 'fake-gpu --version 9.8.7'
has "$WORK/README.md" 'fake-gpu --version 9.8.7'
lacks "$WORK/scripts/release.env" "$old"
# shellcheck disable=SC2016 # the literal text of the assignment
has "$WORK/scripts/release.env" 'CHART_VERSION=$RELEASE_VERSION'
lacks "$WORK/charts/fake-gpu/Chart.yaml" "$old"
lacks "$WORK/docs/guides/install.md" "release is $old,"
"$bump" --check > /dev/null || fail 'the bumped files disagree'
pass 'a bump changes every place'

# refused VERSION REASON: bump.sh exits non-zero with REASON, and edits nothing.
refused() {
    local before after
    before=$(cat "${FILES[@]}")
    if "$bump" "$1" > "$WORK/out" 2>&1; then fail "version $1 was accepted"; fi
    has "$WORK/out" "$2"
    after=$(cat "${FILES[@]}")
    [ "$before" = "$after" ] || fail "a refused bump to $1 changed a file"
}
FILES=("$WORK/scripts/release.env" "$WORK/charts/fake-gpu/Chart.yaml" "$WORK/docs/guides/install.md")
refused 9.8.7 'bump: 9.8.7 is not newer than 9.8.7'
refused 9.8.6 'bump: 9.8.6 is not newer than 9.8.7'
refused 0.0.1 'bump: 0.0.1 is not newer than 9.8.7'
refused 9.10.0-rc1 'bump: 9.10.0-rc1 is not X.Y.Z'
refused 01.2.3 'bump: 01.2.3 is not X.Y.Z'
refused 9.9.09 'bump: 9.9.09 is not X.Y.Z'
refused 1.0 'usage: bump.sh X.Y.Z | --check'
refused v9.9.9 'usage: bump.sh X.Y.Z | --check'
pass 'the same, an older or a malformed version is refused for its own reason and edits nothing'

# drifted FILE SED-EXPRESSION REASON: a place drifts; --check names it, and a bump
# refuses to start from files that disagree.
drifted() {
    local file=$1 expr=$2 reason=$3 good
    good=$(cat "$file")
    sed -E "$expr" "$file" > "$file.new"
    cmp -s "$file" "$file.new" && fail "the test did not change $file"
    mv "$file.new" "$file"
    if "$bump" --check > "$WORK/out" 2>&1; then fail "drift not noticed: $reason"; fi
    has "$WORK/out" "$reason"
    if "$bump" 9.9.9 > "$WORK/out" 2>&1; then fail "bumped from files that disagree: $reason"; fi
    has "$WORK/out" "$reason"
    printf '%s\n' "$good" > "$file"
}
drifted "$WORK/charts/fake-gpu/Chart.yaml" 's/^appVersion: .*/appVersion: v1.0.0/' 'Chart.yaml appVersion is not v9.8.7'
drifted "$WORK/charts/fake-gpu/Chart.yaml" 's/^version: .*/version: 1.0.0/' 'Chart.yaml version is not 9.8.7'
drifted "$WORK/docs/guides/install.md" 's/^The current release is [0-9.]+,/The current release is 1.0.0,/' 'install.md does not name release 9.8.7'
drifted "$WORK/scripts/release.env" 's/^CHART_VERSION=.*/CHART_VERSION=1.0.0/' 'CHART_VERSION in scripts/release.env must be'
"$bump" --check > /dev/null || fail 'the restored files disagree'
pass 'a place left behind fails the check, and names the place'
