#!/usr/bin/env bash
# Build the release images and the Helm chart, and optionally publish them.
#
#   scripts/build-images.sh [--push] [dra|node|mock|exporter|driver|chart ...]
#   scripts/build-images.sh [--push] --arch ARCH PART ...
#   scripts/build-images.sh [--push] --merge [PART ...]
#   scripts/build-images.sh --missing [PART ...]
#
# Without names it builds everything. Versions come from scripts/release.env.
# --push never replaces a tag: it checks every tag first and publishes only
# after all builds have succeeded. It can be run again after a partial publish:
# a tag the registry already has is kept, with its digest printed, and only what
# is missing is built and pushed. The git tag vX.Y.Z is what makes a version
# final, so --push refuses once it exists; the release workflow creates it last.
#
# The release workflow splits the publish across jobs instead: --missing lists
# what the registry lacks, --arch builds one architecture of each part on a
# machine of that architecture and, with --push, pushes it by digest only (no tag)
# and records the digest in DIGESTS, and --merge joins the digests of every
# architecture into the release tag, then packages and pushes the chart. Without
# --push both only build and print what they would do.
#
#   CONTAINER_RUNTIME  podman (default when installed) or docker. Docker builds
#                      either way. Publishing needs podman, which keeps both
#                      architectures in one tag, and skopeo, which asks the
#                      registry about tags.
#   DIGESTS            where --arch writes and --merge reads digests, default tmp/digests
#   ARCHES             default "amd64 arm64" with podman, this machine's with docker
#   IMAGE_REGISTRY     default ghcr.io/mesutoezdil
#   REGISTRY_AUTHFILE  registry credentials for podman and helm
#   RELEASE_REMOTE     git remote that holds the release tags, default origin
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source "$ROOT/scripts/release.env"

die() { echo "build-images: $*" >&2; exit 1; }

push=false
missing=false
merge=false
only_arch=
parts=()
while [ $# -gt 0 ]; do
    case $1 in
        --push) push=true ;;
        --missing) missing=true ;;
        --merge) merge=true ;;
        --arch)
            [ $# -ge 2 ] || die "--arch needs amd64 or arm64"
            only_arch=$2
            shift
            ;;
        dra | node | mock | exporter | driver | chart) parts+=("$1") ;;
        *) die "unknown argument $1; see the top of this script" ;;
    esac
    shift
done
case $only_arch in '' | amd64 | arm64) ;; *) die "--arch is amd64 or arm64, not $only_arch" ;; esac
[ -z "$only_arch" ] || ! $merge || die "--arch and --merge are separate steps"
[ -z "$only_arch" ] || ! $missing || die "--arch and --missing are separate steps"
! $merge || ! $missing || die "--merge and --missing are separate steps"
[ ${#parts[@]} -gt 0 ] || parts=(dra node mock exporter driver chart)
if [ -n "$only_arch" ]; then
    for part in "${parts[@]}"; do [ "$part" != chart ] || die "the chart has no architecture"; done
fi
DIGESTS=${DIGESTS:-$ROOT/tmp/digests}
# check: ask the registry and the remote what is already released.
check=$push
! $missing || check=true

runtime=${CONTAINER_RUNTIME:-$(command -v podman >/dev/null && echo podman || echo docker)}
if [ -n "$only_arch" ] || $merge || $missing; then
    runtime=docker
    arches=${ARCHES:-amd64 arm64}
    [ -z "$only_arch" ] || arches=$only_arch
elif [ "$runtime" = podman ]; then
    arches=${ARCHES:-amd64 arm64}
else
    if $push; then die "--push needs podman"; fi
    arches=${ARCHES:-$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')}
    [[ $arches != *' '* ]] || die "docker keeps one architecture per tag; set ARCHES to one"
fi

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

ref() {
    case $1 in
        dra) echo "$DRA_IMAGE" ;;
        node) echo "$NODE_IMAGE" ;;
        mock) echo "$MOCK_IMAGE" ;;
        exporter) echo "$EXPORTER_IMAGE" ;;
        driver) echo "$DRIVER_IMAGE" ;;
        chart) echo "$IMAGE_REGISTRY/fake-gpu:$CHART_VERSION" ;;
    esac
}

# published REF: the registry has this tag. Anything but a clear yes or no
# (no network, no permission) stops the release.
published() {
    local answer
    if answer=$(skopeo inspect --raw "docker://$1" 2>&1); then return 0; fi
    case $answer in
        *'manifest unknown'* | *'name unknown'*) return 1 ;;
        *) die "cannot tell whether $1 is published: $answer" ;;
    esac
}

