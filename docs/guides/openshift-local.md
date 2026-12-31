# OpenShift Local

`demo/openshift-local/tiny-llm` installs the mock cards on a single-node
OpenShift cluster, schedules a pod on `amd.com/gpu`, and asks the web server in
it for a scripted sentence. The point is what OpenShift adds: CRI-O instead of
containerd, and security context constraints.

The demo installs the published chart 0.1.0 and its images, which are not public
yet, so it needs a release you can pull. It was not run for this version of the
documentation.

## Requirements

- OpenShift Local (`crc`) with its virtual machine, and a pull secret from Red
  Hat in a file
- `oc`, Helm, and Python 3 with PyYAML
- A cluster without other GPUs. The script stops if the current context is not
  `api.crc.testing`.

## Run it

```bash
PULL_SECRET_FILE=$HOME/pull-secret.txt demo/openshift-local/tiny-llm/setup.sh

eval "$(crc oc-env)"
oc login -u kubeadmin https://api.crc.testing:6443

demo/openshift-local/tiny-llm/run.py install
```

`crc console --credentials` prints the password. `install` waits for eight GPUs in
`allocatable`, starts the pod and checks the answer; `verify` repeats the check.
`run.py render` prints the manifests without touching a cluster.

## How it differs from a normal installation

`helm install` alone is not enough, because the agent and the device plugin need
privileges that OpenShift does not give by default. The script renders the chart
with [values.yaml](../../demo/openshift-local/tiny-llm/values.yaml), lets both
run as the service account `mock-node`, and allows only that account the
`privileged` constraint. The pod with the GPU runs under `restricted-v2`, like any
other application.

DRA, NRI, the exporter and the monitoring stack are off.

## Remove it

```bash
demo/openshift-local/tiny-llm/run.py cleanup
crc delete
```

`crc delete` removes the virtual machine with everything in it.
