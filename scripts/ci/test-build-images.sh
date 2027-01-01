#!/usr/bin/env bash
# build-images.sh --push must never replace a published tag, must not publish
# anything before every tag is known, may resume a release that stopped before
# its git tag, and must refuse one that has it. Runs against stand-ins for
# docker, podman, skopeo and helm, and a local git remote.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/test/lib/common.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

cat > "$WORK/podman" <<'STUB'
#!/usr/bin/env bash
echo "podman $*" >> "$CALLS"
case $* in
    'manifest exists'*) exit 1 ;;
    pull*) # the archive is there now and need not be later
        [ -f "${5#oci-archive:}" ] && echo "id-$4" ;;
    *run*arm64*) echo "${ARM_MACHINE:-aarch64}" ;;
    *run*) echo x86_64 ;;
esac
STUB
cat > "$WORK/docker" <<'STUB'
#!/usr/bin/env bash
echo "docker $*" >> "$CALLS"
for arg; do case $arg in type=oci,dest=*) : > "${arg#type=oci,dest=}" ;; esac; done
case $* in
    'image inspect'*) echo sha256:local ;;
    run*arm64*) echo "${ARM_MACHINE:-aarch64}" ;;
    run*) echo x86_64 ;;
esac
while [ $# -gt 0 ]; do
    if [ "$1" = --metadata-file ]; then echo '{"containerimage.digest": "sha256:pushed"}' > "$2"; fi
    shift
done
STUB
cat > "$WORK/skopeo" <<'STUB'
#!/usr/bin/env bash
case $* in
    *$TAKEN*) echo '{}' ;;
    *) echo "Error: $REGISTRY_SAYS" >&2; exit 1 ;;
esac
STUB
cat > "$WORK/helm" <<'STUB'
#!/bin/sh
echo "helm $*" >> "$CALLS"
STUB
chmod +x "$WORK/podman" "$WORK/docker" "$WORK/skopeo" "$WORK/helm"
version=$(sed -n 's/^RELEASE_VERSION=//p' "$ROOT/scripts/release.env")
git init -q --bare "$WORK/free"
git init -q --bare "$WORK/released"
git init -q "$WORK/seed"
git -C "$WORK/seed" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m seed
git -C "$WORK/seed" tag "v$version"
git -C "$WORK/seed" push -q "$WORK/released" "v$version"
export PATH="$WORK:$PATH" CALLS="$WORK/calls" CONTAINER_RUNTIME=podman

# release TAKEN ANSWER PART...: TAKEN is a published tag, ANSWER what the
# registry says about any other.
release() {
    : > "$CALLS"
    RELEASE_REMOTE=${REMOTE:-$WORK/free} TAKEN=$1 REGISTRY_SAYS=$2 "$ROOT/scripts/build-images.sh" --push "${@:3}" > "$WORK/out" 2>&1
}
changed_nothing() { ! grep -Eq 'build|push' "$CALLS"; }

release none 'manifest unknown' mock driver || fail 'a new version was refused' "$(cat "$WORK/out")"
[ "$(grep -c '^docker buildx build' "$CALLS")" = 4 ] || fail 'expected two images for two architectures' "$(cat "$CALLS")"
[ "$(grep -c '^podman manifest push' "$CALLS")" = 2 ] || fail 'expected two pushes' "$(cat "$CALLS")"
[ "$(grep -n '^docker buildx build' "$CALLS" | tail -1 | cut -d: -f1)" -lt \
    "$(grep -n 'manifest push' "$CALLS" | head -1 | cut -d: -f1)" ] || fail 'pushed before all builds were done' "$(cat "$CALLS")"
pass 'a new version is built, then pushed'

if ARM_MACHINE=x86_64 release none 'manifest unknown' mock; then fail 'an arm64 image with x86 programs was accepted'; fi
if grep -q 'manifest push' "$CALLS"; then fail 'pushed an image of the wrong architecture' "$(cat "$CALLS")"; fi
pass 'an image with programs for another architecture stops the release'

: > "$CALLS"
"$ROOT/scripts/build-images.sh" mock > "$WORK/out" 2>&1 || fail 'the trial failed' "$(cat "$WORK/out")"
if grep -q 'docker://\|^helm push' "$CALLS"; then fail 'published without --push' "$(cat "$CALLS")"; fi
grep -q 'manifest push.* dir:' "$CALLS" || fail 'the trial skipped the push' "$(cat "$CALLS")"
pass 'a trial pushes to a directory, not to the registry'

release fake-gpu-driver: 'manifest unknown' mock driver || fail 'an earlier partial publish could not be resumed' "$(cat "$WORK/out")"
if grep -Eq '(build|push).*fake-gpu-driver' "$CALLS"; then fail 'a published image was rebuilt or pushed again' "$(cat "$CALLS")"; fi
grep -q 'push.*fake-gpu:v' "$CALLS" || fail 'the missing image was not pushed' "$(cat "$CALLS")"
pass 'a partial publish is resumed: published tags are kept, the rest is pushed'

