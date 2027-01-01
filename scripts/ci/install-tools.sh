#!/usr/bin/env bash
# Install pinned, checksummed command line tools on a Linux CI runner.
#
#   scripts/ci/install-tools.sh helm kind kubectl shellcheck actionlint
set -euo pipefail

case $(uname -m) in
    x86_64) arch=amd64 machine=x86_64 ;;
    aarch64) arch=arm64 machine=aarch64 ;;
    *) echo "no pinned tools for $(uname -m)" >&2; exit 1 ;;
esac
github=https://github.com
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

for tool; do
    # The path inside an archive follows the address; a bare binary has none.
    case $tool in
        helm) from="https://get.helm.sh/helm-v4.3.3-linux-$arch.tar.gz linux-$arch/helm" ;;
        kind) from="$github/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-$arch" ;;
        kubectl) from="https://dl.k8s.io/release/v1.37.0/bin/linux/$arch/kubectl" ;;
        shellcheck) from="$github/koalaman/shellcheck/releases/download/v0.12.0/shellcheck-v0.12.0.linux.$machine.tar.gz shellcheck-v0.12.0/shellcheck" ;;
        actionlint) from="$github/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_$arch.tar.gz actionlint" ;;
        *) echo "unknown tool $tool" >&2; exit 1 ;;
    esac
    case $tool-$arch in
        helm-amd64) sum=6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656 ;;
        helm-arm64) sum=4df87b2eb63600185b960efb3eb16524e4cc50a0165555943639fae4ca462637 ;;
        kind-amd64) sum=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d ;;
        kind-arm64) sum=20022bee6cfcd5086cb7234d218e3454e6090022f2a8f55d1fa7fcf42c3867a2 ;;
        kubectl-amd64) sum=6129359f4e1f3848a5572ccb0b26cf28b8ca08cef38c95a765b2f64a2c961a2f ;;
        kubectl-arm64) sum=922df28df248cc00a9e025f947704f1d1482de64ece54cfe57e61f19eaf1eef3 ;;
        shellcheck-amd64) sum=11b3672390576d2dc9d7172d52d51a90f917100b07e0f840a1a96bcc6bc9294e ;;
        shellcheck-arm64) sum=67c620344c90f87fe229844d537bc45499c9e6bb93efeb136d0ccf05b6f51aed ;;
        actionlint-amd64) sum=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8 ;;
        actionlint-arm64) sum=325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6 ;;
    esac
    read -r url member <<< "$from"
    curl -fsSL --retry 5 --retry-all-errors --retry-delay 3 -o "$WORK/download" "$url"
    sha256sum --check --quiet <<< "$sum  $WORK/download"
    if [ -n "$member" ]; then
        tar -xzf "$WORK/download" -C "$WORK" "$member"
    else
        member=download
    fi
    sudo install -m 755 "$WORK/$member" "/usr/local/bin/$tool"
    echo "installed $url"
done
