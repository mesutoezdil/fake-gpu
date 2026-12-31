#!/usr/bin/env python3
"""Print every object a chart renders, under many value sets, as sorted JSON.

    scripts/chart-snapshot.py charts/fake-gpu > before.json

Two charts that print the same text install the same objects, however their
templates are organised. Value sets a chart must reject are included with the
message it rejects them with. Needs Helm and PyYAML.
"""
import json
import subprocess
import sys
from pathlib import Path

import yaml

PROFILES = Path(__file__).resolve().parent.parent / 'profiles'
PLUGIN = ['dra.enabled=false', 'devicePlugin.enabled=true']
CASES = {
    'defaults': [],
    'device plugin': PLUGIN,
    'no allocator': ['dra.enabled=false'],
    'DPX': ['gpu.partition=DPX'],
    'NRI': ['nri.enabled=true'],
    'kernel log': ['kernelLog.enabled=true'],
    'driver mock': ['driverMock.enabled=true'],
    'driver mock, device plugin': [*PLUGIN, 'driverMock.enabled=true'],
    'no dashboard': ['dashboard.enabled=false'],
    'no Grafana': ['monitoring.grafana.enabled=false'],
    'no dashboards': ['dashboard.enabled=false', 'monitoring.grafana.enabled=false'],
    'no monitoring': ['monitoring.enabled=false'],
    'no telemetry': ['monitoring.enabled=false', 'metricsExporter.enabled=false'],
    'service monitors': ['monitoring.enabled=false', 'metricsExporter.serviceMonitor.enabled=true',
                         'prometheus.serviceMonitor.enabled=true'],
    'custom root': ['mockRootDir=/srv/gpu', 'dra.mockSysPath=/srv/gpu/sys'],
    'custom images': ['image.repository=example.test/agent', 'image.tag=t1', 'image.pullPolicy=Always',
                      'dra.image.repository=example.test/dra', 'dra.image.tag=t2',
                      'metricsExporter.image=example.test/exporter:t3',
                      'monitoring.prometheus.image=example.test/prometheus:t4',
                      'monitoring.grafana.image=example.test/grafana:t5'],
    'custom ports': ['api.port=9999', 'dashboard.nodePort=31080', 'monitoring.grafana.nodePort=31300'],
    'node selector': ['nodeSelector.pool=gpu', 'dra.kubeletPlugin.nodeSelector.pool=gpu'],
    **{'profile ' + p.stem: ['gpu.profile=' + p.stem] for p in sorted(PROFILES.glob('*.yaml'))},
}
REJECTED = {
    'two allocators': ['devicePlugin.enabled=true'],
    'DPX on another profile': ['gpu.partition=DPX', 'gpu.profile=mi210'],
    'sysfs root mismatch': ['mockRootDir=/srv/gpu'],
    'node selector mismatch': ['nodeSelector.pool=gpu'],
    'monitoring without exporter': ['metricsExporter.enabled=false'],
}


def render(chart, values, release='fake-gpu'):
    command = ['helm', 'template', release, chart, '--namespace', 'amd-mock', '--kube-version', '1.37.0']
    for value in values:
        command += ['--set', value]
    return subprocess.run(command, capture_output=True, text=True, check=False)


def objects(result, case):
    if result.returncode:
        sys.exit(f'{case}: {result.stderr.strip()}')
    found = {}
    for item in filter(None, yaml.safe_load_all(result.stdout)):
        meta = item['metadata']
        key = '/'.join([item['kind'], meta.get('namespace', ''), meta['name']])
        if key in found:
            sys.exit(f'{case}: {key} rendered twice')
        found[key] = item
    return found


def main():
    if len(sys.argv) != 2:
        sys.exit('usage: chart-snapshot.py CHART')
    chart = sys.argv[1]
    snapshot = {case: objects(render(chart, values), case) for case, values in CASES.items()}
    snapshot['renamed release'] = objects(render(chart, [], 'other'), 'renamed release')
    for case, values in REJECTED.items():
        result = render(chart, values)
        if not result.returncode:
            sys.exit(f'{case}: the chart accepted {values}')
        # Keep the chart's own message; Helm puts template positions before it.
        message = next(line for line in result.stderr.splitlines() if line.startswith('Error: '))
        snapshot[case] = {'error': message.rsplit('): ', 1)[-1]}
    json.dump(snapshot, sys.stdout, indent=1, sort_keys=True)
    print()


if __name__ == '__main__':
    main()
