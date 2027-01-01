#!/usr/bin/env python3
"""Two pods, and two containers of one pod, on the halves of one MI300X.

Needs a cluster installed with gpu.partition=DPX and all partitions free. The
pod "two-containers" is left running in the namespace, to look at.
"""
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = 'fake-gpu-partitions'
HALF = 96 << 30
k = e2e.Kubectl(namespace=NS)


def halves():
    """Partitions by the PCI address of their GPU."""
    devices = e2e.wait_for(lambda: gpupod.fleet_published(k), 'ResourceSlices match the mock')
    gpus = {}
    for name, device in devices.items():
        what = (device['type'], device['partitionProfile'], device['memory'], device['computeUnits'])
        assert what == ('amdgpu-partition', 'dpx_nps2', HALF, 152), (name, what)
        gpus.setdefault(device[gpupod.BUS_ID], set()).add(name)
    assert len(gpus) == 8 and all(len(pair) == 2 for pair in gpus.values()), gpus
    e2e.ok('AMD\'s driver lists 16 partitions of 96 GiB and 152 compute units, two on each of 8 GPUs')
    return gpus


def state(name):
    pod = k.get('pod', name)
    return pod['metadata']['uid'], pod['status']['containerStatuses'][0]['containerID'], gpupod.held(k, name), gpupod.seen(k, name)


def separate_pods(bdf, pair):
    for name in ('first', 'second', 'third'):
        k.apply(gpupod.claim(name, gpupod.request('gpu', gpupod.at(bdf))))
    first, = gpupod.run_with_claim(k, 'first', 'first')
    second, = gpupod.run_with_claim(k, 'second', 'second')
    assert {first, second} == pair, (first, second, pair)
    e2e.ok(f'two pods on GPU {bdf} each see their own half and not the other')

    k.apply(gpupod.pod('third', claim='third'))
    gpupod.refused(k, 'third')
    assert not gpupod.held(k, 'third'), 'a partition was given out twice'
    e2e.ok('a third pod for that GPU waits, although seven others are free')

    before, uid = state('second'), gpupod.uid_of(k, 'first')
    assert gpupod.cdi_specs(k, uid), 'AMD\'s driver wrote no CDI file for a running pod'
    k.delete('pod', 'first')
    k.delete('resourceclaim', 'first')
    k.ready('third')
    assert gpupod.held(k, 'third') == [first], (gpupod.held(k, 'third'), first)
    assert set(gpupod.seen(k, 'third')) == gpupod.nodes_of([first])
    e2e.wait_for(lambda: not gpupod.cdi_specs(k, uid), 'CDI file of the first claim removed')
    assert state('second') == before, 'the pod on the other half was disturbed'
    e2e.ok('it gets the half the first pod gives up, while the second pod runs on')

    before = state('second'), state('third')
    gpupod.restart_driver(k)
    assert (state('second'), state('third')) == before, 'a driver restart changed a running pod'
    e2e.ok('both keep their half when AMD\'s driver is replaced')
    for name in ('second', 'third'):
        k.delete('pod', name)
        k.delete('resourceclaim', name)


def one_pod(gpus):
    """The scheduler picks the GPU; it only has to be the same for both."""
    partition = 'device.attributes["gpu.amd.com"].type == "amdgpu-partition"'
    k.apply(gpupod.claim('two-slices', gpupod.request('left', partition), gpupod.request('right', partition),
                         constraints=[{'matchAttribute': gpupod.BUS_ID}]))
    containers = [{'name': side, 'image': gpupod.IMAGE, 'command': ['sh', '-c', 'ls -l /dev/kfd /dev/dri; sleep infinity'],
                   'resources': {'claims': [{'name': 'gpu', 'request': side}]}} for side in ('left', 'right')]
    k.apply(gpupod.pod('two-containers', claim='two-slices', containers=containers))
    k.ready('two-containers')
    side = {result['request']: result['device'] for result in k.allocation('two-slices')}
    assert {side['left'], side['right']} in gpus.values(), side
    for name, device in side.items():
        nodes = set(gpupod.seen(k, 'two-containers', name))
        assert nodes == gpupod.nodes_of([device]), (name, device, nodes)
    e2e.ok('two containers of one pod get the two halves of one GPU, one each')


def main():
    if len(k.items('nodes', namespace=None)) != 1:
        raise SystemExit('Partition checks require a single node for device names and CDI files')
    with e2e.scratch_namespace(k, NS, keep=True):
        gpus = halves()
        separate_pods(*sorted(gpus.items())[-1])
        one_pod(gpus)
    e2e.summary()
    print(f'Pod two-containers stays in namespace {NS}; delete the namespace when done.')


if __name__ == '__main__':
    main()
