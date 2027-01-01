# Faults

```bash
python3 demo/run.py fault ACTION --gpu N
```

| Action | Metric in Prometheus | GPUs left with the device plugin |
| --- | --- | --- |
| `ecc-error` | `amd_gpu_ecc_uncorrect_total` rises | 7 of 8 |
| `crash` | `amd_gpu_edge_temperature` drops to 0 | 7 of 8 |
| `overheat` | `amd_gpu_edge_temperature` reaches 105 | 8 |
| `throttle` | `amd_gpu_violation_processor_hot_residency_percentage` rises | 8 |
| `retire-page` | `gpu_retired_pages` rises | 8 |
| `xgmi-down` | `gpu_xgmi_link_up` is 0 | 8 |

The `amd_` metrics come from AMD's exporter. It has none for retired pages and
xGMI links, so those two come from the agent.

## With the device plugin

AMD's exporter tells the device plugin which GPUs are healthy, and the plugin
takes the others out of `allocatable`. Nothing is restarted:

```text
$ kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- fakegpuctl ecc-error -gpu 0
GPU 0: ecc_error (47 C, 143 W, 3 %)
  after  12 s: Prometheus shows it in amd_gpu_ecc_uncorrect_total{gpu_id="0"}
  after  43 s: allocatable went from 8 to 7
```

A crash took 48 seconds on the same cluster, and the GPUs were back 31 and 59
seconds after `recover`. The exporter polls every 30 seconds and the plugin
reports every 10, so allow a minute. A pod that already holds the GPU keeps
running on it: the plugin only stops new pods from getting it.

This needs the exporter. With `metricsExporter.enabled=false` the plugin cannot
tell one GPU from another and keeps offering all of them.

## With DRA

AMD's DRA driver v1.0.1 does not act on GPU health. The metrics change as in
the table, while a GPU with an ECC error, or a crashed one, stays in the
ResourceSlice, where the scheduler can still pick it.

## Without the demo

```bash
kubectl -n fake-gpu exec ds/fake-gpu -- fakegpuctl throttle -gpu 1
kubectl -n fake-gpu exec ds/fake-gpu -- fakegpuctl run /usr/share/fake-gpu/scenarios/faults.yaml
curl -X POST 'localhost:8080/api/actions/throttle?gpu=1'
```

The first sets a fault and the second plays a script that checks five of them.
The third is what a console button sends: it toggles, so sending it again
recovers the GPU. No alert rules are installed.
