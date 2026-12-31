#!/usr/bin/env python3
"""Run the workloads of deploy/workloads on an idle eight-GPU MI300X cluster.

MODE says which allocator the cluster has: dra (default) or device-plugin.
"""
import json
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'lib'))
import e2e

MODE = os.environ.get('MODE', 'dra')
WORKLOADS = Path(__file__).resolve().parents[3] / 'deploy/workloads'
NS = 'fake-gpu-workloads'
k = e2e.Kubectl(namespace=NS)
api = e2e.MockAPI(k)


def several_gpus():
    manifest = str(WORKLOADS / f'several-gpus-{MODE}.yaml')
    k('apply', '-n', NS, '-f', manifest, '-l', 'step=first')
    k.ready('half-node')
    k.exec('half-node', 'sh', '-c', e2e.device_probe(4, cards=True))
    e2e.ok('a pod that asks for four GPUs sees exactly four')
    k('apply', '-n', NS, '-f', manifest, '-l', 'step=second')
    e2e.wait_for(lambda: k.scheduling_rejected('whole-node'), 'whole-node turned away while half the GPUs are taken')
    k.delete('pod', 'half-node')
    k.ready('whole-node')
    k.exec('whole-node', 'sh', '-c', e2e.device_probe(8, cards=True))
    e2e.ok('a pod that asks for all eight waits, then gets them after the release')
    k.delete('pod', 'whole-node')


def held():
    """Render nodes of the GPUs with a model's worth of memory in use."""
    return {f'/dev/dri/renderD{128 + g["index"]}' for g in api('/api/gpus')['gpus'] if g['memory_used_mb'] >= 48 * 1024}


def gpu_service():
    path = str(WORKLOADS / 'gpu-service' / MODE)
    k('apply', '-n', NS, '-k', path)
    k('scale', '-n', NS, 'deployment/gpu-service', '--replicas=4')
    k('rollout', 'status', '-n', NS, 'deployment/gpu-service', '--timeout=240s')
    pods = [p['metadata']['name'] for p in k.items('pods', selector='app=gpu-service')]
    given = {k.exec(pod, 'sh', '-c', 'ls /dev/dri/renderD*').stdout.strip() for pod in pods}
    assert len(pods) == len(given) == 4, given
    e2e.ok('four replicas hold four different GPUs')
    e2e.wait_for(lambda: held() == given, 'their memory is in use on those GPUs and no others', timeout=30)
    e2e.ok('48 GiB is in use on those four GPUs and on no other')
    url = f'/api/v1/namespaces/{NS}/services/gpu-service:80/proxy/work?seconds='
    answer = json.loads(k.out('get', '--raw', url + '1'))
    assert answer['pod'] in pods and answer['device'] in given and answer['reserved_gib'] == 48, answer
    assert k('get', '--raw', url + '9999', check=False).returncode, 'accepted a request of 9999 seconds'
    e2e.ok('the service answers and refuses a duration it does not support')
    k('delete', '-n', NS, '-k', path, '--wait=true', '--timeout=120s')
    e2e.wait_for(lambda: not held(), 'the memory is free again', timeout=60)
    e2e.ok('the memory is free again once the pods are gone')


def display_partitions():
    """The API's partition modes change what the console shows, not what can be allocated."""
    def capacity():
        if MODE == 'dra':
            return sum(len(s['spec'].get('devices', [])) for s in k.items('resourceslices', namespace=None))
        return int(k.items('nodes', namespace=None)[0]['status']['allocatable']['amd.com/gpu'])

    try:
        for mode, parts in [('DPX', 2), ('CPX', 8), ('QPX', 4), ('SPX', 1)]:
            api('/api/partitions/set?mode=' + mode, post=True)
            shown = api('/api/gpus')['gpus']
            assert len({g['uuid'] for g in shown}) == len(shown) == 8 * parts, (mode, len(shown))
            assert len({g['pci_bdf'] for g in shown}) == 8, mode
            assert {g['memory_total_mb'] for g in shown} == {192 * 1024 // parts}, mode
            assert capacity() == 8, (mode, capacity())
            e2e.ok(f'{mode} shows {8 * parts} entries and leaves eight GPUs to allocate')
    finally:
        api('/api/partitions/set?mode=SPX', post=True)


def main():
    assert MODE in ('dra', 'device-plugin'), 'MODE must be dra or device-plugin'
    with e2e.scratch_namespace(k, NS, wait=True):
        several_gpus()
        gpu_service()
    display_partitions()
    e2e.summary()


if __name__ == '__main__':
    main()
