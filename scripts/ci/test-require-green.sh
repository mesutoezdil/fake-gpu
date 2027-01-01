#!/usr/bin/env bash
# scripts/release/require-green.sh accepts a commit only when every required
# check passed. Runs against a stand-in for gh.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/test/lib/common.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

cat > "$WORK/gh" <<'STUB'
#!/usr/bin/env bash
cat "$RUNS"
STUB
chmod +x "$WORK/gh"
export PATH="$WORK:$PATH" RUNS="$WORK/runs"
check() { "$ROOT/scripts/release/require-green.sh" o/r abc > "$WORK/out" 2>&1; }
printf 'lint\tcompleted\tsuccess\t1\nunit-and-docker-result\tcompleted\tsuccess\t1\nclusters-result\tcompleted\tsuccess\t1\nunit (x)\tcompleted\tfailure\t1\n' > "$RUNS"
check || fail 'green checks were refused' "$(cat "$WORK/out")"
pass 'a commit with every required check passed is accepted'

printf 'lint\tcompleted\tsuccess\t1\nunit-and-docker-result\tcompleted\tsuccess\t1\n' > "$RUNS"
if check; then fail 'a missing check was accepted'; fi
grep -q 'no run of clusters-result' "$WORK/out" || fail 'the missing check was not named' "$(cat "$WORK/out")"
pass 'a required check that never ran is refused'

printf 'lint\tcompleted\tsuccess\t1\nunit-and-docker-result\tin_progress\tnone\t1\nclusters-result\tcompleted\tfailure\t1\n' > "$RUNS"
if check; then fail 'unfinished or failed checks were accepted'; fi
grep -q 'unit-and-docker-result on abc is in_progress' "$WORK/out" || fail 'the pending check was not named' "$(cat "$WORK/out")"
pass 'pending and failed checks are refused'

printf 'lint\tcompleted\tsuccess\t1\nunit-and-docker-result\tcompleted\tsuccess\t1\nclusters-result\tcompleted\tfailure\t1\nclusters-result\tcompleted\tsuccess\t2\n' > "$RUNS"
check || fail 'a rerun that passed was refused' "$(cat "$WORK/out")"
pass 'a check counts by its latest run'
