#!/usr/bin/env python3
"""AMD's device plugin hands out the GPUs of one PROFILE, and faults reach the node.

Needs a single-node cluster with the device plugin, no exporter and no other
GPU pods. Without the exporter the plugin looks at the GPUs only when it
starts, so this restarts it after a crash; health.py covers the other case.
"""
import json
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

# What AMD sells, not what profiles/ says: model, devices per node, GiB each.
# Two devices are one MI250X, which has two dies.
MODELS = {
    'mi210': ('AMD Instinct MI210', 8, 64),
    'mi250x': ('AMD Instinct MI250X', 16, 64),
    'mi300a': ('AMD Instinct MI300A', 4, 128),
    'mi300x': ('AMD Instinct MI300X', 8, 192),
    'mi325x': ('AMD Instinct MI325X', 8, 256),
    'mi350x': ('AMD Instinct MI350X', 8, 288),
    'mi355x': ('AMD Instinct MI355X', 8, 288),
}
PROFILE = os.environ.get('PROFILE', 'mi300x')
NS = os.environ.get('PROFILE_TEST_NS', 'amd-profile-test')
FULL = 'Insufficient amd.com/gpu'
k = e2e.Kubectl(namespace=NS)


def model():
    name, count, gib = MODELS[PROFILE]
    gpus = gpupod.agent('/api/gpus')['gpus']
    assert [(g['name'], g['memory_total_mb']) for g in gpus] == [(name, gib * 1024)] * count, gpus
    for key in ('uuid', 'pci_bdf', 'index'):
        assert len({g[key] for g in gpus}) == count, f'{key} repeats: {gpus}'
    gpupod.allocatable(k, count)
    e2e.ok(f'the node offers {count} {name} with {gib} GiB each')
    return gpus


def start(name, count):
    """Run a pod with count GPUs and return their card numbers."""
    k.apply(gpupod.pod(name, gpus=count))
    k.ready(name)
    return gpupod.cards(k, name, count)


def scheduling(count):
    one = start('one', 1)
    e2e.ok('a pod that asks for one GPU sees one card, its render node and /dev/kfd')
    rest = start('rest', count - 1)
    assert one | rest == set(range(count)), (one, rest)
    k.apply(gpupod.pod('late', gpus=1))
    gpupod.refused(k, 'late', FULL)
    e2e.ok(f'a second pod gets the other {count - 1}, a third one waits')
    k.delete('pod', 'one')
    k.ready('late')
    assert gpupod.cards(k, 'late', 1) == one, 'the waiting pod got a GPU that is in use'
    e2e.ok('it starts on the GPU the first pod gives up')
    for name in ('rest', 'late'):
        k.delete('pod', name)


def crash(gpu, count):
    root = '/var/lib/fake-gpu'
    traces = [f'{root}/sys/module/amdgpu/drivers/pci:amdgpu/{gpu["pci_bdf"]}', f'{root}/sys/class/drm/card0']
    # The CUSE backend leaves a node in place that covers one of the host's own.
    if '--device-backend=cuse' not in k.out('get', 'daemonset', 'fake-gpu', '-n', 'amd-mock', '-o', 'yaml'):
        traces += ['/dev/dri/card0', '/dev/dri/renderD128']

    def present():
        return [path for path in traces if e2e.file_exists(gpupod.agent.kubectl, 'ds/fake-gpu', path, 'fake-gpu', 'node-agent')]

    assert present() == traces, present()
    gpupod.agent('/api/actions/crash?gpu=0', post=True)
    try:
        assert present() == [], f'still there after the crash: {present()}'
        k.rollout_restart('daemonset/fake-gpu-device-plugin', namespace='kube-system')
        gpupod.allocatable(k, count - 1)
        assert start('survivors', count - 1) == set(range(1, count))
        k.delete('pod', 'survivors')
        e2e.ok('a crashed GPU leaves the driver and /dev, and a restarted plugin offers the others')
    finally:
        gpupod.agent('/api/actions/recover?gpu=0', post=True)
    assert present() == traces, present()
    k.rollout_restart('daemonset/fake-gpu-device-plugin', namespace='kube-system')
    gpupod.allocatable(k, count)
    assert start('everyone', count) == set(range(count))
    k.delete('pod', 'everyone')
    e2e.ok('after recovery all of them can be used again')


def faults():
    # The scenario raises each fault, reads it back from the API and from
    # sysfs, and recovers.
    gpupod.agent.sh('fakegpuctl', 'run', '/usr/share/fake-gpu/scenarios/faults.yaml')
    e2e.ok('overheating, ECC, page retirement, xGMI and throttling reach sysfs and clear again')


def smi():
    """Each fault shows in amd-smi, on its own GPU and on no other."""
    def pages():
        rows = json.loads(gpupod.agent.sh('amd-smi', 'bad-pages', '--retired', '--json'))
        return {row['gpu']: len(row['retired']) for row in rows if isinstance(row['retired'], list)}

    def throttled():
        rows = json.loads(gpupod.agent.sh('amd-smi', 'metric', '--power', '--json'))['gpu_data']
        return [row['gpu'] for row in rows if row['power']['throttle_status'] == 'THROTTLED']

    assert (pages(), throttled()) == ({}, []), (pages(), throttled())
    try:
        gpupod.agent('/api/actions/retire-page?gpu=1&count=3', post=True)
        gpupod.agent('/api/actions/throttle?gpu=2', post=True)
        assert (pages(), throttled()) == ({1: 3}, [2]), (pages(), throttled())
    finally:
        for gpu in (1, 2):
            gpupod.agent(f'/api/actions/recover?gpu={gpu}', post=True)
    assert (pages(), throttled()) == ({}, []), (pages(), throttled())
    e2e.ok('amd-smi shows retired pages and throttling on the GPU that has them, until recovery')


def main():
    assert PROFILE in MODELS, f'PROFILE must be one of {sorted(MODELS)}'
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        gpus = model()
        scheduling(len(gpus))
        crash(gpus[0], len(gpus))
        faults()
        smi()
    e2e.summary()


if __name__ == '__main__':
    main()
