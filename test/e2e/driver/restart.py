#!/usr/bin/env python3
"""The agent's container restarts in place, after a crash or a clean stop.

The signal goes to node-agent, not to the container's init, so what follows is
kubelet's own restart. Pods that mounted the tree before must still see it,
hence the directories have to be the same ones afterwards.
"""
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'lib'))
import e2e

SIGNALS = {'unclean': 'KILL', 'graceful': 'TERM'}
k = e2e.Kubectl(namespace='fake-gpu')
agent = e2e.MockAPI(k)


def state():
    """The agent's pod: its UID, and restarts and readiness of its container."""
    [pod] = k.items('pods', selector='app.kubernetes.io/name=fake-gpu')
    container = next((c for c in pod['status'].get('containerStatuses', []) if c['name'] == 'node-agent'), {})
    return pod['metadata']['uid'], container.get('restartCount', 0), container.get('ready', False)


def directories():
    return agent.sh('stat', '-c', '%n %i', '/var/lib/fake-gpu/sys', '/var/lib/fake-gpu/smi')


def main():
    how = os.environ.get('PROVIDER_RESTART_MODE', 'unclean')
    uid, restarts, _ = state()
    mounted = directories()
    pid = agent.sh('pidof', 'node-agent').strip()
    # This session ends with the container, so its exit status says nothing.
    k('exec', '-n', 'fake-gpu', 'ds/fake-gpu', '-c', 'node-agent', '--', 'sh', '-c', f'kill -{SIGNALS[how]} {pid}', check=False)
    e2e.wait_for(lambda: state()[1] > restarts and state()[2], 'the agent is back', timeout=180, interval=2)
    assert state()[0] == uid, 'the pod was replaced instead of restarted'
    assert directories() == mounted, f'the tree moved: {mounted} became {directories()}'
    e2e.ok(f'after the {how} end the agent restarts in the same pod, on the same directories')


if __name__ == '__main__':
    main()
