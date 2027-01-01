# Faults

A fault changes what the card reports, in every place the real one would show
up. It lasts until `recover`. A card has one status at a time: a second fault
replaces the first, but error and page counts stay until `recover`.

## Inject one

The console has a button for each fault. From a shell, use `fakegpuctl` inside
the agent:

```bash
alias fgpu='kubectl -n fake-gpu exec ds/fake-gpu -c node-agent --'

fgpu fakegpuctl ecc-error -gpu 2
fgpu fakegpuctl retire-page -gpu 3 count=2
fgpu fakegpuctl list
fgpu fakegpuctl recover -gpu 2
fgpu fakegpuctl recover -gpu 3
```

In the Docker mode the alias is the one from the
[README](../../README.md#try-it). The same calls work over HTTP:

```bash
curl -X POST 'localhost:8080/api/actions/ecc-error?gpu=2&set=1'
```

`set=1` puts the card into the fault whatever its state was. Without it a second
identical call recovers the card, which is what the console buttons do.
`fakegpuctl` always sends it. All parameters are in the
[API reference](../reference/api.md#actions).

## What each fault changes

| Fault | sysfs | AMD's exporter | From the agent |
| --- | --- | --- | --- |
| `crash` | Driver binding, DRM entries and the nodes in `/dev` are gone | `amd_gpu_health` 0, power 0, other readings 0, `amd_gpu_ecc_uncorrect_total` 1 | |
| `ecc-error` | `ras/umc_err_count` | `amd_gpu_ecc_uncorrect_total`, `amd_gpu_health` 0 | |
| `overheat` | hwmon at 105 C, clock down | Temperatures, both `violation` metrics at 100 | `gpu_throttled` 1 |
| `throttle` | Power and clock halved | Both `violation` metrics at 100 | `gpu_throttled` 1 |
| `retire-page` | `ras/gpu_vram_bad_pages` | nothing | `gpu_retired_pages` |
| `xgmi-down` | `xgmi_error`, link flags on both ends | nothing | `gpu_xgmi_link_up` 0 |

`amd-smi`, `rocm-smi` and the SMI library read the same state. `gpu_xgmi_link_up`
is 0 on every card that lost a link, so one broken card in a hive of eight turns
all eight to 0.

Of these, `crash` and `ecc-error` take the card out of scheduling when the
[device plugin](device-plugin.md#health) runs.
[DRA](dra.md#a-broken-card-stays-on-offer) does not react.

A crashed card accepts no other action until `recover`; the API answers 409. It
also reads as lost: `amd-smi list` still shows it, but every other `amd-smi` and
`rocm-smi` command that names it ends with error code -3, as it
does for a device that fell off the bus. `crash` sets `gpu_xgmi_link_up` to 0 as
well, for the card and for the others of its hive, like `xgmi-down`.

The six faults above are all there are: there is no power cap, GPU hang or
fall-off-the-bus fault, apart from `crash`. Fault state lives in the memory of the
agent. It is not saved, so a restart of the agent brings every card back to
healthy.

A crashed card reports power 0 and one uncorrectable ECC error through AMD SMI,
even when none was injected. The error is there because the exporter's high
resolution mode has no other record of a crash and calls a GPU unhealthy by its
uncorrectable counters alone. Separately, a power field that the card's
generation does not fill (`average_socket_power` on MI300 and later,
`current_socket_power` on MI200) reads `0xFFFF` (`UINT16_MAX`) instead of
`0xFFFFFFFF`, the not-available value that GPU Agent v1.5.4 tests for. The
chart's exporter is v1.5.2, which does not need either. For high resolution mode
the field list of the exporter needs `GPU_ECC_UNCORRECT_UMC`; the chart's
list has only `GPU_ECC_UNCORRECT_TOTAL`, so it would have to be added, see
[Telemetry](telemetry.md#why-v152).

`amd-smi metric --throttle` shows the limit a hot card hits as `socket_thermal`
and any other throttled card as `ppt`.

## Load

`busy` is not a fault. It sets utilization, and power, temperature and clocks
follow over the next minute:

```bash
fgpu fakegpuctl busy -gpu 0 util=95 mem=80
fgpu fakegpuctl exec -gpu 1 util=90 -- sleep 60
```

`busy` stays until `idle` or `recover`. `exec` ends with its command and returns
its exit code. While it runs it renews a lease on the card every 10 seconds
(`-heartbeat`); if `exec` is killed with SIGKILL, the agent frees the card once the
lease expires, 30 seconds by default (`-lease-ttl` of the agent).

## Script it

A scenario is a list of faults with times and expectations.
`fakegpuctl run` plays it and exits with an error when an expectation fails, so
a CI job can use it to test alert rules or a controller that drains nodes.

```yaml
name: ECC error on card 2
steps:
  - at: 0s
    gpu: 2
    do: ecc-error
    expect: {status: ecc_error, ecc_errors: ">= 1"}
    files:
      smi/gpu2: "~ ecc_error"
  - at: 5s
    gpu: 2
    do: recover
    expect: {status: healthy, ecc_errors: "0"}
    within: 10s
```

`expect` compares fields of `/api/gpus/N` with `==`, `!=`, `<`, `<=`, `>` or
`>=`. `files` looks at files below the state directory: `~ text` for a
substring, `lines N` for a line count, or a comparison. `{node}` in a path is
the KFD node of the GPU. Both are retried for
`within`, 30 seconds unless set.

The image has three examples in `/usr/share/fake-gpu/scenarios`; their sources
are in [examples/scenarios](../../examples/scenarios):

```bash
fgpu fakegpuctl run /usr/share/fake-gpu/scenarios/link-flap.yaml
```

```text
scenario: xGMI link flap with page retirement (4 steps)
[   0.0s] gpu 3 xgmi-down -> xgmi_link_down
[   0.0s] gpu 3 ok: status xgmi_link_down
[   5.0s] gpu 2 retire-page -> page_retired
[   5.0s] gpu 2 ok: retired_pages 4
[  20.0s] gpu 3 recover -> healthy
[  20.0s] gpu 3 ok: status healthy
[  25.0s] gpu 2 recover -> healthy
[  25.0s] gpu 2 ok: retired_pages 0, status healthy
scenario passed in 25.0s
```

## Kernel log

With `kernelLog.enabled=true` the agent writes a line to `/dev/kmsg` for every
fault and recovery. ECC, xGMI, overheating and throttling use the message
formats of the amdgpu driver; the rest is marked `fake-gpu`:

```text
amdgpu 0000:05:00.0: amdgpu: ERROR: GPU over temperature range(SW CTF) detected!
amdgpu 0000:05:00.0: fake-gpu: recovered
amdgpu 0000:05:00.0: fake-gpu: 2 VRAM page(s) retired
```

The nodes of a kind cluster share the kernel of the machine under them, so the
lines land in the log of the host.
