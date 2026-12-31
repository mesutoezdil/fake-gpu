#!/usr/bin/env python3
"""A faulty GPU leaves the node's capacity while AMD's device plugin keeps running.

AMD's exporter tells the plugin which GPUs are healthy. Needs a single-node
cluster with devicePlugin.enabled and metricsExporter.enabled, and free GPUs.
"""
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = 'amd-health-test'
k = e2e.Kubectl(namespace=NS)


def containers():
    """Container IDs of the plugin and the exporter, which a restart changes."""
    return sorted(status['containerID'] for pod in k.items('pods', all_namespaces=True)
                  if pod['metadata']['name'].startswith(('fake-gpu-device-plugin-', 'fake-gpu-metrics-exporter-'))
                  for status in pod['status']['containerStatuses'])


def capacity():
    node, = k.items('nodes', namespace=None)
    return int(node['status']['capacity']['amd.com/gpu'])


def fault(action, gpu, count):
    gpupod.agent(f'/api/actions/{action}?gpu={gpu}&set=1', post=True)
    try:
        gpupod.allocatable(k, count - 1)
        assert capacity() == count, f'the node forgot the GPU: capacity {capacity()}'
        # Asking for all that is left shows which one is not.
        name = f'without-{gpu}'
        k.apply(gpupod.pod(name, gpus=count - 1))
        k.ready(name)
        assert gpupod.cards(k, name, count - 1) == set(range(count)) - {gpu}
        k.delete('pod', name)
        e2e.ok(f'{action} on GPU {gpu} makes that GPU, and no other, unallocatable')
    finally:
        gpupod.agent(f'/api/actions/recover?gpu={gpu}', post=True)
    gpupod.allocatable(k, count)
    k.apply(gpupod.pod('all', gpus=count))
    k.ready('all')
    assert gpupod.cards(k, 'all', count) == set(range(count))
    k.delete('pod', 'all')
    e2e.ok(f'recovery from {action} makes it allocatable again')


def main():
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        count = len(gpupod.agent('/api/gpus')['gpus'])
        gpupod.allocatable(k, count)
        before = containers()
        assert len(before) == 2, f'expected the plugin and the exporter: {before}'
        fault('ecc-error', 0, count)
        fault('crash', 2, count)
        assert containers() == before, 'the plugin or the exporter restarted'
        e2e.ok('neither the plugin nor the exporter was restarted for it')
    e2e.summary()


if __name__ == '__main__':
    main()
