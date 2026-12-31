# Architecture

fake-gpu replaces what lies below AMD's software: the kernel driver's files and
the libraries that talk to the driver. Everything above it is the real thing.

```mermaid
flowchart TB
    profile[Profile, YAML] --> agent[node-agent]
    api[HTTP API, console, fakegpuctl] <--> agent
    subgraph files["/var/lib/fake-gpu on the node"]
        sys["sys: KFD, DRM and PCI tree"]
        smi["smi: state for the libraries"]
        driver["driver: libraries, header"]
    end
    agent --> sys & smi & driver
    agent --> dev["/dev/kfd, /dev/dri"]
    sys --> allocator["AMD's DRA driver or device plugin"]
    smi --> exporter["AMD's metrics exporter"]
    allocator --> kubelet
    dev --> pod
    kubelet --> pod
    exporter --> prometheus[Prometheus]
```

## The agent

`node-agent` runs once per node, privileged on Kubernetes because it creates
device nodes. At the start it loads a profile, writes the directory tree, creates
the nodes and then opens its API. `/healthz` answers only after that, so a ready
agent is a complete one.

From then on it holds the state of the cards in memory. A ticker moves power,
temperature and clocks once a second, and actions from the API change the state
directly. Both end in the same step, which writes the changed values to the files.
The files are what everybody else reads. State lives in the agent: a restart
clears faults and load.

| Path below `/var/lib/fake-gpu` | What it is for |
| --- | --- |
| `sys/` | The sysfs tree. AMD's DRA driver and device plugin get it as `/sys` |
| `dev/` | Copies of the device nodes, for containers without the node's `/dev` |
| `smi/` | One small text file per card, for the SMI library |
| `hip/` | Written by HIP clients: how much memory each holds |
| `driver/` | `libamd_smi.so`, `libfakehip.so` and `fakehip.h`, with CUSE also libdrm |
| `cdi/` | The CDI spec, also in `/etc/cdi` and `/var/run/cdi` |
| `health/` | Socket through which the exporter tells the device plugin about bad cards |

## Allocation

Neither AMD's DRA driver nor its device plugin talks to a card. They walk
`/sys/class/kfd`, `/sys/class/drm` and the PCI tree, and look for the nodes in
`/dev`. The chart mounts the mock's `sys` over `/sys` in their pods and changes
nothing else. What they publish, how the scheduler decides and how kubelet and the
container runtime inject devices is the normal path.

An init container makes them wait for the agent, because they look at the cards
only once. When the profile or partition changes, `helm upgrade` restarts them.

## Telemetry

The exporter's GPU Agent links against `libamd_smi.so.27`. The image replaces that
file by one that implements the calls the agent makes and returns "not supported"
for the rest of AMD's header. It reads `smi/` on every call, so a fault is visible
at the next poll. See [Telemetry](../guides/telemetry.md).

## Device nodes

`/dev/kfd` is 234:0 and the DRM nodes have major 226, as with the real driver, but
no driver answers for these cards, so opening them fails.
The optional [CUSE image](../guides/driver-mock.md) creates nodes with a process
behind each.

## User containers

A container gets device nodes and nothing else, like on a node with a real card:
libraries come from its image. The optional [NRI plugin](../guides/hip.md#in-a-pod)
adds the mock libraries to containers with a GPU.

## Source code

| Directory | Contents |
| --- | --- |
| `cmd/node-agent` | Start, staging of the files, device nodes |
| `pkg/profile` | Reads and checks profiles, splits cards for DPX |
| `pkg/fleet` | State of the cards, faults, the simulation of power and temperature |
| `pkg/sysfs` | The tree, its updates and the kernel log |
| `pkg/smistate`, `pkg/mocksmi` | The state files and the SMI library that reads them, in C |
| `pkg/hipshim` | `libfakehip.so`, in C |
| `pkg/mockdriver` | CUSE devices and the libdrm replacement |
| `pkg/cdi` | CDI specs |
| `pkg/console` | API, metrics and the console |
| `pkg/capture`, `cmd/capture-profile` | Turns a real card into a profile |
| `cmd/amd-smi`, `cmd/fakegpuctl`, `cmd/nri-plugin` | The command line tools and the NRI plugin |
