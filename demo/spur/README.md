# Spur

[Spur](https://github.com/ROCm/spur) is AMD's batch scheduler with Slurm's
commands. This demo runs release 0.17.0 unmodified and lets it hand out the
mock's GPUs through AMD's device plugin.

```bash
demo/spur/setup.sh
demo/spur/run.sh
demo/spur/setup.sh --teardown
```

`setup.sh` makes a second kind cluster, `amd-spur`, that opens no host ports, so
it can run next to the other demos. `run.sh` takes that cluster by default.
With `CLUSTER_NAME=other` for both scripts, or `run.sh kind-other`, it runs on
another one. It applies AMD's example manifests from
the 0.17.0 tag with one controller instead of three
([kustomization.yaml](kustomization.yaml)). They and the image come from GitHub
and Docker Hub.

`run.sh` submits two jobs that each want all eight GPUs. The second one waits in
Spur's queue without a pod, and starts when the first is done:

```text
$ kubectl -n spur get spurjobs
NAME     STATE     JOB ID
first    Running   4
second   Pending   5
The second job waits in Spur's queue. It has no pod for Kubernetes to schedule.
...
$ kubectl -n spur logs -l spur.amd.com/job-name=second
job 5 has 8 GPUs
```

Slurm's commands work inside the controller:

```bash
kubectl --context kind-amd-spur -n spur exec spurctld-0 -- spur nodes
kubectl --context kind-amd-spur -n spur exec spurctld-0 -- spur show job 1
```

The jobs only count their devices, and one node means no job across nodes. The
controller and the operator run without authentication, which is Spur's default
and fit for a throwaway cluster only. AMD publishes the image for amd64; on an
arm64 machine it runs under emulation, which Docker has to provide.
