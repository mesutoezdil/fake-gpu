#!/usr/bin/env python3
"""With the NRI plugin on, pods start, and those that ask for it see the mock.

Needs the chart with nri.enabled=true and the DRA driver, and one free GPU.
"""
import json
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = 'amd-nri-test'
OVERLAY = '/opt/fake-gpu'
PYTHON = 'public.ecr.aws/docker/library/python:3.13-slim'  # glibc, which libfakehip needs
k = e2e.Kubectl(namespace=NS)


def start(name, **options):
    """Start a pod and return its GPU device nodes and whether it has the overlay."""
    # The mock's own image has amd-smi, but no GPU state for it to read.
    plugin, = (c for c in k.get('daemonset', 'fake-gpu', 'fake-gpu')['spec']['template']['spec']['containers']
               if c['name'] == 'nri-plugin')
    k.apply(gpupod.pod(name, image=plugin['image'], **options))
    k.ready(name)
    return set(gpupod.seen(k, name)), e2e.file_exists(k, name, OVERLAY)


def amd_smi(name):
    """PCI addresses amd-smi lists inside a pod."""
    return [gpu['bdf'] for gpu in json.loads(k.exec(name, 'amd-smi', 'list', '--json').stdout)]


def hip_devices(name):
    """How many GPUs a HIP program finds inside a pod with Python."""
    count = "import ctypes; n = ctypes.c_int(); ctypes.CDLL('libfakehip.so').hipGetDeviceCount(ctypes.byref(n)); print(n.value)"
    return int(k.exec(name, 'python3', '-c', count).stdout)


def main():
    fleet = gpupod.agent('/api/gpus')['gpus']
    addresses = [g['pci_bdf'] for g in fleet]
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        assert start('plain') == (set(), False), 'a pod that wants no GPU was changed'
        e2e.ok('a pod without GPUs starts, unchanged')

        nodes, overlay = start('annotated', annotations={'fake-gpu.amd.com/devices': 'true'})
        assert nodes == {'kfd'} | {f'renderD{128 + g["index"]}' for g in fleet} and overlay, (nodes, overlay)
        e2e.ok(f'an annotated pod starts with /dev/kfd and all {len(fleet)} render nodes')
        assert amd_smi('annotated') == addresses, amd_smi('annotated')
        e2e.ok('amd-smi in it lists the GPUs of the node')

        k.apply(gpupod.claim('one'))
        nodes, overlay = start('allocated', claim='one')
        assert nodes == gpupod.nodes_of(gpupod.held(k, 'one')) and len(nodes) == 3 and overlay, (nodes, overlay)
        mine = [addresses[int(name.split('-')[1])] for name in gpupod.held(k, 'one')]
        assert amd_smi('allocated') == mine, (amd_smi('allocated'), mine)
        e2e.ok('a pod with an allocated GPU keeps to that one, and amd-smi lists only it')

        k.delete('pod', 'allocated')
        for name, options, want in (('hip-one', {'claim': 'one'}, 1),
                                    ('hip-all', {'annotations': {'fake-gpu.amd.com/devices': 'true'}}, len(fleet))):
            k.apply(gpupod.pod(name, image=PYTHON, **options))
            k.ready(name)
            assert hip_devices(name) == want, (name, hip_devices(name))
        e2e.ok('a HIP program finds the GPUs its pod was given, one or all')

        nodes, overlay = start('refusing', annotations={'fake-gpu.amd.com/devices': 'true', 'fake-gpu.amd.com/inject': 'false'})
        assert (nodes, overlay) == (set(), False), (nodes, overlay)
        e2e.ok('a pod that opts out is left alone')
    e2e.summary()


if __name__ == '__main__':
    main()
