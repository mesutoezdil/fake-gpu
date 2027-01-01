#!/usr/bin/env python3
"""Run every demo of demo/run.py on a cluster made by demo/setup.sh.

A demo exits non-zero when a step does not happen, so this checks the exit
codes, and from outside what the demo claims to have changed.
"""
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'lib'))
import e2e

ROOT = Path(__file__).resolve().parents[3]
CONTEXT = os.environ.get('DEMO_CONTEXT', 'kind-fake-gpu')
MODE = os.environ.get('ALLOCATOR', 'dra')
NS = 'fake-gpu-demo'
k = e2e.Kubectl(namespace=NS, context=CONTEXT)
api = e2e.MockAPI(k)


def demo(*args, fails=False):
    done = e2e.run([sys.executable, str(ROOT / 'demo/run.py'), *args, '--context', CONTEXT], check=False, timeout=900)
    print(done.stdout + done.stderr, flush=True)
    assert bool(done.returncode) == fails, f'demo {args} exited with {done.returncode}'
    e2e.ok('demo ' + ' '.join(args) + (' refuses' if fails else ''))
    return done.stdout


def offered():
    """GPU memory sizes the allocator offers, one per device; the plugin only counts."""
    if MODE == 'device-plugin':
        return int(k.items('nodes', namespace=None)[0]['status']['allocatable']['amd.com/gpu'])
    return [d['capacity']['memory']['value'] for s in k.items('resourceslices', namespace=None)
            for d in s['spec']['devices']]


def main():
    assert MODE in ('dra', 'device-plugin'), 'ALLOCATOR must be dra or device-plugin'
    try:
        demo('cleanup')
        demo('allocate')
        demo('service', '--replicas', '2')
        for action in ('ecc-error', 'crash'):
            text = demo('fault', action)
            assert ('allocatable went from 8 to 7' in text) == (MODE == 'device-plugin'), action
        for action in ('overheat', 'throttle', 'retire-page', 'xgmi-down'):
            demo('fault', action, '--gpu', '2')
        assert all(g['status'] == 'healthy' for g in api('/api/gpus')['gpus'])
        e2e.ok('every GPU is healthy after its demo')
        demo('fault', '--gpu', '99', fails=True)
        demo('fault', 'xgmi-down', '--keep')
        demo('fault', fails=True)
        demo('cleanup')
        assert not k.exists('namespace', NS, namespace=None)
        demo('partitions')
        assert offered() == (['96Gi'] * 16 if MODE == 'dra' else 16), offered()
        demo('profile', 'mi210')
        assert offered() == (['64Gi'] * 8 if MODE == 'dra' else 8), offered()
        demo('profile', 'mi300x')
        assert offered() == (['192Gi'] * 8 if MODE == 'dra' else 8), offered()
        e2e.summary()
    finally:
        failed = sys.exc_info()[0] is not None
        try:
            demo('cleanup')
        except e2e.TRANSIENT as error:
            if not failed:
                raise
            print('WARNING: cleanup failed: ' + str(error), flush=True)


if __name__ == '__main__':
    main()
