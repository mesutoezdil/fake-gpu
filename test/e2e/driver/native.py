#!/usr/bin/env python3
"""Open the CUSE devices of a running agent, without a cluster.

The agent runs privileged in one container. Every probe runs in a second,
unprivileged one that may only use the agent's device major, as a workload
would. Needs a Linux host with the cuse module and an image built from
deploy/driver-mock/Dockerfile.
"""
import os
import re
import select
import subprocess
import sys
import uuid
from contextlib import contextmanager
from errno import ENODEV
from pathlib import Path

REPO = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(REPO / 'test/lib'))
import e2e

RUNTIME = os.environ.get('CONTAINER_RUNTIME', 'docker')
IMAGE = os.environ.get('DRIVER_IMAGE', 'local/fake-gpu-driver:test')
ROOT = '/var/lib/fake-gpu'
HOST_DEV = '/host-dev'  # a volume stands in for the host's /dev


def runtime(*args, check=True):
    return e2e.run([RUNTIME, *args], check=check).stdout.strip()


def field(text, key):
    """The first value of a key in a profile; no YAML module on CI hosts."""
    return re.search(rf'^\s*{key}:\s*"?([^"#\n]+?)"?\s*(?:#.*)?$', text, re.M).group(1)


class Profile:
    def __init__(self, path):
        text = path.read_text()
        self.slug = path.stem
        self.name = field(text, 'name')
        self.cus = field(text, 'cu_count')
        self.vram = field(text, 'vram_size_bytes')
        self.gpus = len(set(re.findall(r'\b[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b', text)))

    def nodes(self):
        return sorted([f'card{i}' for i in range(self.gpus)] + [f'renderD{128 + i}' for i in range(self.gpus)])


class Agent:
    """One agent container, with state and host /dev in volumes that outlive it."""

    def __init__(self):
        self.name = f'fake-gpu-native-{uuid.uuid4().hex[:8]}'
        self.volumes = {f'{self.name}-state': ROOT, f'{self.name}-dev': HOST_DEV}

    def start(self, profile, partition='SPX'):
        mounts = [arg for name, path in self.volumes.items() for arg in ('-v', f'{name}:{path}')]
        runtime('run', '-d', '--name', self.name, '--privileged', '-p', '127.0.0.1::8080', *mounts, IMAGE,
                'node-agent', f'--config=/etc/fake-gpu/profiles/{profile.slug}.yaml', f'--partition={partition}',
                '--device-backend=cuse', f'--cuse-host-dev={HOST_DEV}')
        self.url = 'http://' + runtime('port', self.name, '8080/tcp').splitlines()[0]
        e2e.wait_for(lambda: e2e.http_json(self.url + '/api/gpus'), 'agent serves its API', timeout=60)

    def post(self, path):
        return e2e.http_json(f'{self.url}/api/{path}', method='POST')

    def sh(self, script, check=True):
        return runtime('exec', self.name, 'sh', '-ec', script, check=check)

    def major(self):
        return self.sh(f'cat {ROOT}/device-major')

    def remove(self):
        runtime('rm', '-f', self.name, check=False)

    def consumer_args(self, *command):
        return ['--device-cgroup-rule', f'c {self.major()}:* rw',
                '-v', f'{self.name}-state:{ROOT}:ro',
                '-e', f'LD_LIBRARY_PATH={ROOT}/driver/usr/lib64', IMAGE, *command]

    def consumer(self, *command, check=True):
        return e2e.run([RUNTIME, 'run', '--rm', *self.consumer_args(*command)], check=check)

    def probe(self, profile, index, check=True):
        return self.consumer('driver-probe', f'{ROOT}/dev/dri/renderD{128 + index}',
                             profile.cus, profile.vram, profile.name, check=check)

    @contextmanager
    def hold(self, index):
        args = self.consumer_args('driver-probe', f'{ROOT}/dev/dri/renderD{128 + index}', '--hold')
        name = f'{self.name}-hold'
        child = subprocess.Popen([RUNTIME, 'run', '--rm', '--name', name, '-i', *args],
                                 text=True, stdin=subprocess.PIPE, stdout=subprocess.PIPE)

        def receive():
            assert select.select([child.stdout], [], [], 30)[0], 'held probe did not reply'
            return child.stdout.readline().strip()

        def query():
            child.stdin.write('\n')
            child.stdin.flush()
            return receive()

        try:
            assert receive() == 'ready', 'held probe could not initialize'
            yield query
        finally:
            child.stdin.close()
            child.stdout.close()
            try:
                child.wait(timeout=10)
            except subprocess.TimeoutExpired:
                runtime('rm', '-f', name, check=False)
                child.kill()
                child.wait()

    def files(self, directory):
        """What a directory in the volumes holds; works without the agent."""
        mounts = [arg for name, path in self.volumes.items() for arg in ('-v', f'{name}:{path}')]
        return sorted(runtime('run', '--rm', *mounts, IMAGE, 'ls', directory).split())


