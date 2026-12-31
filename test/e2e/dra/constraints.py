#!/usr/bin/env python3
"""What a claim may ask for: memory, one GPU for several containers, PCIe roots.

Needs two free GPUs below one PCIe root. Other claims in the cluster are fine.
"""
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = os.environ.get('FOCUSED_NS', 'amd-dra-focused')
k = e2e.Kubectl(namespace=NS)


def free_neighbours(devices):
    """Two free GPUs that share a PCIe root."""
    taken = {result['device'] for c in k.items('resourceclaims', all_namespaces=True)
             for result in c.get('status', {}).get('allocation', {}).get('devices', {}).get('results', [])}
    roots = {}
    # The scheduler takes the first device of a slice that will do. A pair from
    # the end of the list is only found if it heeds the constraint.
    for name in reversed(devices):
        if name not in taken:
            pair = roots.setdefault(devices[name][gpupod.PCIE_ROOT], [])
            pair.append(name)
            if len(pair) == 2:
                return pair
    raise SystemExit(f'no two free GPUs share a PCIe root; taken: {sorted(taken)}')


def memory(name, device):
    where = gpupod.at(device[gpupod.BUS_ID])
    k.apply(gpupod.claim('exact', gpupod.request('gpu', where, memory=str(device['memory']))))
    names = gpupod.run_with_claim(k, 'exact', 'exact')
    assert names == [name], (names, name)
    e2e.ok(f'a request for {device["memory"] >> 30} GiB, all a GPU has, gets that GPU')
    k.delete('pod', 'exact')
    k.delete('resourceclaim', 'exact')

    k.apply(gpupod.claim('beyond', gpupod.request('gpu', where, memory=str(device['memory'] + 1))))
    k.apply(gpupod.pod('beyond', claim='beyond'))
    gpupod.refused(k, 'beyond')
    assert not gpupod.held(k, 'beyond'), 'a GPU was allocated for more memory than it has'
    e2e.ok('a request for one byte more stays unallocated')
    k.delete('pod', 'beyond')


def init_and_main(where):
    k.apply(gpupod.claim('shared', gpupod.request('gpu', where)))
    init = {'name': 'init', 'image': gpupod.IMAGE, 'command': ['sh', '-c', gpupod.LIST_NODES],
            'resources': {'claims': [{'name': 'gpu'}]}}
    k.apply(gpupod.pod('shared', claim='shared', initContainers=[init]))
    k.ready('shared')
    names = gpupod.held(k, 'shared')
    before, after = gpupod.parse_nodes(k.out('logs', 'shared', '-c', 'init', '-n', NS)), gpupod.seen(k, 'shared')
    assert len(names) == 1 and set(after) == gpupod.nodes_of(names) and before == after, (names, before, after)
    e2e.ok('init and main container get the same device nodes from one allocation')
    k.delete('pod', 'shared')
    k.delete('resourceclaim', 'shared')


def pcie_roots(first, second, devices):
    pinned = gpupod.request('first', gpupod.at(devices[first][gpupod.BUS_ID]))
    neighbour = gpupod.request('second', gpupod.at(devices[second][gpupod.BUS_ID]))

    k.apply(gpupod.claim('near', pinned, gpupod.request('second'), constraints=[{'matchAttribute': gpupod.PCIE_ROOT}]))
    names = gpupod.run_with_claim(k, 'near', 'near')
    assert len(set(names)) == 2 and first in names, names
    assert len({devices[name][gpupod.PCIE_ROOT] for name in names}) == 1, names
    e2e.ok(f'matchAttribute gives {first} a second GPU below the same PCIe root')
    k.delete('pod', 'near')
    k.delete('resourceclaim', 'near')

    k.apply(gpupod.claim('apart', pinned, neighbour, constraints=[{'distinctAttribute': gpupod.PCIE_ROOT}]))
    k.apply(gpupod.pod('apart', claim='apart'))
    gpupod.refused(k, 'apart')
    assert not gpupod.held(k, 'apart'), 'the constraint was ignored'
    k.delete('pod', 'apart')
    # Only the constraint can have been the reason: without it both are free.
    k.apply(gpupod.claim('either', pinned, neighbour))
    names = gpupod.run_with_claim(k, 'either', 'either')
    assert set(names) == {first, second}, names
    e2e.ok('distinctAttribute refuses the two GPUs of one root, which a claim without it gets')


def main():
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        devices = e2e.wait_for(lambda: gpupod.fleet_published(k), 'ResourceSlices match the mock')
        first, second = free_neighbours(devices)
        memory(first, devices[first])
        init_and_main(gpupod.at(devices[first][gpupod.BUS_ID]))
        pcie_roots(first, second, devices)
    e2e.summary()


if __name__ == '__main__':
    main()
