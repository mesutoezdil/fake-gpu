#!/usr/bin/env python3
"""Claims from allocation to release, and across a restart of AMD's driver.

Needs every GPU of a single-node cluster free.
"""
import os
import sys
from pathlib import Path

HERE = Path(__file__).resolve()
sys.path[:0] = [str(HERE.parents[1]), str(HERE.parents[2] / 'lib')]
import gpupod

import e2e

NS = os.environ.get('LIFECYCLE_NS', 'amd-dra-lifecycle')
k = e2e.Kubectl(namespace=NS)


def two_gpus():
    k.apply(gpupod.claim('pair', gpupod.request(count=2)))
    names = gpupod.run_with_claim(k, 'pair', 'pair')
    assert len(set(names)) == 2, names
    e2e.ok('a claim for two GPUs delivers two, and only their nodes')


def released(claim_name, uid):
    """The claim has no GPU any more and its CDI file is gone."""
    assert not gpupod.held(k, claim_name), claim_name + ' is still allocated'
    assert not gpupod.cdi_specs(k, uid), 'CDI file left behind'
    return True


def explicit_claim():
    """A claim made by hand outlives its pods, but not its allocation."""
    uid = gpupod.uid_of(k, 'pair')
    assert len(gpupod.cdi_specs(k, uid)) == 1, 'AMD\'s driver wrote no CDI file for a running pod'
    k.delete('pod', 'pair')
    e2e.wait_for(lambda: released('pair', uid), 'claim released')
    e2e.ok('without its pod a claim stays, but gives up its GPUs and its CDI file')

    names = gpupod.run_with_claim(k, 'pair-next', 'pair')
    assert len(set(names)) == 2, names
    e2e.ok('the next pod gets the claim allocated again')
    k.delete('pod', 'pair-next')
    k.delete('resourceclaim', 'pair')
    e2e.wait_for(lambda: not gpupod.cdi_specs(k, uid), 'CDI file removed with the claim')
    e2e.ok('deleting the claim leaves nothing of it on the node')


def full_node(devices):
    k.apply(gpupod.claim('all', gpupod.request(count=len(devices))))
    names = gpupod.run_with_claim(k, 'all', 'all')
    assert set(names) == set(devices), names
    k.apply(gpupod.claim('late'))
    k.apply(gpupod.pod('late', claim='late'))
    gpupod.refused(k, 'late')
    assert not gpupod.held(k, 'late'), 'a GPU was given out twice'
    e2e.ok(f'one claim can hold all {len(devices)} GPUs, the next one waits')
    k.delete('pod', 'all')
    k.ready('late')
    names = gpupod.held(k, 'late')
    assert set(gpupod.seen(k, 'late')) == gpupod.nodes_of(names) and len(names) == 1, names
    e2e.ok('the waiting pod starts as soon as they are released')


def driver_restart():
    """'late' keeps running while the driver is replaced."""
    def state():
        pod = k.get('pod', 'late')
        return (gpupod.held(k, 'late'), gpupod.cdi_specs(k, gpupod.uid_of(k, 'late')), pod['metadata']['uid'],
                pod['status']['containerStatuses'][0]['containerID'], gpupod.seen(k, 'late'))

    before = state()
    gpupod.restart_driver(k)
    e2e.wait_for(lambda: gpupod.fleet_published(k), 'ResourceSlices are back')
    assert state() == before, (before, state())
    e2e.ok('a driver restart leaves a running pod, its GPU and its CDI file alone')


def second_consumer():
    """A pod the restarted driver has to prepare joins 'late' on its claim."""
    names = gpupod.held(k, 'late')
    assert gpupod.run_with_claim(k, 'guest', 'late') == names, 'the allocation changed'
    users = k.get('resourceclaim', 'late')['status']['reservedFor']
    assert {user['name'] for user in users} == {'late', 'guest'}, users
    allocated = [c['metadata']['name'] for c in k.items('resourceclaims') if gpupod.held(k, c['metadata']['name'])]
    assert allocated == ['late'], allocated
    e2e.ok('two pods share one claim and its GPU')

    k.delete('pod', 'late')
    e2e.stays(lambda: gpupod.held(k, 'late') == names and gpupod.cdi_specs(k, gpupod.uid_of(k, 'late')),
              'the claim is held while one of its pods is left', seconds=3)
    k.delete('pod', 'guest')
    uid = gpupod.uid_of(k, 'late')
    e2e.wait_for(lambda: released('late', uid), 'claim released')
    e2e.ok('it is released with the last of them, not the first')


def fresh_claim():
    k.apply(gpupod.claim('fresh'))
    gpupod.run_with_claim(k, 'fresh', 'fresh')
    e2e.ok('the restarted driver prepares new claims')


def main():
    with e2e.scratch_namespace(k, NS, keep=e2e.env_flag('KEEP'), wait=True):
        devices = e2e.wait_for(lambda: gpupod.fleet_published(k), 'ResourceSlices match the mock')
        two_gpus()
        explicit_claim()
        full_node(devices)
        driver_restart()
        second_consumer()
        fresh_claim()
    e2e.summary()


if __name__ == '__main__':
    main()