def check_devices(agent, profile):
    for directory in (f'{ROOT}/dev/dri', f'{HOST_DEV}/dri'):
        assert agent.files(directory) == profile.nodes(), (directory, agent.files(directory), profile.nodes())
    for index in range(profile.gpus):
        print(agent.probe(profile, index).stdout.strip(), flush=True)
    # The other two kinds of node open as well.
    agent.consumer('sh', '-ec', f'exec 3<>{ROOT}/dev/kfd 4<>{ROOT}/dev/dri/card0')


def check_faults(agent, profile):
    with agent.hold(1) as query:
        assert query() == '0 0'
        for fault in ('crash', 'ecc-error'):
            agent.post(f'actions/{fault}?gpu=1')
            refused = agent.probe(profile, 1, check=False)
            assert refused.returncode == 1 and 'FAIL: initialize' in refused.stdout, (fault, refused)
            assert query() == f'{-ENODEV} {-ENODEV}', fault
            if fault == 'crash':
                left = agent.files(f'{HOST_DEV}/dri')
                assert set(profile.nodes()) - set(left) == {'card1', 'renderD129'}, left
            agent.probe(profile, 0)  # its neighbour is unaffected
            agent.post('actions/recover?gpu=1')
            assert agent.files(f'{HOST_DEV}/dri') == profile.nodes()
            e2e.wait_for(lambda: agent.probe(profile, 1), f'GPU 1 answers after {fault}', timeout=30)
            assert query() == '0 0', fault


def main():
    # A WSL guest has no KFD or DRM nodes to open.
    profiles = {p.stem: Profile(p) for p in sorted((REPO / 'profiles').glob('*.yaml')) if 'mode: wsl' not in p.read_text()}
    large, small = profiles['mi300x'], profiles['mi300a']
    assert large.gpus > small.gpus > 1, 'the shrink checks need a larger and a smaller profile'
    agent = Agent()
    try:
        agent.start(large)
        for profile in [*profiles.values(), large]:
            agent.post(f'profiles/switch?profile={profile.slug}')
            check_devices(agent, profile)
            e2e.ok(f'{profile.slug}: {profile.gpus} GPUs open and report their capacity')

        check_faults(agent, large)
        e2e.ok('a faulty GPU is refused and comes back')

        runtime('kill', agent.name)
        agent.remove()
        agent.start(small)
        check_devices(agent, small)
        e2e.ok('an agent killed with more GPUs leaves no nodes behind for the next')

        # Without its helper a device is gone, so the agent must not carry on.
        # The container may be gone before the exec reports back.
        agent.sh('for p in /proc/[0-9]*; do [ "$(cat $p/comm)" != mock-device ] || { kill -9 "${p#/proc/}"; break; }; done',
                 check=False)
        assert runtime('wait', agent.name) == '1', 'agent survived the loss of a device'
        agent.remove()
        e2e.ok('the agent fails when a device helper dies')

        agent.start(small)
        runtime('stop', agent.name)
        assert runtime('inspect', '-f', '{{.State.ExitCode}}', agent.name) == '0', 'unclean shutdown'
        assert agent.files(f'{ROOT}/dev/dri') == agent.files(f'{HOST_DEV}/dri') == []
        assert 'device-major' not in agent.files(ROOT) and 'kfd' not in agent.files(HOST_DEV)
        e2e.ok('a clean shutdown removes every node')
        agent.remove()

        agent.start(large, 'DPX')
        large.gpus *= 2
        check_devices(agent, large)
        e2e.ok('in DPX both halves of a card report the whole card')
    except BaseException:
        print(e2e.run([RUNTIME, 'logs', '--tail', '50', agent.name], check=False).stderr, file=sys.stderr)
        raise
    finally:
        agent.remove()
        runtime('volume', 'rm', '-f', *agent.volumes, check=False)
    print('PASS: native CUSE opens, libdrm capacity, faults and restarts')


if __name__ == '__main__':
    main()
