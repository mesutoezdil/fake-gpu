#!/usr/bin/env python3
"""AMD's exporter labels a GPU's metrics with the container that holds the GPU.

Needs a free GPU and a Prometheus that scrapes the exporter. ALLOCATOR is dra
or device-plugin, whichever the cluster runs.
"""
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

ALLOCATOR = os.environ.get('ALLOCATOR', 'dra')
NS = 'amd-attribution-test'
prometheus = e2e.Prometheus(os.environ.get('PROMETHEUS_URL', 'http://localhost:9090'))
k = e2e.Kubectl(namespace=NS)


def main():
    assert ALLOCATOR in ('dra', 'device-plugin'), 'ALLOCATOR must be dra or device-plugin'
    with e2e.scratch_namespace(k, NS, wait=True):
        if ALLOCATOR == 'dra':
            k.apply(gpupod.claim('one'))
            k.apply(gpupod.pod('holder', claim='one'))
        else:
            k.apply(gpupod.pod('holder', gpus=1))
        k.ready('holder')
        card, = gpupod.cards(k, 'holder', 1)
        labelled = 'amd_gpu_edge_temperature{pod="holder",namespace="' + NS + '",container="main"}'
        rows = e2e.wait_for(lambda: prometheus.query(labelled), 'metrics name the pod that holds the GPU', interval=2)
        assert [row['metric']['gpu_id'] for row in rows] == [str(card)], (card, rows)
        e2e.ok(f'{ALLOCATOR}: the exporter names the pod, namespace and container on GPU {card}, the one it holds')


if __name__ == '__main__':
    main()