# tag_released: the git tag of this version exists on the remote.
tag_released() {
    local out
    if out=$(git -C "$ROOT" ls-remote --tags "${RELEASE_REMOTE:-origin}" "refs/tags/v$RELEASE_VERSION" 2>&1); then
        [ -n "$out" ]
    else
        die "cannot tell whether tag v$RELEASE_VERSION exists: $out"
    fi
}

# digest REF: the manifest digest the registry serves for the tag.
digest() {
    skopeo inspect --format '{{.Digest}}' "docker://$1"
}

# The chart must install the images this release builds.
chart_matches_release() {
    local rendered image
    rendered=$(helm template fake-gpu "$ROOT/charts/fake-gpu" --namespace fake-gpu --kube-version 1.37.0)
    for image in "$MOCK_IMAGE" "$DRA_IMAGE" "$EXPORTER_IMAGE"; do
        grep -Fq "${image#"$IMAGE_REGISTRY"/}" <<< "$rendered" ||
            die "charts/fake-gpu does not install $image from scripts/release.env"
    done
    grep -Fxq "version: $CHART_VERSION" "$ROOT/charts/fake-gpu/Chart.yaml" ||
        die "charts/fake-gpu/Chart.yaml is not version $CHART_VERSION"
}

# image ARCH REF BUILD-ARGUMENT...
image() {
    local arch=$1 ref=$2
    shift 2
    echo "==> $ref ($arch)"
    if [ -n "$only_arch" ]; then
        local machine meta=$WORK/meta.json digest
        docker buildx build --platform "linux/$arch" --provenance=false --load --tag "$ref" "$@"
        machine=$(docker run --rm --platform "linux/$arch" --entrypoint uname "$ref" -m)
        case $arch-$machine in
            amd64-x86_64 | arm64-aarch64) ;;
            *) die "$ref for $arch has programs for $machine" ;;
        esac
        mkdir -p "$DIGESTS"
        if $push; then
            # Without a tag nothing can be installed from it until --merge names it.
            docker buildx build --platform "linux/$arch" --provenance=false --metadata-file "$meta" \
                --output "type=image,name=${ref%:*},push-by-digest=true,name-canonical=true,push=true" "$@"
            digest=$(sed -n 's/.*"containerimage.digest": *"\([^"]*\)".*/\1/p' "$meta")
            [[ $digest == sha256:* ]] || die "no digest came back for $ref ($arch)"
        else
            digest=$(docker image inspect --format '{{.Id}}' "$ref")
        fi
        echo "$digest" > "$DIGESTS/$current_part-$arch"
    elif [ "$runtime" = podman ]; then
        # Podman 4.9 mixes the platforms up when a Dockerfile names two.
        local archive=$WORK/image.tar id machine
        docker buildx build --platform "linux/$arch" --provenance=false --output "type=oci,dest=$archive" "$@"
        id=$(podman pull --quiet --platform "linux/$arch" "oci-archive:$archive")
        rm "$archive"
        machine=$(podman run --rm --platform "linux/$arch" --entrypoint uname "$id" -m)
        case $arch-$machine in
            amd64-x86_64 | arm64-aarch64) ;;
            *) die "$ref for $arch has programs for $machine" ;;
        esac
        podman manifest add "$ref" "containers-storage:$id"
    else
        # Attestations would turn the tag into an index kind cannot load.
        docker buildx build --platform "linux/$arch" --provenance=false --load --tag "$ref" "$@"
    fi
}

# amd_source NAME REPOSITORY COMMIT: check AMD's source out once.
amd_source() {
    local dir=$WORK/$1
    [ ! -d "$dir" ] || return 0
    git init --quiet "$dir"
    git -C "$dir" fetch --quiet --depth 1 "https://github.com/$2" "$3"
    git -C "$dir" checkout --quiet FETCH_HEAD
}

# amd_program ARCH SOURCE PACKAGE OUTPUT LDFLAGS
amd_program() {
    (cd "$WORK/$2" && CGO_ENABLED=0 GOOS=linux GOARCH=$1 GOTOOLCHAIN=auto \
        go build -trimpath -ldflags "-s -w $5" -o "$4" "./cmd/$3")
}

