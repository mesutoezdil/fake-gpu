"""Pods that hold GPUs, and what their containers were really given.

Every check that hands out GPUs asks for them through these builders and
compares the device nodes inside the container with the exact GPUs allocated,
so a wrong card fails as surely as a missing one. For test/lib/e2e.py's
Kubectl, passed in as k.
"""
import re

import e2e

IMAGE = 'public.ecr.aws/docker/library/busybox:1.36'
BUS_ID = 'resource.kubernetes.io/pciBusID'
PCIE_ROOT = 'resource.kubernetes.io/pcieRoot'
agent = e2e.MockAPI(e2e.Kubectl())


def pod(name, *, gpus=0, claim=None, template=None, image=IMAGE, annotations=None, **spec):
    """A sleeping pod with gpus from the device plugin, or with a ResourceClaim."""
    main = {'name': 'main', 'image': image, 'command': ['sleep', '3600']}
    body = {'restartPolicy': 'Never', 'terminationGracePeriodSeconds': 0, 'containers': [main]}
    if gpus:
        main['resources'] = {'limits': {'amd.com/gpu': gpus}}
    if claim or template:
        main['resources'] = {'claims': [{'name': 'gpu'}]}
        source = {'resourceClaimName': claim} if claim else {'resourceClaimTemplateName': template}
        body['resourceClaims'] = [{'name': 'gpu', **source}]
    return {'apiVersion': 'v1', 'kind': 'Pod', 'metadata': {'name': name, 'annotations': annotations or {}},
            'spec': {**body, **spec}}


def request(name='gpu', *where, count=1, memory=None):
    """One request of a claim; where are CEL expressions a device must meet."""
    exactly = {'deviceClassName': 'gpu.amd.com', 'count': count,
               'selectors': [{'cel': {'expression': expression}} for expression in where]}
    if memory:
        exactly['capacity'] = {'requests': {'memory': memory}}
    return {'name': name, 'exactly': exactly}


def claim(name, *requests, constraints=()):
    return {'apiVersion': 'resource.k8s.io/v1', 'kind': 'ResourceClaim', 'metadata': {'name': name},
            'spec': {'devices': {'requests': list(requests) or [request()], 'constraints': list(constraints)}}}


def template(name, *requests):
    return {'apiVersion': 'resource.k8s.io/v1', 'kind': 'ResourceClaimTemplate', 'metadata': {'name': name},
            'spec': {'spec': claim(name, *requests)['spec']}}


def at(bdf):
    """CEL expression for the GPU at a PCI address."""
    return f'device.attributes["resource.kubernetes.io"].pciBusID == "{bdf}"'


def quantity(text):
    number, suffix = re.fullmatch(r'(\d+)([KMGT]i)?', text).groups()
    return int(number) << (10 * ' KMGT'.index(suffix[0]) if suffix else 0)


def published(k):
    """The devices AMD's DRA driver publishes, by name, attributes flattened."""
    slices = [s['spec'] for s in k.items('resourceslices', namespace=None) if s['spec']['driver'] == 'gpu.amd.com']
    newest = max((s['pool']['generation'] for s in slices), default=0)
    devices = {}
    for piece in slices:
        # Slices of an older generation are leftovers the scheduler ignores.
        if piece['pool']['generation'] == newest:
            for device in piece.get('devices', []):
                devices[device['name']] = {
                    **{key: next(iter(value.values())) for key, value in device['attributes'].items()},
                    **{key: quantity(value['value']) for key, value in device['capacity'].items()}}
    return devices


def fleet_published(k):
    """published(k), once it lists exactly the GPUs the mock's API reports."""
    gpus = agent('/api/gpus')['gpus']
    assert gpus, 'the mock has no GPUs'
    want = sorted((g['index'], g['pci_bdf'], g['numa_node'], g['memory_total_mb'] << 20,
                   f'{g["partition"]}_{g["memory_partition"]}'.lower()) for g in gpus)
    devices = published(k)
    got = sorted((int(name.split('-')[1]), d[BUS_ID], d['numaNode'], d['memory'], d['partitionProfile'])
                 for name, d in devices.items())
    assert got == want, f'ResourceSlices list {got}, the mock has {want}'
    return devices


