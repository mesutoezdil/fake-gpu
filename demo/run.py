#!/usr/bin/env python3
"""Run one demo on the cluster that demo/setup.sh made.

Each step prints its kubectl or helm command before the output, so it can be
repeated by hand; only polling and the reset of the namespace stay silent. The
demos work with either allocator, share the namespace fake-gpu-demo and leave
their last state there to look at.
"""
import argparse
import json
import os
import shlex
import subprocess
import sys
import time
import urllib.parse
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
WORKLOADS = 'deploy/workloads'
NS = 'fake-gpu-demo'
MOCK_NS = 'fake-gpu'
AGENT = ['-n', MOCK_NS, 'exec', 'ds/fake-gpu', '-c', 'node-agent', '--']
PROMETHEUS = f'/api/v1/namespaces/{MOCK_NS}/services/fake-gpu-prometheus:9090/proxy/api/v1/query?query='

# fault: (the metric that carries it, whether a value means the fault is there)
FAULTS = {
    'ecc-error': ('amd_gpu_ecc_uncorrect_total', lambda v: v > 0),
    'crash': ('amd_gpu_edge_temperature', lambda v: v == 0),
    'overheat': ('amd_gpu_edge_temperature', lambda v: v >= 105),
    'throttle': ('amd_gpu_violation_processor_hot_residency_percentage', lambda v: v > 0),
    'retire-page': ('gpu_retired_pages', lambda v: v > 0),
    'xgmi-down': ('gpu_xgmi_link_up', lambda v: v == 0),
}
# The faults AMD's exporter reports as an unhealthy GPU. The device plugin
# takes those GPUs away from the scheduler.
UNHEALTHY = ('ecc-error', 'crash')


class Failed(Exception):
    pass


class Cluster:
    def __init__(self, context):
        self.context = context
        plugin = self.quiet('-n', 'kube-system', 'get', 'ds', 'fake-gpu-device-plugin', '--ignore-not-found', '-o', 'name')
        self.allocator = 'device-plugin' if plugin.strip() else 'dra'

    def quiet(self, *args):
        """kubectl whose output the demo reads instead of showing it."""
        done = subprocess.run(['kubectl', '--context', self.context, *args], cwd=ROOT, capture_output=True, text=True, check=False)
        if done.returncode:
            raise Failed(f'kubectl {" ".join(args)}: {done.stderr.strip()}')
        return done.stdout

    def show(self, *args):
        """kubectl as the audience would type it, output included."""
        print('\n$ kubectl ' + shlex.join(args), flush=True)
        if subprocess.run(['kubectl', '--context', self.context, *args], cwd=ROOT, check=False).returncode:
            raise Failed('that command failed')

    def json(self, *args):
        return json.loads(self.quiet(*args, '-o', 'json'))

    def devices(self):
        """What AMD's DRA driver published, by device name."""
        return {d['name']: d for s in self.json('get', 'resourceslices')['items']
                if s['spec']['driver'] == 'gpu.amd.com' for d in s['spec'].get('devices', [])}

    def capacity(self):
        """GPUs that the scheduler can hand out, used or not."""
        if self.allocator == 'dra':
            return len(self.devices())
        return sum(int(n['status']['allocatable'].get('amd.com/gpu', 0)) for n in self.json('get', 'nodes')['items'])

    def show_capacity(self):
        if self.allocator == 'device-plugin':
            self.show('get', 'nodes', '-o', r'custom-columns=NODE:.metadata.name,GPUS:.status.allocatable.amd\.com/gpu')
            return
        self.show('get', 'resourceslices')
        print('\nDevices in it:')
        for name, d in sorted(self.devices().items(), key=lambda item: int(item[0].rsplit('-', 1)[1])):
            has = d['attributes']
            print(f"  {name:<12} {has['productName']['string']:<26} {has['resource.kubernetes.io/pciBusID']['string']}  "
                  f"{has['partitionProfile']['string']:<9} {d['capacity']['memory']['value']}")

    def fleet(self):
        """The mock's own list of its GPUs."""
        return json.loads(self.quiet(*AGENT, 'wget', '-qO-', 'http://localhost:8080/api/gpus'))['gpus']

    def agent(self, *args):
        self.show(*AGENT, *args)

    def metric(self, expr):
        """[(labels, value)] from the Prometheus that the chart installs."""
        reply = json.loads(self.quiet('get', '--raw', PROMETHEUS + urllib.parse.quote(expr)))
        return [(r['metric'], float(r['value'][1])) for r in reply['data']['result']]

    def fresh_namespace(self):
        self.quiet('delete', 'namespace', NS, '--ignore-not-found', '--timeout=120s')
        self.quiet('create', 'namespace', NS)


