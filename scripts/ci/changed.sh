#!/usr/bin/env bash
# Decide whether a change needs a suite, and write code=true|false to
# $GITHUB_OUTPUT. Pushes and manual runs always need it. A pull request does
# not when every file it changes is one the suite cannot see.
#
#   scripts/ci/changed.sh unit       docs, licenses and demos that only document
#   scripts/ci/changed.sh clusters   the same, plus the examples the clusters skip
#
# For clusters it also writes full=true|false: whether the heavy duplicate suites
# run. Pushes, schedules and manual runs always run them. A pull request does when
# it has the label full-ci (PR_LABELS is the JSON list of its label names) or
# changes a file those suites are about.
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

full_paths='^demo/|^charts/|^deploy/|^test/e2e/(demo|dra)/|^scripts/setup-monitoring\.sh$|^scripts/ci/(cluster|image-cache)\.sh$|^\.github/(workflows/(clusters|cluster-suites|build-images)\.yaml|actions/)'

code=true
full=true
if [ "${EVENT_NAME:-}" = pull_request ]; then
    files=$(git diff --name-only "${BASE_SHA:?}" HEAD)
    if [ -n "$files" ] && ! grep -Evq "$ignored" <<< "$files"; then code=false; fi
    full=false
    if grep -Eq "$full_paths" <<< "$files" || grep -Fq '"full-ci"' <<< "${PR_LABELS:-}"; then full=true; fi
    echo "changed files:"
    echo "$files"
fi
echo "code=$code"
echo "code=$code" >> "${GITHUB_OUTPUT:-/dev/null}"
if [ "$suite" = clusters ]; then
    echo "full=$full"
    echo "full=$full" >> "${GITHUB_OUTPUT:-/dev/null}"
fi
