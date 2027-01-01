#!/usr/bin/env bash
# Keep the Docker Hub images the cluster suites pull in a directory of
# docker save archives, so a suite loads them instead of pulling them from a
# registry that limits anonymous pulls. CI caches the directory. Other
# registries are left alone: ECR and ghcr pull as fast as a load.
#
#   scripts/ci/image-cache.sh refs [CATEGORY...]      print "CATEGORY IMAGE"
#   scripts/ci/image-cache.sh fetch DIR               read such lines, save the missing images into DIR
#   scripts/ci/image-cache.sh kind-load DIR CLUSTER CATEGORY...
#
# Categories: device-plugin, bundled (the chart's Prometheus and Grafana) and
# operator (kube-prometheus-stack). An image this machine's architecture lacks
# is left out. Needs docker and zstd, and for refs and kind-load helm and kind.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

cmd=${1:?usage: image-cache.sh refs|fetch|kind-load}
shift

archive() { printf '%s/%s.tar.zst' "$1" "$(printf %s "$2" | sha256sum | cut -c1-24)"; }

chart_images() {
    helm template fake-gpu charts/fake-gpu --namespace fake-gpu --kube-version 1.37.0 "$@" 2>/dev/null |
        grep -oE '^\s*(- )?image: "?[^" ]+' | sed -E 's/.*image: "?//' |
        grep -v "^$IMAGE_REGISTRY/" || true
}

refs() {
    source scripts/release.env
    {
        chart_images | sort -u | sed 's/^/bundled /'
        chart_images --set dra.enabled=false --set devicePlugin.enabled=true | grep k8s-device-plugin | sort -u | sed 's/^/device-plugin /'
        # The first chart setup-monitoring.sh installs is the operator.
        local version
        version=$(grep -oE -m1 -e '--version [0-9.]+' scripts/setup-monitoring.sh | cut -d' ' -f2)
        helm template monitoring oci://ghcr.io/prometheus-community/charts/kube-prometheus-stack --version "$version" \
            --values deploy/metrics-exporter/monitoring-values.yaml --namespace monitoring --kube-version 1.37.0 |
            grep -oE '^\s*(- )?image: "?[^" ]+' | sed -E 's/.*image: "?//' | grep -v '/bats/' | sort -u | sed 's/^/operator /'
    } | grep -E ' docker\.io/' | { if [ $# -gt 0 ]; then grep -E "^($(IFS='|'; echo "$*")) "; else cat; fi; } || true
}

# pull IMAGE: 0 pulled, 1 this machine's architecture has none, 2 gave up.
pull() {
    local attempt out
    for attempt in 1 2 3 4 5 6; do
        out=$(docker pull --quiet "$1" 2>&1) && return 0
        case $out in *'no matching manifest'*) return 1 ;; esac
        echo "pull of $1 failed (attempt $attempt): $out" >&2
        sleep $((attempt * 15))
    done
    return 2
}

fetch() {
    local dir=$1 category image file complete=true status keep=' '
    local platform
    platform=linux/$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
    mkdir -p "$dir"
    : > "$dir/index.new"
    while read -r category image; do
        [ -n "$image" ] || continue
        file=$(archive "$dir" "$image")
        if [ ! -s "$file" ]; then
            status=0
            pull "$image" || status=$?
            if [ $status -eq 1 ]; then echo "$image has no build for this machine, leaving it out"; continue; fi
            if [ $status -ne 0 ]; then complete=false; continue; fi
            # With Docker's containerd image store an index is saved whole, and kind cannot import that.
            { docker save --platform "$platform" "$image" 2>/dev/null || docker save "$image"; } | zstd -T0 -3 -q -f -o "$file.part"
            mv "$file.part" "$file"
        fi
        echo "$category $image" >> "$dir/index.new"
        keep+="$file "
    done
    mv "$dir/index.new" "$dir/index"
    # Archives of images nothing lists any more.
    for file in "$dir"/*.tar.zst; do
        [ ! -e "$file" ] || [[ $keep == *" $file "* ]] || rm -f "$file"
    done
    echo "complete=$complete" >> "${GITHUB_OUTPUT:-/dev/null}"
}

# each_cached DIR CATEGORY...: the images of DIR in those categories.
each_cached() {
    local dir=$1 category image
    shift
    [ -s "$dir/index" ] || return 0
    while read -r category image; do
        case " $* " in *" $category "*) [ ! -s "$(archive "$dir" "$image")" ] || echo "$image" ;; esac
    done < "$dir/index"
}

case $cmd in
    refs) refs "$@" ;;
    fetch) fetch "$1" ;;
    kind-load)
        dir=$1 cluster=$2
        shift 2
        work=tmp/ci/image-cache
        mkdir -p "$work"
        trap 'rm -rf "$work"' EXIT
        # Concurrently: unpacking Grafana takes most of the time. A failed load is not
        # fatal, the kubelet then pulls the image.
        n=0
        while read -r image; do
            n=$((n + 1))
            (
                zstd -dc "$(archive "$dir" "$image")" > "$work/$n.tar" &&
                    kind load image-archive --name "$cluster" "$work/$n.tar" >/dev/null &&
                    echo "loaded $image" || echo "could not load $image" >&2
            ) &
        done < <(each_cached "$dir" "$@")
        wait
        ;;
    *) echo "unknown command $cmd" >&2; exit 1 ;;
esac
