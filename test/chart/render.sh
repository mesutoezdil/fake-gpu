# shellcheck shell=bash
# Rendering helpers for the checks in this directory.
source "$ROOT/test/lib/common.sh"
CHART=$ROOT/charts/fake-gpu
OUT=$(mktemp -d)
trap 'rm -rf "$OUT"' EXIT

# render NAME [HELM ARGS...]: render into $OUT/NAME, or fail.
render() {
    local name=$1
    shift
    helm template fake-gpu "$CHART" -n amd-mock "$@" > "$OUT/$name" 2> "$OUT/err" || fail "render $name" "$(cat "$OUT/err")"
}

# rejects TEXT [HELM ARGS...]: rendering fails and the error contains TEXT.
rejects() {
    local text=$1
    shift
    if helm template fake-gpu "$CHART" -n amd-mock "$@" > /dev/null 2> "$OUT/err"; then fail "accepted: $*"; fi
    has "$OUT/err" "$text"
}
