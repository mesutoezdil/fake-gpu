#!/usr/bin/env bash
# Decide whether a change needs a suite, and write code=true|false to
# $GITHUB_OUTPUT. Pushes and manual runs always need it. A pull request does
# not when every file it changes is one the suite cannot see.
#
#   scripts/ci/changed.sh unit       docs, licenses and demos that only document
#   scripts/ci/changed.sh clusters   the same, plus the examples the clusters skip
#
# Skipped jobs count as passed, so a required check that needs this still reports.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

suite=${1:?usage: changed.sh unit|clusters}
ignored='\.md$|^docs/|^mkdocs\.yml$|^scripts/docs/|^scripts/check-links\.py$|^demo/openshift-local/|^demo/spur/|^LICENSE|^LICENSES/|^NOTICE$'
case $suite in
    unit) ;;
    clusters) ignored+='|^examples/captured/|^examples/hip-cpu/' ;;
    *) echo "unknown suite $suite" >&2; exit 1 ;;
esac

code=true
if [ "${EVENT_NAME:-}" = pull_request ]; then
    files=$(git diff --name-only "${BASE_SHA:?}" HEAD)
    if [ -n "$files" ] && ! grep -Evq "$ignored" <<< "$files"; then code=false; fi
    echo "changed files:"
    echo "$files"
fi
echo "code=$code"
echo "code=$code" >> "${GITHUB_OUTPUT:-/dev/null}"