def step(text):
    print(f'\n== {text}', flush=True)


def wait(what, check, timeout=180, start=None):
    """Poll until check() holds; say how long that took, since start if given."""
    start = start or time.monotonic()
    while not check():
        if time.monotonic() - start > timeout:
            raise Failed(f'gave up after {timeout} s waiting for: {what}')
        time.sleep(2)
    print(f'  after {time.monotonic() - start:3.0f} s: {what}', flush=True)


def allocate(k, _):
    if k.capacity() != 8:
        raise Failed(f'this demo is written for 8 GPUs and the cluster has {k.capacity()}; run "profile mi300x" first')
    pods = f'{WORKLOADS}/several-gpus-{k.allocator}.yaml'
    k.fresh_namespace()
    step("What AMD's " + ('DRA driver published' if k.allocator == 'dra' else 'device plugin registered'))
    k.show_capacity()
    step('One pod takes four GPUs and sees those four')
    k.show('-n', NS, 'apply', '-f', pods, '-l', 'step=first')
    k.show('-n', NS, 'wait', 'pod/half-node', '--for=condition=Ready', '--timeout=180s')
    k.show('-n', NS, 'exec', 'half-node', '--', 'ls', '-l', '/dev/kfd', '/dev/dri')
    if k.allocator == 'dra':
        k.show('-n', NS, 'get', 'resourceclaims')
    step('A pod that wants all eight has to wait')
    k.show('-n', NS, 'apply', '-f', pods, '-l', 'step=second')
    k.show('-n', NS, 'wait', 'pod/whole-node', '--for=jsonpath={.status.conditions[?(@.type=="PodScheduled")].status}=False',
           '--timeout=60s')
    k.show('-n', NS, 'get', 'pod', 'whole-node', '-o',
           'jsonpath={.status.phase}: {.status.conditions[?(@.type=="PodScheduled")].message}{"\\n"}')
    step('The first pod ends, its GPUs come back and the second one starts')
    k.show('-n', NS, 'delete', 'pod', 'half-node')
    k.show('-n', NS, 'wait', 'pod/whole-node', '--for=condition=Ready', '--timeout=180s')
    k.show('-n', NS, 'exec', 'whole-node', '--', 'ls', '/dev/dri')


def service(k, args):
    k.fresh_namespace()
    step('Deploy a service that holds one GPU and 48 GiB of its memory')
    k.show('-n', NS, 'apply', '-k', f'{WORKLOADS}/gpu-service/{k.allocator}')
    if args.replicas > 1:
        k.show('-n', NS, 'scale', 'deployment/gpu-service', f'--replicas={args.replicas}')
    k.show('-n', NS, 'rollout', 'status', 'deployment/gpu-service', '--timeout=300s')
    k.show('-n', NS, 'logs', '-l', 'app=gpu-service', '--prefix')
    step('Send it one request that takes a minute')
    url = f'/api/v1/namespaces/{NS}/services/gpu-service:80/proxy/work?seconds=60'
    print(f"\n$ kubectl get --raw '{url}'", flush=True)
    request = subprocess.Popen(['kubectl', '--context', k.context, 'get', '--raw', url])
    try:
        step('Meanwhile AMD\'s exporter reports the pod, its memory and its load')
        mine = f'{{namespace="{NS}"}}'

        def loaded():
            return any(value >= 80 for _, value in k.metric('amd_gpu_gfx_activity' + mine))

        wait('amd_gpu_gfx_activity is above 80 % for the pod in Prometheus', loaded, 58)
        for name in ('amd_gpu_gfx_activity', 'amd_gpu_used_vram', 'amd_gpu_package_power'):
            for labels, value in k.metric(name + mine):
                print(f"  {name}{{gpu_id=\"{labels['gpu_id']}\", pod=\"{labels['pod']}\"}} {value:g}")
        step('The answer')
        if request.wait(timeout=60):
            raise Failed('the request failed')
    finally:
        request.kill()
    k.agent('amd-smi', 'monitor')


