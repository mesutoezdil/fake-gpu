#!/usr/bin/env python3
"""Numbers on their way from the mock over AMD's exporter to Prometheus and Grafana.

First the idle cards: each metric once per GPU, with the value the mock's API
has. Then every fault on GPU 0, until Prometheus shows it and its end.
"""
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'lib'))
import e2e

k = e2e.Kubectl(namespace='fake-gpu')
MOCK = os.environ.get('MOCK_URL', 'http://localhost:8080')
prometheus = e2e.Prometheus(os.environ.get('PROMETHEUS_URL', 'http://localhost:9090'))
grafana = e2e.Grafana(os.environ.get('GRAFANA_URL', 'http://localhost:3000'),
                      os.environ.get('GRAFANA_ADMIN_PASSWORD', 'fake-gpu'))
CLOCK = 'max by (gpu_id) (amd_gpu_clock{clock_type="system"})'
HOT = 'amd_gpu_violation_processor_hot_residency_percentage'
SOCKET = 'amd_gpu_violation_socket_thermal_residency_percentage'


def by_gpu(query):
    """Value per GPU. Two series for one GPU are an error."""
    found = {}
    for series in prometheus.query(query):
        index = int(series['metric']['gpu_id'])
        assert index not in found, f'{query}: more than one series for GPU {index}'
        found[index] = float(series['value'][1])
    return found


def settled(count):
    """Prometheus scrapes the exporter pod that runs now, and has count GPUs
    from it. For a while after a restart it also has those of the old pod."""
    running = {p['metadata']['name'] for p in k.items('pods', selector='app.kubernetes.io/name=fake-gpu-metrics-exporter')}
    state = e2e.http_json(prometheus.base + '/api/v1/targets')['data']['activeTargets']
    targets = [t for t in state if 'metrics-exporter' in t['labels'].get('service', '')]
    if {t['labels']['pod'] for t in targets} != running or any(t['health'] != 'up' for t in targets):
        return False
    series = [s['metric']['instance'] for s in prometheus.query('amd_gpu_health')]
    return len(series) == count and set(series) == {t['labels']['instance'] for t in targets}


def idle(gpus):
    # The operator's config reloader may notice a new ServiceMonitor only on its poll every three minutes.
    e2e.wait_for(lambda: settled(len(gpus)), 'Prometheus has every GPU from the running exporter', timeout=300, interval=2)
    same = {'amd_gpu_total_vram': 'memory_total_mb', 'amd_gpu_ecc_uncorrect_total': 'ecc_errors'}
    for metric, field in same.items():
        assert by_gpu(metric) == {g['index']: g[field] for g in gpus}, (metric, by_gpu(metric))
    limits = {'amd_gpu_edge_temperature': 100, 'amd_gpu_package_power': max(g['power_cap_w'] for g in gpus), CLOCK: 10_000}
    for metric, limit in limits.items():
        values = by_gpu(metric)
        assert len(values) == len(gpus) and all(0 < v < limit for v in values.values()), (metric, values)
    labels = [s['metric'] for s in prometheus.query('amd_gpu_health')]
    assert {s['card_model'] for s in labels} == {g['name'] for g in gpus}, labels
    assert len({s['serial_number'] for s in labels}) == len(gpus), 'two GPUs have one serial number'
    e2e.ok(f'{len(gpus)} GPUs with their model, serial number, memory, errors, temperature, power and clock')


def faults(gpu):
    """Each action on GPU 0 and what Prometheus must show of it."""
    errors = gpu['ecc_errors']
    busy_mb = gpu['memory_total_mb'] * 70 // 100
    steps = [
        ('ecc-error', {'amd_gpu_ecc_uncorrect_total': lambda v: v == errors + 1}),
        ('recover', {'amd_gpu_ecc_uncorrect_total': lambda v: v == errors}),
        ('overheat', {'amd_gpu_edge_temperature': lambda v: v == 105}),
        ('busy', {'amd_gpu_gfx_activity': lambda v: v > 40, 'amd_gpu_used_vram': lambda v: v == busy_mb}),
        ('idle', {'amd_gpu_gfx_activity': lambda v: v < 10, 'amd_gpu_used_vram': lambda v: v == gpu['memory_used_mb']}),
        ('throttle', {HOT: lambda v: v == 100, SOCKET: lambda v: v == 100}),
        ('crash', {'amd_gpu_package_power': lambda v: v == 0, 'amd_gpu_gfx_activity': lambda v: v == 0}),
        ('recover', {'amd_gpu_package_power': lambda v: v > 0, 'amd_gpu_edge_temperature': lambda v: 0 < v < 95,
                     HOT: lambda v: v == 0}),
    ]
    try:
        for action, expected in steps:
            e2e.http_json(f'{MOCK}/api/actions/{action}?gpu=0', method='POST')
            for metric, fits in expected.items():
                e2e.wait_for(lambda metric=metric, fits=fits: fits(by_gpu(metric).get(0, -1)),
                             f'{metric} of GPU 0 follows {action}', timeout=120, interval=2)
            e2e.ok(f'{action} shows in ' + ' and '.join(expected))
    finally:
        e2e.http_json(f'{MOCK}/api/actions/recover?gpu=0', method='POST')


def dashboard():
    board = e2e.wait_for(lambda: grafana.get('/api/dashboards/uid/fake-gpu'), 'Grafana loads the dashboard',
                         timeout=120, interval=2)['dashboard']
    source = grafana.get('/api/datasources/name/Prometheus')['uid']
    panels = board['panels']
    empty = [p['title'] for p in panels for t in p['targets'] if not grafana.has_data(t['expr'], source)]
    assert panels and not empty, f'panels without data: {empty}'
    e2e.ok(f'{len(panels)} dashboard panels have data')


if __name__ == '__main__':
    gpus = e2e.http_json(MOCK + '/api/gpus')['gpus']
    assert gpus[0]['status'] == 'healthy', gpus[0]
    idle(gpus)
    faults(gpus[0])
    dashboard()
