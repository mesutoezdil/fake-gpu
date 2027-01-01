#!/usr/bin/env bash
# How the chart wires in AMD's DRA driver. Needs only Helm.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
source "$ROOT/test/chart/render.sh"
DRIVER=charts/dra/templates/kubeletplugin.yaml

render driver --show-only "$DRIVER"
has "$OUT/driver" '/var/lib/fake-gpu/sys'
has "$OUT/driver" 'operator: Exists'
pass "the driver reads the mock sysfs and runs wherever the agent does"

for allocator in dra devicePlugin; do
    render images --set "dra.enabled=false,$allocator.enabled=true"
    lacks "$OUT/images" busybox
done
render images --set image.repository=here/agent,image.tag=v1,dra.image.repository=here/driver,dra.image.tag=v2
[ "$(grep -c 'image: "\?here/driver:v2' "$OUT/images")" = 2 ]
[ "$(grep -A1 'name: wait-for-agent' "$OUT/images" | grep -c 'image: here/agent:v1')" = 1 ]
pass "helper containers run in images the node needs anyway"

rejects 'dra.mockSysPath must be /var/lib/fake-gpu/sys' --set dra.mockSysPath=/sys
rejects 'dra.mockSysPath must be /srv/mock/sys' --set mockRootDir=/srv/mock
rejects 'must match nodeSelector' --set-string nodeSelector.gpu=yes
render moved --set mockRootDir=/srv/mock,dra.mockSysPath=/srv/mock/sys \
    --set-string nodeSelector.gpu=yes,dra.kubeletPlugin.nodeSelector.gpu=yes
pass "driver and agent cannot be configured apart"

render install
lacks "$OUT/install" 'dra-restart'
render upgrade --is-upgrade
has "$OUT/upgrade" 'helm.sh/hook: post-upgrade'
has "$OUT/upgrade" 'args: [rollout, restart, daemonset/fake-gpu-dra-kubeletplugin]'
has "$OUT/install" 'name: fake-gpu-dra-kubeletplugin'
render upgrade --is-upgrade --set dra.enabled=false
lacks "$OUT/upgrade" 'dra-restart'
pass "an upgrade restarts the driver so that it finds the new GPUs"
