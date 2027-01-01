# API and metrics

The agent on every node serves an HTTP API, the console and a metrics endpoint
on one port. In the Docker mode and on the example kind cluster that is
`localhost:8080`. There is no authentication, and the chart does not publish the port
on the nodes unless `dashboard.enabled` is set. Browsers may only change state from
the console itself; a change asked for by another origin gets
403, and a page there cannot read the answers. The check compares the page's origin
with the `Host` header of the request, so it does not stop DNS rebinding: a page on a
name that resolves to the agent is the same origin as the agent. The agent accepts
any `Host`, because NodePorts, port-forwards, ingresses and service names all bring
their own. Keep the port inside a trusted network, as below.

The agent listens on `:8080`, every interface, because Prometheus and the console
reach it over the pod network. Anyone who can connect can inject faults, so keep
the port inside a trusted network: do not publish it, and restrict it with a
NetworkPolicy (`networkPolicy.enabled` in the chart) or a firewall. The agent logs a warning at start when the address
is not a loopback one. To serve one machine only, start it with
`-api 127.0.0.1:8080`.

## Read

`uuid` is the one `amd-smi` and the SMI library print for the card. The agent
writes it in the form of the AMD GPU Agent, a version 8 UUID, and derives it from
the card's own identity, so the API and the tools cannot differ.

| Path | Answer |
| --- | --- |
| `GET /api/gpus` | All cards |
| `GET /api/gpus/N` | One card |
| `GET /api/system` | Name of the card, and the driver, ROCm and AMD SMI versions |
| `GET /api/profiles` | The cards the agent can switch to |
| `GET /api/partitions` | Partition mode and the modes the card has |
| `GET /api/trays`, `GET /api/trays/layout` | The console's drawing of the node |
| `GET /healthz` | 200 once the tree and the device nodes exist |
| `GET /metrics` | [Metrics](#metrics) |

A card:

```json
{
    "partition_index": 0,
    "memory_partition": "NPS1",
    "index": 2,
    "uuid": "5da3d389-71c7-890c-9fd7-78ce1533619f",
    "name": "AMD Instinct MI300X",
    "pci_bdf": "0000:47:00.0",
    "numa_node": 0,
    "architecture": "cdna3",
    "status": "ecc_error",
    "temperature_c": 44,
    "power_w": 136,
    "power_cap_w": 750,
    "utilization_pct": 3,
    "target_utilization_pct": 0,
    "memory_used_mb": 300,
    "memory_total_mb": 196608,
    "ecc_errors": 1,
    "retired_pages": 0,
    "throttled": false,
    "clock_gfx_mhz": 548,
    "clock_mem_mhz": 900,
    "partition": "SPX",
    "profile_slug": "mi300x"
}
```

`status` is one of `healthy`, `crashed`, `overheating`, `throttling`,
`ecc_error`, `page_retired` and `xgmi_link_down`.

## Actions

`POST /api/actions/ACTION?gpu=N` changes a card and returns its new state.

| Action | Parameters and defaults |
| --- | --- |
| `busy` | `util=85`, `mem=70`, both 0 to 100 percent |
| `overheat` | `temp=105`, 0 to 200 degrees |
| `ecc-error` | `count=1` |
| `retire-page` | `count=1`, 1 to 1024 |
| `crash`, `throttle`, `xgmi-down` | none |
| `recover`, `idle` | none; the two are the same |

The faults, which are all but `busy`, `idle` and `recover`, also take `set=1`.
Without it, repeating a fault recovers the card. With it, repeating changes
nothing and `count` is the total, not an addition.

```bash
curl -X POST 'localhost:8080/api/actions/overheat?gpu=1&temp=108&set=1'
curl -X POST 'localhost:8080/api/actions/recover?gpu=1'
```

## Other changes

| Call | Effect |
| --- | --- |
| `PATCH /api/gpus/N` | Sets readings from a JSON object such as `{"temperature_c": 70}`. Name, IDs, status, topology and total memory cannot be changed: a different value, an unknown field or a null answers 400. Use an action for a status. A crashed card answers 409 |
| `POST /api/workloads/start?gpu=N&lease=ID` | Load with `util` and `mem`, held until the same lease ends or expires. Starting a lease again renews it. An ID is at most 128 bytes and a card holds at most 64 leases, or the answer is 400 or 429 |
| `POST /api/workloads/renew?gpu=N&lease=ID` | Extends that lease by the lease TTL. 404 when it ended or expired |
| `POST /api/workloads/idle?gpu=N&lease=ID` | Ends that lease. The card is idle when the last one has ended |

A lease expires after the lease TTL, 30 seconds unless the agent runs with
`-lease-ttl 1m` (a Go duration), so a client that is killed before it can end its
lease does not keep the card busy. `fakegpuctl exec` renews its lease every 10
seconds; `-heartbeat` changes that, and it has to stay well below the TTL.
| `POST /api/profiles/switch?profile=NAME` | Replaces the cards of the running agent. The allocators [do not notice](../guides/install.md#change-the-cards) |
| `POST /api/profiles/switch-tray?gpu=N&profile=NAME` | Shows another card in one position, in the API and the console only |
| `POST /api/partitions/set?mode=MODE` | One of the modes `GET /api/partitions` lists for the model. The API, the console, the CDI spec, the nodes in `/dev` and the files of `amd-smi` follow. Sysfs and the allocators [do not](../guides/install.md#change-the-cards) |

## Errors

| Status | Reason |
| --- | --- |
| 400 | A parameter is unknown, missing or out of range. Nothing was changed |
| 403 | The request comes from another website |
| 404 | No such card or profile |
| 405 | A change was sent with GET, or a card was sent DELETE. The `Allow` header names the methods |
| 409 | The card has crashed, or the mode is fixed because the agent started in DPX |

## Metrics

`GET /metrics` answers in the Prometheus text format. Every metric has the labels
`gpu_id` and `card_model`; the first five also have `pci_bdf`.

| Metric | Unit |
| --- | --- |
| `gpu_temperature` | Degrees Celsius, edge |
| `gpu_power` | Watts |
| `gpu_gfx_activity` | Percent |
| `gpu_used_vram`, `gpu_total_vram` | Bytes |
| `gpu_clock` | MHz, with `clock_type` `gfx` or `mem` |
| `gpu_power_cap` | Watts |
| `gpu_ecc_uncorrectable` | Errors |
| `gpu_retired_pages` | Pages |
| `gpu_throttled` | 1 while throttled |
| `gpu_xgmi_link_up` | 0 if the card or another card of its hive lost its link |

AMD's exporter has different names, units and labels, see
[Telemetry](../guides/telemetry.md#metrics).

## `fakegpuctl`

The command line tool in the image is a client of this API:

```text
usage: fakegpuctl [-api URL] list
       fakegpuctl [-api URL] <action> -gpu N [key=value ...]
       fakegpuctl [-api URL] run scenario.yaml
       fakegpuctl [-api URL] exec -gpu N [-heartbeat 10s] [util=90 mem=70] -- command [args ...]
```

It sends `set=1` with faults unless you write `set=0`. The address comes from
`-api`, then `FAKE_GPU_API`, then `http://localhost:8080`.
