#!/usr/bin/env bash
# build-images.sh --push must never replace a published tag, and must not
# publish anything before every tag is known to be free. Runs against stand-ins
# for podman and helm that only write down what they are asked to do.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/test/lib/common.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

cat > "$WORK/podman" <<'STUB'
#!/usr/bin/env bash
echo "podman $*" >> "$CALLS"
case "$1 $2" in
    'manifest inspect')
        case $3 in
            *$TAKEN*) echo '{}' ;;
            *) echo "Error: $REGISTRY_SAYS" >&2; exit 125 ;;
        esac ;;
    'manifest exists') exit 1 ;;
esac
STUB
cat > "$WORK/helm" <<'STUB'
#!/bin/sh
echo "helm $*" >> "$CALLS"
STUB
chmod +x "$WORK/podman" "$WORK/helm"
export PATH="$WORK:$PATH" CALLS="$WORK/calls" CONTAINER_RUNTIME=podman

# release TAKEN ANSWER PART...: TAKEN is a published tag, ANSWER what the
# registry says about any other.
release() {
    : > "$CALLS"
    TAKEN=$1 REGISTRY_SAYS=$2 "$ROOT/scripts/build-images.sh" --push "${@:3}" > "$WORK/out" 2>&1
}
changed_nothing() { ! grep -Eq 'build|push' "$CALLS"; }

release none 'manifest unknown' mock driver || fail 'a new version was refused' "$(cat "$WORK/out")"
[ "$(grep -c '^podman build' "$CALLS")" = 4 ] || fail 'expected two images for two architectures' "$(cat "$CALLS")"
[ "$(grep -c '^podman manifest push' "$CALLS")" = 2 ] || fail 'expected two pushes' "$(cat "$CALLS")"
[ "$(grep -n '^podman build' "$CALLS" | tail -1 | cut -d: -f1)" -lt \
    "$(grep -n 'manifest push' "$CALLS" | head -1 | cut -d: -f1)" ] || fail 'pushed before all builds were done' "$(cat "$CALLS")"
pass 'a new version is built, then pushed'

if release fake-gpu-driver: 'manifest unknown' mock driver; then fail 'a published tag was replaced' "$(cat "$CALLS")"; fi
changed_nothing || fail 'built or pushed next to a published tag' "$(cat "$CALLS")"
pass 'a published tag stops the release before anything is built'

if release none 'unauthorized' mock; then fail 'pushed without knowing whether the tag exists'; fi
changed_nothing || fail 'built or pushed without an answer from the registry' "$(cat "$CALLS")"
pass 'an unclear answer from the registry stops the release'

release amd-gpu-dra-driver: 'manifest unknown' dra mock || fail 'the unchanged DRA image stopped the release' "$(cat "$WORK/out")"
if grep -Eq '(build|push).*amd-gpu-dra-driver' "$CALLS"; then fail 'the published DRA image was replaced' "$(cat "$CALLS")"; fi
pass 'the DRA driver image outlives releases'
