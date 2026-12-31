# fake-gpu

fake-gpu gives a machine without a GPU the files, device nodes and libraries of
AMD Instinct cards. AMD's device plugin, DRA driver and metrics exporter run
against them unmodified, so Kubernetes schedules the cards and Prometheus sees
them heat up, throttle and fail.

No GPU code runs. A pod gets `/dev/kfd` and a render node, and a program that
expects a working driver behind them stops there.
[Simulation depth](reference/simulation-depth.md) says for every surface where
that line is.

## Start

- On one machine, without a cluster: the Docker commands at the top of the
  [README](../README.md#one-minute-no-cluster).
- On a kind cluster, scheduling only: the [quick start](getting-started.md).
- With Prometheus and Grafana, other cards or your own cluster:
  [Install on Kubernetes](guides/install.md).

## Find a page

| Question | Page |
| --- | --- |
| How does a pod ask for a GPU? | [Device plugin](guides/device-plugin.md) with `amd.com/gpu`, or [DRA](guides/dra.md) with a claim |
| Can two containers share one MI300X? | [Partitions of one card](guides/partition-allocation.md) |
| How do I break a card, by hand or from CI? | [Faults](guides/faults.md) |
| What ends up in Prometheus and Grafana? | [Telemetry](guides/telemetry.md) |
| Can a HIP program run? | [HIP programs](guides/hip.md) |
| Can a program open the device nodes? | [CUSE and libdrm](guides/driver-mock.md) |
| Does it work on OpenShift? | [OpenShift Local](guides/openshift-local.md) |
| Which HTTP calls and metrics are there? | [API and metrics](reference/api.md) |
| How do the parts fit together? | [Architecture](reference/architecture.md) |
| Which cards are there, and which numbers are estimates? | [GPU profiles](reference/profiles.md) |
| Something does not work | [Troubleshooting](troubleshooting.md) |

The [demos](../demo/README.md) are scripted walkthroughs for showing any of
this to other people.
