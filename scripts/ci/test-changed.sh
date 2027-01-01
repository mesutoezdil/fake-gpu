#!/usr/bin/env bash
# scripts/ci/changed.sh decides whether a pull request needs the cluster suites
# and the heavy duplicate ones. Runs on a scratch repository.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/test/lib/common.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/scripts/ci"
cp "$ROOT/scripts/ci/changed.sh" "$WORK/scripts/ci/"
git -C "$WORK" init -q
git -C "$WORK" add -A
git -C "$WORK" -c user.name=t -c user.email=t@example.com commit -q -m base
base=$(git -C "$WORK" rev-parse HEAD)

# decide EVENT LABELS FILE...: what the script says for a change of FILEs.
decide() {
    local event=$1 labels=$2
    shift 2
    git -C "$WORK" reset -q --hard "$base"
    for file; do
        mkdir -p "$WORK/$(dirname "$file")"
        echo x > "$WORK/$file"
    done
    git -C "$WORK" add -A
    git -C "$WORK" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m change
    EVENT_NAME=$event BASE_SHA=$base PR_LABELS=$labels "$WORK/scripts/ci/changed.sh" clusters | grep -E '^(code|full)=' | tr '\n' ' '
}

[ "$(decide pull_request '[]' pkg/profile/x.go)" = 'code=true full=false ' ] || fail 'a code change runs the heavy suites'
[ "$(decide pull_request '["full-ci"]' pkg/profile/x.go)" = 'code=true full=true ' ] || fail 'the label full-ci was ignored'
[ "$(decide pull_request '[]' demo/setup.sh)" = 'code=true full=true ' ] || fail 'a change to the demos skipped their suites'
[ "$(decide pull_request '[]' charts/fake-gpu/values.yaml)" = 'code=true full=true ' ] || fail 'a chart change skipped the heavy suites'
[ "$(decide pull_request '["full-ci"]' docs/a.md)" = 'code=false full=true ' ] || fail 'a docs change started suites'
[ "$(decide push '[]' pkg/profile/x.go)" = 'code=true full=true ' ] || fail 'a push to main skipped the heavy suites'
[ "$(decide schedule '' pkg/profile/x.go)" = 'code=true full=true ' ] || fail 'a scheduled run skipped the heavy suites'
pass 'heavy suites run on main, on schedule, with full-ci and for their own paths'