def fault(k, args):
    name, present = FAULTS[args.action]
    here = f'{name}{{gpu_id="{args.gpu}"}}'
    counts = k.allocator == 'device-plugin' and args.action in UNHEALTHY

    def reported(expected):
        values = [value for _, value in k.metric(here)]
        return bool(values) and all(present(v) == expected for v in values)

    status = {g['index']: g['status'] for g in k.fleet()}
    if status.get(args.gpu) != 'healthy':
        raise Failed(f'GPU {args.gpu} is {status.get(args.gpu, "not there")}; start from a healthy one, "cleanup" recovers them')
    before = len(status)
    if k.allocator == 'device-plugin':
        before -= sum(s in ('ecc_error', 'crashed') for s in status.values())
    # A recovery moments ago may not have reached everyone yet.
    wait('the GPU is healthy for Prometheus and the scheduler', lambda: reported(False) and k.capacity() == before)
    step(f'{args.action} on GPU {args.gpu}, with {before} GPUs in the cluster')
    k.agent('fakegpuctl', args.action, '-gpu', str(args.gpu))
    start = time.monotonic()
    try:
        wait(f'Prometheus shows it in {here}', lambda: reported(True), start=start)
        if counts:
            wait(f'allocatable went from {before} to {before - 1}', lambda: k.capacity() == before - 1, start=start)
            k.show_capacity()
        else:
            why = ("AMD's DRA driver v1.0.1 does not act on GPU health" if k.allocator == 'dra'
                   else "AMD's exporter does not count this one as an unhealthy GPU")
            print(f'  The scheduler still has {k.capacity()} GPUs: {why}.')
        k.agent('fakegpuctl', 'list')
        if args.keep:
            print(f'\nLeft in place. Recover with: python3 demo/run.py cleanup --context {k.context}')
            return
    except BaseException:
        k.quiet(*AGENT, 'fakegpuctl', 'recover', '-gpu', str(args.gpu))
        raise
    step('Recover, with no restart')
    k.agent('fakegpuctl', 'recover', '-gpu', str(args.gpu))
    start = time.monotonic()
    wait(f'Prometheus shows {here} back to normal', lambda: reported(False), start=start)
    if counts:
        wait(f'allocatable is {before} again', lambda: k.capacity() == before, start=start)


def upgrade(k, profile, partition):
    """Install the same release with other GPUs, as an operator would."""
    release = json.loads(run_helm(k, 'list', '-n', MOCK_NS, '--filter', '^fake-gpu$', '-o', 'json'))
    if not release:
        raise Failed(f'no release fake-gpu in namespace {MOCK_NS}; run demo/setup.sh')
    k.quiet('delete', 'namespace', NS, '--ignore-not-found', '--timeout=120s')
    chart = os.environ.get('FAKE_GPU_CHART', 'charts/fake-gpu')
    args = ['upgrade', 'fake-gpu', chart, '--version', release[0]['chart'].removeprefix('fake-gpu-'), '-n', MOCK_NS,
            '--reuse-values', '--set', f'gpu.profile={profile}', '--set', f'gpu.partition={partition}',
            '--wait', '--timeout', '5m']
    print('\n$ helm ' + ' '.join(args), flush=True)
    run_helm(k, *args)


def run_helm(k, *args):
    done = subprocess.run(['helm', '--kube-context', k.context, *args], cwd=ROOT, capture_output=True, text=True, check=False)
    if done.returncode:
        raise Failed(done.stderr.strip())
    return done.stdout


def published(k, profile, partition):
    """The allocator offers the GPUs of this profile, not those of the last."""
    fleet = k.fleet()
    if any(g['profile_slug'] != profile for g in fleet) or k.capacity() != len(fleet):
        return False
    if k.allocator == 'device-plugin':
        return True
    memory = {f"{g['memory_total_mb'] // 1024}Gi" for g in fleet}
    return all(d['capacity']['memory']['value'] in memory and
               d['attributes']['partitionProfile']['string'].startswith(partition.lower()) for d in k.devices().values())


