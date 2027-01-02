#!/usr/bin/env python3
"""AMD's DRA driver publishes the mock's GPUs, and a claim delivers its GPU.

run.sh runs this with either driver. Nothing else may hold a GPU.
"""
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = 'fake-gpu-claims'
k = e2e.Kubectl(namespace=NS)


def slices():
    devices = e2e.wait_for(lambda: gpupod.fleet_published(k), 'ResourceSlices match the mock')
    for name, device in devices.items():
        assert device['productName'] and device['driverVersion'] and device['deviceID'].startswith('0x'), (name, device)
        assert device[gpupod.PCIE_ROOT].startswith('pci'), (name, device)
        assert device['computeUnits'] > 0 and device['simdUnits'] == 4 * device['computeUnits'], (name, device)
    if os.environ.get('EXPECT_UUID') == '1':
        def published_uuids():
            found = {name: device.get('uuid') for name, device in gpupod.fleet_published(k).items()}
            return found if all(found.values()) else None

        uuids = e2e.wait_for(published_uuids, 'every GPU to publish a uuid')
        assert all(uuids.values()) and len(set(uuids.values())) == len(uuids), f'every GPU needs its own uuid: {uuids}'
        e2e.ok('every GPU has a distinct uuid')
    e2e.ok(f'ResourceSlices list the {len(devices)} GPUs of the mock, fully described')
    capacity = [node['status']['capacity'].get('amd.com/gpu', '0') for node in k.items('nodes', namespace=None)]
    assert set(capacity) == {'0'}, f'a device plugin hands out the same GPUs: {capacity}'
    e2e.ok('no device plugin serves these GPUs as well')
    return devices


def template_claim(product):
    """A claim made from a template lives and dies with its pod. Returns its GPU."""
    k.apply(gpupod.template('one', gpupod.request(
        'gpu', f'device.attributes["gpu.amd.com"].productName == "{product}"')))
    k.apply(gpupod.pod('templated', template='one'))
    k.ready('templated')
    generated = k.get('pod', 'templated')['status']['resourceClaimStatuses'][0]['resourceClaimName']
    names = gpupod.held(k, generated)
    assert len(names) == 1, names
    inside = gpupod.seen(k, 'templated')
    assert set(inside) == gpupod.nodes_of(names), (names, inside)
    on_node = gpupod.parse_nodes(gpupod.agent.sh('sh', '-c', gpupod.LIST_NODES))
    assert inside == {node: on_node[node] for node in inside}, (inside, on_node)
    e2e.ok(f'a claim by product name delivers {names[0]}: its card, its render node and /dev/kfd, no others')
    k.delete('pod', 'templated')
    e2e.wait_for(lambda: not k.exists('resourceclaim', generated), 'the generated claim is deleted')
    e2e.ok('the claim made from a template goes away with its pod')
    return names[0]


def no_such_product():
    k.apply(gpupod.claim('other', gpupod.request(
        'gpu', 'device.attributes["gpu.amd.com"].productName == "AMD_Instinct_MI999"')))
    k.apply(gpupod.pod('other', claim='other'))
    gpupod.refused(k, 'other')
    assert not gpupod.held(k, 'other'), 'a claim nothing matches was allocated'
    e2e.ok('a claim for a product the node lacks stays unallocated, its pod Pending')
    k.delete('pod', 'other')


def same_again(name, device):
    k.apply(gpupod.claim('again', gpupod.request('gpu', gpupod.at(device[gpupod.BUS_ID]))))
    if (names := gpupod.run_with_claim(k, 'again', 'again')) != [name]:
        # The partitions of one GPU share an address.
        assert device['type'] == 'amdgpu-partition', (names, name)
    e2e.ok('the released GPU can be claimed again by its PCI address')


def main():
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        devices = slices()
        name = template_claim(next(iter(devices.values()))['productName'])
        no_such_product()
        same_again(name, devices[name])
    e2e.summary()


if __name__ == '__main__':
    main()
