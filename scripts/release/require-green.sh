#!/usr/bin/env bash
# Fail unless the checks that main requires have passed on a commit. The release
# workflow runs it before it pushes anything.
#
#   scripts/release/require-green.sh REPOSITORY SHA
#
# A check that reran counts by its latest run. The required names are those of
# the branch protection, see docs/contributing/testing.md.
set -euo pipefail

repo=${1:?usage: require-green.sh REPOSITORY SHA}
sha=${2:?usage: require-green.sh REPOSITORY SHA}
required=(lint unit-and-docker-result clusters-result)

runs=$(gh api --paginate "repos/$repo/commits/$sha/check-runs?per_page=100" \
    --jq '.check_runs[] | [.name, .status, (.conclusion // "none"), .started_at] | @tsv')

bad=0
for name in "${required[@]}"; do
    latest=$(awk -F'\t' -v n="$name" '$1 == n' <<< "$runs" | sort -t$'\t' -k4 | tail -1)
    if [ -z "$latest" ]; then
        echo "require-green: no run of $name on $sha" >&2
        bad=1
    elif [ "$(cut -f2,3 <<< "$latest" | tr '\t' ' ')" != "completed success" ]; then
        echo "require-green: $name on $sha is $(cut -f2,3 <<< "$latest" | tr '\t' ' ')" >&2
        bad=1
    else
        echo "$name passed on $sha"
    fi
done
[ "$bad" = 0 ] || { echo "require-green: wait for CI on $sha, or release a commit whose checks passed" >&2; exit 1; }