def switch(k, profile, partition):
    step(f'Install {profile} in {partition} mode')
    upgrade(k, profile, partition)
    wait('the allocator offers the new GPUs', lambda: published(k, profile, partition))
    k.show_capacity()


def profile(k, args):
    switch(k, args.name, 'SPX')
    k.agent('fakegpuctl', 'list')


def partitions(k, _):
    switch(k, 'mi300x', 'DPX')
    if k.allocator == 'dra':
        k.fresh_namespace()
        step('Two containers of one pod, each on its own half of the same card')
        k.show('-n', NS, 'apply', '-f', f'{WORKLOADS}/partition-pair.yaml')
        k.show('-n', NS, 'wait', 'pod/partition-pair', '--for=condition=Ready', '--timeout=180s')
        for half in ('left', 'right'):
            k.show('-n', NS, 'exec', 'partition-pair', '-c', half, '--', 'ls', '/dev/dri')
        step('The devices behind it, with the PCI address they share')
        claim = k.json('-n', NS, 'get', 'resourceclaim', 'one-card')
        for result in claim['status']['allocation']['devices']['results']:
            address = k.devices()[result['device']]['attributes']['resource.kubernetes.io/pciBusID']['string']
            print(f"  {result['request']:<6} {result['device']:<12} {address}")
    print(f'\nWhole cards again: python3 demo/run.py profile mi300x --context {k.context}')


def cleanup(k, _):
    k.show('delete', 'namespace', NS, '--ignore-not-found', '--timeout=120s')
    fleet = k.fleet()
    for gpu in fleet:
        if gpu['status'] != 'healthy':
            k.agent('fakegpuctl', 'recover', '-gpu', str(gpu['index']))
    wait(f'all {len(fleet)} GPUs can be allocated', lambda: k.capacity() == len(fleet))


def default_context():
    """kind-CLUSTER_NAME as demo/setup.sh makes it, else the current kubectl context."""
    if os.environ.get('CLUSTER_NAME'):
        return f'kind-{os.environ["CLUSTER_NAME"]}'
    try:
        current = subprocess.run(['kubectl', 'config', 'current-context'], capture_output=True, text=True, check=False)
    except OSError:
        return 'kind-fake-gpu'
    return current.stdout.strip() or 'kind-fake-gpu'


def main():
    common = argparse.ArgumentParser(add_help=False)
    common.add_argument('--context', default=default_context(), help='kubectl context (default: kind-$CLUSTER_NAME, else the current context)')
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest='command', required=True, metavar='DEMO')

    def command(run, text):
        sub = commands.add_parser(run.__name__, parents=[common], help=text, description=text)
        sub.set_defaults(run=run)
        return sub

    command(allocate, 'several GPUs in one pod, a pod that has to wait, release and reuse')
    command(service, 'a service that holds GPU memory and load, seen in Prometheus').add_argument(
        '--replicas', type=int, default=1, choices=range(1, 9), metavar='N', help='one GPU each, 1 to 8')
    sub = command(fault, 'break a GPU, follow it into the metrics and the scheduler, recover')
    sub.add_argument('action', nargs='?', default='ecc-error', choices=FAULTS)
    sub.add_argument('--gpu', type=int, default=0, metavar='N')
    sub.add_argument('--keep', action='store_true', help='leave the GPU broken')
    command(partitions, 'split every MI300X in two and give both halves of one to one pod')
    command(profile, 'install another GPU model').add_argument(
        'name', choices=sorted(p.stem for p in (ROOT / 'profiles').glob('*.yaml')))
    command(cleanup, 'delete the demo namespace and recover every GPU')
    args = parser.parse_args()
    try:
        k = Cluster(args.context)
        print(f'context {args.context}, allocator {k.allocator}')
        args.run(k, args)
    except Failed as error:
        sys.exit(f'\n{args.command}: {error}')
    except KeyboardInterrupt:
        sys.exit(130)


if __name__ == '__main__':
    main()
