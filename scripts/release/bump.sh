#!/usr/bin/env bash
# Move every place that names the release version to a new one, or check that
# they agree.
#
#   scripts/release/bump.sh X.Y.Z    bump; X.Y.Z must be newer than the current one
#   scripts/release/bump.sh --check  fail when the places disagree
#
# The version is set in scripts/release.env (RELEASE_VERSION, which CHART_VERSION
# and the image tags follow), in charts/fake-gpu/Chart.yaml (version and
# appVersion), in docs/guides/install.md and in the published helm install
# commands of README.md and docs/guides/install.md. scripts/ci/check-repository.py
# covers every image and chart reference elsewhere.
set -euo pipefail
ROOT=${RELEASE_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}
ENV_FILE=$ROOT/scripts/release.env
CHART=$ROOT/charts/fake-gpu/Chart.yaml
INSTALL_DOC=$ROOT/docs/guides/install.md
README=$ROOT/README.md
# The published chart in a helm install command, and its --version.
PUBLISHED='oci:\/\/ghcr\.io\/mesutoezdil\/fake-gpu --version '

die() { echo "bump: $*" >&2; exit 1; }

# field FILE REGEX: the one value the first capture group of REGEX finds.
field() {
    local value
    value=$(sed -nE "s/$2/\\1/p" "$1")
    [ -n "$value" ] && [ "$(wc -l <<< "$value")" -eq 1 ] || die "cannot find exactly one $2 in $1"
    echo "$value"
}

# replace FILE REGEX REPLACEMENT: sed -E on FILE, which must change.
replace() {
    sed -E "s/$2/$3/" "$1" > "$1.new"
    if cmp -s "$1" "$1.new"; then rm "$1.new"; die "$1 has nothing to change"; fi
    mv "$1.new" "$1"
}

current() { field "$ENV_FILE" '^RELEASE_VERSION=([0-9]+\.[0-9]+\.[0-9]+)$'; }

check() {
    local version problems=0
    version=$(current)
    # shellcheck disable=SC2016 # the literal text of the assignment
    [ "$(field "$ENV_FILE" '^CHART_VERSION=(.*)$')" = '$RELEASE_VERSION' ] ||
        { echo "bump: CHART_VERSION in scripts/release.env must be \$RELEASE_VERSION" >&2; problems=1; }
    [ "$(field "$CHART" '^version: (.*)$')" = "$version" ] ||
        { echo "bump: charts/fake-gpu/Chart.yaml version is not $version" >&2; problems=1; }
    [ "$(field "$CHART" '^appVersion: (.*)$')" = "v$version" ] ||
        { echo "bump: charts/fake-gpu/Chart.yaml appVersion is not v$version" >&2; problems=1; }
    [ "$(field "$INSTALL_DOC" '^The current release is ([0-9.]+),.*$')" = "$version" ] ||
        { echo "bump: docs/guides/install.md does not name release $version" >&2; problems=1; }
    local file
    for file in "$README" "$INSTALL_DOC"; do
        [ "$(field "$file" "^.*helm install fake-gpu $PUBLISHED([0-9.]+).*\$")" = "$version" ] ||
            { echo "bump: ${file#"$ROOT"/} does not install release $version" >&2; problems=1; }
    done
    [ $problems -eq 0 ] || exit 1
    echo "bump: all places agree on $version"
}

case ${1:-} in
    --check) [ $# -eq 1 ] || die "usage: bump.sh X.Y.Z | --check"; check ;;
    [0-9]*.[0-9]*.[0-9]*)
        [ $# -eq 1 ] || die "usage: bump.sh X.Y.Z | --check"
        new=$1
        [[ $new =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || die "$new is not X.Y.Z"
        check >/dev/null
        old=$(current)
        [ "$(printf '%s\n%s\n' "$old" "$new" | sort -V | tail -n 1)" = "$new" ] && [ "$old" != "$new" ] ||
            die "$new is not newer than $old"
        replace "$ENV_FILE" '^RELEASE_VERSION=.*$' "RELEASE_VERSION=$new"
        replace "$CHART" '^version: .*$' "version: $new"
        replace "$CHART" '^appVersion: .*$' "appVersion: v$new"
        for file in "$README" "$INSTALL_DOC"; do
            replace "$file" "^(.*helm install fake-gpu $PUBLISHED)[0-9.]+" "\\1$new"
        done
        replace "$INSTALL_DOC" '^The current release is [0-9.]+,' "The current release is $new,"
        check
        echo "bump: $old -> $new. Commit, merge, then start the release-images workflow on main."
        ;;
    *) die "usage: bump.sh X.Y.Z | --check" ;;
esac