release ghcr.io 'manifest unknown' mock driver || fail 'a complete publish could not be repeated' "$(cat "$WORK/out")"
changed_nothing || fail 'built or pushed when everything was published' "$(cat "$CALLS")"
pass 'a complete publish without the git tag has nothing left to push'

if REMOTE=$WORK/released release none 'manifest unknown' mock; then fail 'a released version was published again'; fi
changed_nothing || fail 'built or pushed for a released version' "$(cat "$CALLS")"
pass 'an existing git tag stops the release before anything is built'

if REMOTE=$WORK/missing release none 'manifest unknown' mock; then fail 'published without knowing whether the git tag exists'; fi
changed_nothing || fail 'built or pushed without an answer about the git tag' "$(cat "$CALLS")"
pass 'an unclear answer about the git tag stops the release'

if release none 'unauthorized' mock; then fail 'pushed without knowing whether the tag exists'; fi
changed_nothing || fail 'built or pushed without an answer from the registry' "$(cat "$CALLS")"
pass 'an unclear answer from the registry stops the release'

release amd-gpu-dra-driver: 'manifest unknown' dra mock || fail 'the unchanged DRA image stopped the release' "$(cat "$WORK/out")"
if grep -Eq '(build|push).*amd-gpu-dra-driver' "$CALLS"; then fail 'the published DRA image was replaced' "$(cat "$CALLS")"; fi
pass 'the DRA driver image outlives releases'

# --missing, --arch and --merge are the release workflow's split of the publish.
missing=$(RELEASE_REMOTE=$WORK/free TAKEN=fake-gpu-driver: REGISTRY_SAYS='manifest unknown' "$ROOT/scripts/build-images.sh" --missing mock driver)
[ "$missing" = mock ] || fail 'the registry already has the driver; expected only mock' "$missing"
pass '--missing lists only what the registry lacks'

export DIGESTS=$WORK/digests
: > "$CALLS"
RELEASE_REMOTE=$WORK/free CONTAINER_RUNTIME=docker REGISTRY_SAYS='manifest unknown' TAKEN=none \
    "$ROOT/scripts/build-images.sh" --push --arch arm64 mock > "$WORK/out" 2>&1 || fail 'a per-architecture push failed' "$(cat "$WORK/out")"
grep -q 'push-by-digest=true.*push=true' "$CALLS" || fail 'the image was not pushed by digest' "$(cat "$CALLS")"
if grep -q -- '--tag .*--output\|imagetools' "$CALLS"; then fail 'a tag was pushed before the merge' "$(cat "$CALLS")"; fi
[ "$(cat "$DIGESTS/mock-arm64")" = sha256:pushed ] || fail 'the digest was not recorded' "$(cat "$DIGESTS/mock-arm64")"
pass '--arch --push pushes by digest and records it'

if ARM_MACHINE=x86_64 CONTAINER_RUNTIME=docker "$ROOT/scripts/build-images.sh" --arch arm64 driver > "$WORK/out" 2>&1; then
    fail 'an arm64 image with x86 programs was accepted'
fi
pass '--arch checks the programs of the image'

echo sha256:amd > "$DIGESTS/mock-amd64"
: > "$CALLS"
RELEASE_REMOTE=$WORK/free TAKEN=none REGISTRY_SAYS='manifest unknown' \
    "$ROOT/scripts/build-images.sh" --push --merge mock > "$WORK/out" 2>&1 || fail 'the merge failed' "$(cat "$WORK/out")"
grep -q "imagetools create --tag .*fake-gpu:v.* .*fake-gpu@sha256:amd .*fake-gpu@sha256:pushed" "$CALLS" || fail 'the digests were not merged into the tag' "$(cat "$CALLS")"
pass '--merge names the digests of both architectures as the tag'

rm "$DIGESTS/mock-amd64"
: > "$CALLS"
if RELEASE_REMOTE=$WORK/free TAKEN=none REGISTRY_SAYS='manifest unknown' "$ROOT/scripts/build-images.sh" --push --merge mock > "$WORK/out" 2>&1; then
    fail 'merged with an architecture missing'
fi
changed_nothing || fail 'tagged with an architecture missing' "$(cat "$CALLS")"
pass '--merge needs every architecture'

: > "$CALLS"
if RELEASE_REMOTE=$WORK/released TAKEN=none REGISTRY_SAYS='manifest unknown' "$ROOT/scripts/build-images.sh" --push --merge mock > "$WORK/out" 2>&1; then
    fail 'merged for a released version'
fi
changed_nothing || fail 'tagged for a released version' "$(cat "$CALLS")"
pass '--merge stops once the git tag exists'
