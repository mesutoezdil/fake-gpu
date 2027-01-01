#!/usr/bin/env python3
"""helm upgrade to other GPUs is all it takes for the allocator to offer them.

Works with either allocator, on a single-node cluster whose GPUs are all free.
It leaves the MI300X in SPX. FAKE_GPU_CHART is the chart of the running release,
default this checkout's, with CHART_VERSION if it comes from a registry.
"""
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

CHART = os.environ.get('FAKE_GPU_CHART', str(HERE.parents[3] / 'charts/fake-gpu'))
NS = 'amd-switch-test'
# Profile, partition, devices and GiB per device. More devices, fewer, other
# partitions of the same card, and the way back.
STEPS = [('mi250x', 'SPX', 16, 64), ('mi300a', 'SPX', 4, 128), ('mi300x', 'DPX', 16, 96), ('mi300x', 'SPX', 8, 192)]
k = e2e.Kubectl(namespace=NS)


def upgrade(profile, partition, check=True):
    version = ['--version', os.environ['CHART_VERSION']] if 'CHART_VERSION' in os.environ else []
    return e2e.run(['helm', 'upgrade', 'fake-gpu', CHART, *version, '--namespace', 'fake-gpu', '--reuse-values',
                    '--set', f'gpu.profile={profile},gpu.partition={partition}', '--wait', '--timeout', '5m'],
                   check=check, timeout=330)


def offered(dra, count, gib):
    """The allocator offers these GPUs and none of the previous ones."""
    fleet = [g['memory_total_mb'] for g in gpupod.agent('/api/gpus')['gpus']]
    assert fleet == [gib * 1024] * count, f'the mock has {fleet}'
    if dra:
        return len(gpupod.fleet_published(k)) == count
    node, = k.items('nodes', namespace=None)
    got = node['status']['capacity'].get('amd.com/gpu'), node['status']['allocatable'].get('amd.com/gpu')
    assert got == (str(count), str(count)), f'capacity and allocatable are {got}'
    return True


def main():
    dra = k.exists('deviceclass', 'gpu.amd.com', namespace=None)
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        for profile, partition, count, gib in STEPS:
            upgrade(profile, partition)
            what = f'{count} devices of {gib} GiB after the upgrade to {profile} {partition}'
            e2e.wait_for(lambda count=count, gib=gib: offered(dra, count, gib), what, timeout=180)
            if dra:
                k.apply(gpupod.claim('all', gpupod.request(count=count)))
            k.apply(gpupod.pod('all', claim='all') if dra else gpupod.pod('all', gpus=count))
            k.ready('all')
            assert gpupod.cards(k, 'all', count) == set(range(count))
            k.delete('pod', 'all')
            if dra:
                k.delete('resourceclaim', 'all')
            e2e.ok(what + ', and a pod can use them all')
        # Only the MI300X has partitions; the chart refuses the mix before it
        # touches the cluster, so the last GPUs stay on offer.
        result = upgrade('mi210', 'DPX', check=False)
        assert result.returncode and 'needs gpu.profile=mi300x' in result.stderr, result
        gpus, gib = STEPS[-1][2:]
        e2e.wait_for(lambda: offered(dra, gpus, gib), f'{gpus} devices of {gib} GiB after a refused upgrade', timeout=60)
        e2e.ok('an upgrade to a partition the GPU lacks is refused and changes nothing')
    e2e.summary()


if __name__ == '__main__':
    main()
