# OpenShift Local

`demo/openshift-local/run.sh` installs the mock and AMD's device plugin on
[OpenShift Local](https://developers.redhat.com/products/openshift-local/overview)
and starts a service that holds one GPU. What OpenShift adds to a kind cluster
is CRI-O instead of containerd, SELinux, and security context constraints.

Nobody has run it on OpenShift yet. The same manifests work on kind, where the
service starts under the restricted Pod Security Standard.

## Before you start

You need `crc` with a pull secret from Red Hat, `kubectl`, Helm, Podman, and a registry
the cluster can pull from:

```bash
crc setup
crc start
IMAGE_REGISTRY=registry.example.com/me scripts/build-images.sh --push mock
```

AMD publishes the device plugin for amd64 only, so on an arm64 Mac the virtual
machine has to run amd64 programs.

## Install

```bash
export IMAGE_REGISTRY=registry.example.com/me
demo/openshift-local/run.sh install
demo/openshift-local/run.sh verify
```

`install` waits for the agent, the plugin and the service. `verify` lists the
devices in the pod, sends the service a request and fails unless OpenShift
admitted the pod under `restricted-v2`. `render` prints the manifests without a
cluster. The scripts use the context `crc-admin`; set `KUBE_CONTEXT` for another.

## What is different here

The agent creates device nodes and the plugin talks to kubelet, so both need the
`privileged` constraint. They share the service account `fake-gpu-node`, and only
that account may use it. The service gets its GPU without any extra right.

DRA, NRI, the exporter and the monitoring stack are off.

## Remove it

```bash
demo/openshift-local/run.sh cleanup    # both namespaces
crc delete                             # the virtual machine
```