build() {
    local part=$1 arch=$2 context=$WORK/$1-$2
    current_part=$part
    case $part in
        dra)
            amd_source dra-src ROCm/k8s-gpu-dra-driver "$DRA_COMMIT"
            mkdir "$context"
            for program in gpu-kubeletplugin webhook; do
                amd_program "$arch" dra-src "$program" "$context/$program" "-X main.version=$DRA_VERSION"
            done
            cp "$WORK/dra-src/LICENSE" "$context/"
            image "$arch" "$DRA_IMAGE" --build-arg "UPSTREAM_COMMIT=$DRA_COMMIT" \
                -f "$ROOT/deploy/dra/image/Dockerfile" "$context"
            ;;
        node)
            amd_source toolkit-src ROCm/container-toolkit "$TOOLKIT_COMMIT"
            mkdir -p "$context/bin"
            local stamp="-X main.Version=$TOOLKIT_VERSION -X main.GitCommit=$TOOLKIT_COMMIT"
            amd_program "$arch" toolkit-src container-runtime "$context/bin/amd-container-runtime" "$stamp"
            amd_program "$arch" toolkit-src amd-ctk "$context/bin/amd-ctk" "$stamp"
            cp "$WORK/toolkit-src/LICENSE" "$context/TOOLKIT-LICENSE"
            cp "$ROOT"/deploy/kind-node/*.toml "$context/"
            image "$arch" "$NODE_IMAGE" -f "$ROOT/deploy/kind-node/Dockerfile" "$context"
            ;;
        mock) image "$arch" "$MOCK_IMAGE" -f "$ROOT/Dockerfile" "$ROOT" ;;
        exporter) image "$arch" "$EXPORTER_IMAGE" -f "$ROOT/deploy/metrics-exporter/Dockerfile" "$ROOT" ;;
        driver) image "$arch" "$DRIVER_IMAGE" -f "$ROOT/deploy/driver-mock/Dockerfile" "$ROOT" ;;
    esac
}

if $check && tag_released; then
    die "v$RELEASE_VERSION is released; raise the version with scripts/release/bump.sh"
fi

todo=()
for part in "${parts[@]}"; do
    if [ "$part" = chart ]; then chart_matches_release; fi
    # --arch was told by --missing what to build, and must leave a digest for each.
    if $check && [ -z "$only_arch" ] && published "$(ref "$part")"; then
        # AMD's driver changes only with its pins, so its tag outlives releases.
        # Any other tag was pushed by an earlier run of this version that stopped
        # before the git tag: keep what is there and finish the rest.
        echo "==> $(ref "$part") is already published, keeping it ($(digest "$(ref "$part")"))" >&2
        continue
    fi
    todo+=("$part")
done

if $missing; then
    printf '%s\n' ${todo[@]+"${todo[@]}"}
    exit 0
fi

if $merge; then
    for part in ${todo[@]+"${todo[@]}"}; do
        [ "$part" != chart ] || continue
        sources=()
        for arch in $arches; do
            [ -s "$DIGESTS/$part-$arch" ] || die "no $arch digest for $part in $DIGESTS"
            sources+=("$(ref "$part" | sed 's/:[^:/]*$//')@$(cat "$DIGESTS/$part-$arch")")
        done
        echo "==> $(ref "$part") from ${sources[*]}"
        if $push; then docker buildx imagetools create --tag "$(ref "$part")" "${sources[@]}"; fi
    done
    # The chart goes last: it must not be installable before its images are.
    for part in ${todo[@]+"${todo[@]}"}; do
        [ "$part" = chart ] || continue
        helm package "$ROOT/charts/fake-gpu" --destination "$ROOT/tmp/release"
        if $push; then
            helm push "$ROOT/tmp/release/fake-gpu-$CHART_VERSION.tgz" "oci://$IMAGE_REGISTRY" \
                ${REGISTRY_AUTHFILE:+--registry-config "$REGISTRY_AUTHFILE"}
        fi
    done
    exit 0
fi

for part in ${todo[@]+"${todo[@]}"}; do
    if [ "$part" = chart ]; then
        helm package "$ROOT/charts/fake-gpu" --destination "$ROOT/tmp/release"
        continue
    fi
    # A manifest list left by an earlier build would keep its old entries.
    if [ "$runtime" = podman ] && [ -z "$only_arch" ]; then
        ! podman manifest exists "$(ref "$part")" || podman manifest rm "$(ref "$part")"
        podman manifest create "$(ref "$part")"
    fi
    for arch in $arches; do build "$part" "$arch"; done
done

# The chart goes last: it must not be installable before its images are.
# Without --push the images go to a directory, so a trial covers this step too.
[ -z "$only_arch" ] || exit 0
for part in ${todo[@]+"${todo[@]}"}; do
    if [ "$part" = chart ] || [ "$runtime" != podman ]; then continue; fi
    if $push; then target=docker://$(ref "$part"); else target=dir:$WORK/trial; fi
    podman manifest push --all "$(ref "$part")" "$target"
    rm -rf "$WORK/trial"
done
$push || exit 0
for part in ${todo[@]+"${todo[@]}"}; do
    [ "$part" != chart ] || helm push "$ROOT/tmp/release/fake-gpu-$CHART_VERSION.tgz" "oci://$IMAGE_REGISTRY" \
        ${REGISTRY_AUTHFILE:+--registry-config "$REGISTRY_AUTHFILE"}
done
