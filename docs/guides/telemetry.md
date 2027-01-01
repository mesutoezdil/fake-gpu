# Telemetry

AMD's metrics exporter v1.5.2 and the GPU Agent inside it run unmodified. The
agent process asks `libamd_smi.so` about the cards, and the library is the part
that is replaced: it answers from the state of the mock.

```mermaid
flowchart LR
    state[Card state] --> smi[libamd_smi.so, mock]
    smi --> gpuagent[GPU Agent, AMD]
    gpuagent --> exporter[Metrics exporter, AMD]
    kubelet --> |which pod holds which card| exporter
    exporter --> prometheus[Prometheus]
    state --> |pages, xGMI, throttling| prometheus
    prometheus --> grafana[Grafana]
```

The [complete installation](install.md) includes all of it. Prometheus scrapes
every 15 seconds and keeps 24 hours. There is no persistent volume, so replacing
its pod loses the history.

## Look at it

Grafana is on [localhost:3000](http://localhost:3000) on the demo cluster, user `admin`,
password `fake-gpu`. Elsewhere, `kubectl -n fake-gpu port-forward svc/fake-gpu-grafana 3000:3000`
and the generated password from the Secret `fake-gpu-grafana` (see [install](install.md#security-defaults)). The dashboard is called "AMD GPUs". Give
it something to show:

```bash
kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- fakegpuctl busy -gpu 0 util=95
kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- fakegpuctl ecc-error -gpu 2
```

Prometheus has no host port:

```bash
kubectl -n fake-gpu port-forward svc/fake-gpu-prometheus 9090:9090
```

## Metrics

The exporter v1.5.2 publishes these for every card:

| Metric | Meaning |
| --- | --- |
| `amd_gpu_health` | 1 healthy, 0 after a crash or an uncorrectable ECC error |
| `amd_gpu_gfx_activity` | Utilization in percent |
| `amd_gpu_package_power`, `amd_gpu_average_package_power` | Watts |
| `amd_gpu_edge_temperature`, `amd_gpu_junction_temperature`, `amd_gpu_memory_temperature` | Degrees Celsius |
| `amd_gpu_clock` | MHz, with `clock_type` `system` or `memory` and one series per clock |
| `amd_gpu_total_vram`, `amd_gpu_used_vram`, `amd_gpu_free_vram` | MiB |
| `amd_gpu_ecc_correct_total`, `amd_gpu_ecc_uncorrect_total` | ECC errors |
| `amd_gpu_violation_processor_hot_residency_percentage`, `amd_gpu_violation_socket_thermal_residency_percentage` | 100 while the card throttles, else 0 |

There is also `amd_gpu_nodes_total` for the node. A card that a pod holds has
`pod`, `namespace` and `container` labels, with either allocator:

```text
amd_gpu_ecc_uncorrect_total{card_model="AMD Instinct MI300X",container="main",...,gpu_id="2",...,namespace="default",pod="hip-dra",...} 1
```

This version of the exporter has no metric for retired pages or xGMI links. The
bundled Prometheus takes `gpu_retired_pages`, `gpu_xgmi_link_up` and
`gpu_throttled` from the agent instead. They have no pod labels, because the agent
does not know who holds a card. The agent's own `/metrics` has
[more](../reference/api.md#metrics), which are not collected twice.

## How the readings move

The agent advances every card once a second. Utilization sets the power, power
sets a temperature the card approaches slowly, and the clock follows the load. An
idle card wobbles by a few percent. A card that reaches 100 C halves its power
and clock until it is cooler. A crashed card reads zero.

These are plausible curves, not measurements. Do not derive thresholds for real
hardware from them.

## Use your own Prometheus

Clusters with the Prometheus Operator can switch the bundled stack off and get
ServiceMonitors:

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set monitoring.enabled=false \
    --set metricsExporter.serviceMonitor.enabled=true \
    --set metricsExporter.dashboard.enabled=true \
    --set prometheus.serviceMonitor.enabled=true
```

One monitor covers AMD's exporter, the other the agent, and the dashboard comes as
a ConfigMap that Grafana's sidecar finds. `prometheus` in
this chart means the agent's metrics; `monitoring.prometheus` is the bundled
server.

To try it without an operator of your own, this installs kube-prometheus-stack in
the namespace `monitoring`, loads the dashboard into its Grafana and changes the
release as above:

```bash
FAKE_GPU_CHART=charts/fake-gpu scripts/setup-monitoring.sh
kubectl -n monitoring port-forward svc/monitoring-grafana 3000:80
```

Without `FAKE_GPU_CHART` the script takes the published chart. If the bundled
Grafana still has port 3000, pick another one for the port-forward.

## Why v1.5.2

The exporter image stays on v1.5.2 although `amdsmi.h` in the mock is from
v1.5.4. v1.5.4 was tried and breaks the demo suites. With high resolution mode
off it serves metrics from a snapshot store and never resets the gauges, so the
series of a deleted pod stays and can be served instead of the pod that now holds
the card. That is a bug in the exporter, which no change to the mock can fix.
The header is safe to keep ahead of the agent: between the two tags only extra
GPU block values and `AMDSMI_GPU_BLOCK_LAST` changed. The details and the
revisit condition are in
[deploy/metrics-exporter/UPSTREAM.md](../../deploy/metrics-exporter/UPSTREAM.md)
and [pkg/mocksmi/UPSTREAM.md](../../pkg/mocksmi/UPSTREAM.md).

## Limits

The exporter is built for amd64. On arm64 the image runs it with QEMU, which works
but starts slowly. Values the mock does not have, such as fan speed or voltage,
are missing rather than zero.

`scripts/ci/cluster.sh telemetry` checks the whole path, from a fault to the
Grafana panel.
