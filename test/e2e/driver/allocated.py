#!/usr/bin/env python3
"""A pod that was given a GPU opens it like a driver's device.

The probe opens /dev/kfd and the render node, and asks libdrm_amdgpu for model,
compute units and memory. A plain device node without a driver fails it.
"""
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = 'fake-gpu-driver'
STATE = '/var/lib/fake-gpu'
IMAGE = os.environ.get('DRIVER_IMAGE', 'local/fake-gpu-driver:test')
# Compute units and bytes of memory of an MI300X, whole and halved.
CARD = {'SPX': (304, 192 << 30), 'DPX': (152, 96 << 30)}[os.environ.get('PARTITION_MODE', 'SPX')]
k = e2e.Kubectl(namespace=NS)


def probe(how):
    """A pod that probes the only GPU it sees, and ends."""
    units, memory = CARD
    pod = gpupod.pod('probe', image=IMAGE, volumes=[{'name': 'mock', 'hostPath': {'path': STATE, 'type': 'Directory'}}], **how)
    pod['spec']['containers'][0].update({
        'imagePullPolicy': 'Never',
        'env': [{'name': 'LD_LIBRARY_PATH', 'value': STATE + '/driver/usr/lib64'}],
        'volumeMounts': [{'name': 'mock', 'mountPath': STATE, 'readOnly': True}],
        'command': ['sh', '-exc', f"""
            : < /dev/kfd
            [ "$(ls /dev/dri | grep -c renderD)" = 1 ]
            driver-probe /dev/dri/renderD* {units} {memory} 'AMD Instinct MI300X'"""]})
    return pod


def ended():
    status = k.get('pod', 'probe')['status']
    return status['phase'] if status['phase'] in ('Succeeded', 'Failed') else None


def main():
    # The suites run this several times, so the namespace has to be gone after.
    with e2e.scratch_namespace(k, NS, wait=True):
        if os.environ.get('ALLOCATOR', 'dra') == 'dra':
            k.apply(gpupod.template('one', gpupod.request()))
            k.apply(probe({'template': 'one'}))
        else:
            k.apply(probe({'gpus': 1}))
        phase = e2e.wait_for(ended, 'the probe ends', timeout=180, interval=2)
        log = k.out('logs', 'probe', '-n', NS)
        assert phase == 'Succeeded', f'{phase}: {log}'
        print(log)
    e2e.ok(f'an allocated GPU opens, and libdrm reports {CARD[0]} compute units and {CARD[1] >> 30} GiB')


if __name__ == '__main__':
    main()
