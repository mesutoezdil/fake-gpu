#!/usr/bin/env python3
"""The two pages a kind quick start puts on the host: console and Grafana.

    ports.py            both answer, and every Grafana panel has data
    ports.py closed     neither is left after the chart has turned them off
"""
import json
import sys
import urllib.error
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'lib'))
import e2e

CONSOLE, GRAFANA = 'http://localhost:8080', 'http://localhost:3000'
k = e2e.Kubectl(namespace='fake-gpu')


def console():
    """Check the page and its API. Returns the number of GPUs."""
    page = e2e.wait_for(lambda: e2e.http(CONSOLE, timeout=5)[1], 'the console answers')
    assert '<title>fake-gpu console</title>' in page, page[:200]
    gpus = e2e.http_json(CONSOLE + '/api/gpus')['gpus']
    offered = {p['slug'] for p in e2e.http_json(CONSOLE + '/api/profiles')}
    shipped = {p.stem for p in (Path(__file__).resolve().parents[3] / 'profiles').glob('*.yaml')}
    assert offered == shipped, f'the console offers {sorted(offered)}, the repository has {sorted(shipped)}'
    lines = e2e.http(CONSOLE + '/metrics')[1].splitlines()
    assert sum(line.startswith('gpu_temperature{') for line in lines) == len(gpus) > 0, lines[:5]
    e2e.ok(f'the console shows {len(gpus)} GPUs, {len(offered)} profiles and their metrics')
    return len(gpus)


def grafana(count):
    site = e2e.Grafana(GRAFANA, 'fake-gpu')
    e2e.wait_for(lambda: site.get('/api/health')['database'] == 'ok', 'Grafana answers', timeout=180)
    board = site.get('/api/dashboards/uid/fake-gpu')['dashboard']
    e2e.wait_for(lambda: count in site.numbers('count(amd_gpu_health)'),
                 f"AMD's exporter reports {count} GPUs", timeout=180, interval=2)
    titles = []
    for title, expr in [(p['title'], t['expr']) for p in board['panels'] for t in p['targets']]:
        e2e.wait_for(lambda expr=expr: site.has_data(expr), f'panel "{title}" has data', timeout=120, interval=2)
        titles.append(title)
    assert len(titles) > 10, titles
    e2e.ok(f'Grafana has the dashboard, and all {len(titles)} panels show data')


def answers(url):
    try:
        e2e.http(url, timeout=3)
    except urllib.error.HTTPError:
        return True
    except urllib.error.URLError as error:
        if isinstance(error.reason, (ConnectionRefusedError, ConnectionResetError)):
            return False
        raise
    except (ConnectionRefusedError, ConnectionResetError):
        return False
    return True


def closed():
    service = k.get('service', 'fake-gpu-metrics')['spec']
    assert service['type'] == 'ClusterIP', json.dumps(service)
    assert not k.exists('deployment', 'fake-gpu-grafana'), 'Grafana still runs'
    for url in (CONSOLE, GRAFANA):
        e2e.wait_for(lambda url=url: not answers(url), url + ' is closed', timeout=60, interval=2)
    e2e.ok('console and Grafana are gone from the host')


if __name__ == '__main__':
    if sys.argv[1:] == ['closed']:
        closed()
    else:
        grafana(console())