def nodes_of(names):
    """Files in /dev that belong to DRA devices; gpu-3-131 is card3 and renderD131."""
    nodes = {'kfd'}
    for name in names:
        _, card, render = name.split('-')
        nodes |= {'card' + card, 'renderD' + render}
    return nodes


# With the CUSE backend the agent has the node's /dev in /host-dev. Pods have
# no such directory.
LIST_NODES = '''
dev=/dev; [ ! -d /host-dev ] || dev=/host-dev
for node in $dev/kfd $dev/dri/*; do
    [ -e "$node" ] || continue
    [ -c "$node" ] || { echo "$node is not a character device" >&2; exit 1; }
    stat -c "%n %t:%T" "$node"
done'''


def parse_nodes(text):
    return {path.rsplit('/', 1)[1]: number for path, number in (line.split() for line in text.splitlines())}


def seen(k, name, container=None):
    """GPU device nodes in a container, as {file name: major:minor}."""
    return parse_nodes(k.exec(name, 'sh', '-c', LIST_NODES, container=container).stdout)


def held(k, claim_name):
    """Names of the devices allocated to a claim."""
    return [result['device'] for result in k.allocation(claim_name)]


def run_with_claim(k, name, claim_name):
    """Start a pod on a claim and return its devices, which its container must see."""
    k.apply(pod(name, claim=claim_name))
    k.ready(name)
    names = held(k, claim_name)
    nodes = set(seen(k, name))
    assert names and nodes == nodes_of(names), f'{name} was allocated {names} but sees {sorted(nodes)}'
    return names


def refused(k, name, reason='cannot allocate all claims'):
    """Wait until the scheduler has turned the pod down for this reason."""
    uid = k.get('pod', name)['metadata']['uid']

    def event():
        messages = [e['message'] for e in k.items('events')
                    if e['involvedObject'].get('uid') == uid and e['reason'] == 'FailedScheduling']
        assert any(reason in message for message in messages), messages
        return True

    e2e.wait_for(event, f'{name} is refused: {reason}')
    phase = k.get('pod', name)['status']['phase']
    assert phase == 'Pending', f'{name} is {phase}'


def cdi_specs(k, uid):
    """CDI files AMD's driver keeps on the node for a claim."""
    return [name for name in agent.sh('ls', '/var/run/cdi').split() if uid in name]


def uid_of(k, claim_name):
    return k.get('resourceclaim', claim_name)['metadata']['uid']


def restart_driver(k):
    """Replace the pod of AMD's DRA driver, wherever it was installed."""
    found = [d['metadata'] for d in k.items('daemonsets', all_namespaces=True)
             if d['metadata']['name'].endswith('-kubeletplugin')]
    assert len(found) == 1, f'expected one DRA driver: {found}'
    name, namespace = found[0]['name'], found[0]['namespace']
    generation = k.get('daemonset', name, namespace=namespace)['metadata']['generation']
    k.rollout_restart('daemonset/' + name, namespace=namespace)

    def replaced():
        ds = k.get('daemonset', name, namespace=namespace)
        status, want = ds['status'], ds['status']['desiredNumberScheduled']
        assert ds['metadata']['generation'] > generation, 'the restart did not reach the DaemonSet'
        return (status.get('observedGeneration') == ds['metadata']['generation'] and want > 0
                and status.get('updatedNumberScheduled') == want and status.get('numberReady') == want)

    e2e.wait_for(replaced, f'every pod of {name} is replaced and ready', timeout=180)


def allocatable(k, count):
    """Wait until the node offers exactly this many GPUs through the device plugin."""
    def offered():
        node, = k.items('nodes', namespace=None)
        got = node['status']['allocatable'].get('amd.com/gpu')
        assert got == str(count), f'allocatable amd.com/gpu is {got}'
        return True

    e2e.wait_for(offered, f'{count} GPUs allocatable', timeout=180)


def cards(k, name, count):
    """Card numbers of the count GPUs a pod sees; each comes with its render node."""
    nodes = set(seen(k, name))
    numbers = {int(node[4:]) for node in nodes if node.startswith('card')}
    assert len(numbers) == count and nodes == nodes_of(f'gpu-{n}-{128 + n}' for n in numbers), (name, sorted(nodes))
    return numbers
