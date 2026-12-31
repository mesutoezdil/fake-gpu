<p align="center">
  <img src="docs/img/title.svg" alt="F@k£ @₥Đ" width="640">
</p>

fake-gpu puts eight AMD Instinct MI300X cards on a machine that has no GPU at all.

fake-gpu writes the files, device nodes and libraries that AMD's software
stack looks for: the KFD topology, the `amdgpu` sysfs attributes, `/dev/kfd`,
a `libamd_smi.so`, an `amd-smi`. AMD's own device plugin, DRA driver and
metrics exporter then run against it unmodified, so you can test scheduling,
monitoring and failure handling on a laptop or in CI. Nothing is computed:
no GPU code runs, there is no VRAM behind the numbers, no ioctl that does anything.

![the fake-gpu console, a mixing desk with a strip per card: two faders pushed up, one card throttling, one with retired pages, one with its xGMI link down](docs/img/console.png)

## One minute, no cluster

```bash
docker compose -f deploy/docker/compose.yaml up -d --build
alias fgpu='docker compose -f deploy/docker/compose.yaml exec fake-gpu'

fgpu fakegpuctl busy -gpu 0 util=95
fgpu fakegpuctl busy -gpu 4 util=70
fgpu fakegpuctl throttle -gpu 1
fgpu fakegpuctl retire-page -gpu 2 count=2
fgpu fakegpuctl xgmi-down -gpu 5
fgpu fakegpuctl list
```

```text
GPU  NAME                 STATUS          TEMP  POWER  UTIL  ECC  RETIRED
0    AMD Instinct MI300X  healthy         86 C  695 W  92 %  0    0
1    AMD Instinct MI300X  throttling      40 C  75 W   4 %   0    0
2    AMD Instinct MI300X  page_retired    46 C  163 W  7 %   0    2
3    AMD Instinct MI300X  healthy         46 C  123 W  0 %   0    0
4    AMD Instinct MI300X  healthy         76 C  577 W  73 %  0    0
5    AMD Instinct MI300X  xgmi_link_down  44 C  135 W  2 %   0    0
6    AMD Instinct MI300X  healthy         48 C  166 W  7 %   0    0
7    AMD Instinct MI300X  healthy         46 C  168 W  7 %   0    0
```

That listing was taken 45 seconds after the commands. GPU 0 needs about that
long to reach 86 C, because the lag is modelled; see [telemetry](#telemetry).
The console above is on [localhost:8080](http://localhost:8080): a fader is the
load of a card, a key a fault. And
`fgpu amd-smi monitor` prints the same state the way AMD's tool lays it out.
The container is unprivileged and leaves the host alone. Other containers read
the same cards by mounting the `state` volume at `/var/lib/fake-gpu`.

## On Kubernetes

You need kind v0.33 or newer, kubectl, Helm and Docker.

```bash
kind create cluster --name fake-gpu --image kindest/node:v1.37.0 \
    --config deploy/kind-node/kind-config.yaml

docker build -t fake-gpu:dev .
kind load docker-image fake-gpu:dev --name fake-gpu

helm install fake-gpu charts/fake-gpu -n fake-gpu --create-namespace \
    --set image.repository=fake-gpu --set image.tag=dev --set image.pullPolicy=Never \
    --set dra.image.repository=docker.io/rocm/k8s-gpu-dra-driver --set dra.image.tag=v1.0.0 \
    --set monitoring.enabled=false --set metricsExporter.enabled=false
```

Give it a minute, then `kubectl get resourceslices` shows eight devices
published by AMD's DRA driver. The [DRA guide](docs/guides/dra.md) requests one
from a pod. If you would rather schedule with `amd.com/gpu`, the
[device-plugin guide](docs/guides/device-plugin.md) swaps the allocator. For
Prometheus and Grafana fed by AMD's real exporter, follow the
[install guide](docs/guides/install.md); it needs two more images.

`kind delete cluster --name fake-gpu` removes everything.

## Faults

Each fault is a POST to the agent. The console keys and
`curl -X POST 'localhost:8080/api/actions/throttle?gpu=1'` toggle it: the same
call again recovers the card. `fakegpuctl` and scenarios add `set=1`, which puts
the card into the fault whatever state it was in, with exactly the `count` or
`temp` given, so a script gives the same result every time. `recover` clears
the fault and its counters.

| Action | Effect |
|---|---|
| `crash` | The card's device nodes and driver binding disappear |
| `overheat` | Edge temperature sits at 105 C and the card throttles itself |
| `ecc-error` | Uncorrectable ECC count rises and `ras/fatal_error` is set |
| `throttle` | Power budget and clocks are halved |
| `retire-page` | Pages appear in `ras/gpu_vram_bad_pages` and in AMD SMI |
| `xgmi-down` | `xgmi_error` is set and the xGMI links go down on both ends |
| `busy util=N` | The card holds N percent load until told otherwise, in whatever fault it has |
| `idle`, `recover` | Back to the profile defaults |

A fault shows up where the real thing would: in sysfs, through
`libamd_smi.so`, in `amd-smi`, and in Prometheus. Set `kernelLog.enabled=true`
and it also lands in the kernel log, which is off by default because kind
nodes share the host's kernel and the lines end up in your own `dmesg`.
[demo/faults](demo/faults/README.md) names the metric that carries each one.

### Scripted scenarios

A scenario file lists faults against a clock and what should be true after
each one. `fakegpuctl run` plays it and exits non-zero when a check fails, so a
CI job can assert that an alert rule or a remediation controller reacted.

```yaml
name: thermal runaway on card 0
steps:
  - at: 0s
    gpu: 0
    do: busy
    args: {util: "100"}
    expect: {utilization_pct: ">= 95", power_w: ">= 250"}
  - at: 70s
    gpu: 0
    do: overheat
    expect: {status: overheating, throttled: "true", clock_gfx_mhz: "< 1200"}
```

```text
$ fakegpuctl run examples/scenarios/thermal-runaway.yaml
scenario: thermal runaway on card 0 (4 steps)
[   0.0s] gpu 0 busy -> healthy
[   0.0s] gpu 0 ok: power_w >= 250, utilization_pct >= 95
[  10.0s] gpu 0 ok: temperature_c >= 60
[  70.0s] gpu 0 overheat -> overheating
[  70.0s] gpu 0 ok: clock_gfx_mhz < 1200, status overheating, throttled true
[  85.0s] gpu 0 recover -> healthy
[  85.0s] gpu 0 ok: status healthy, throttled false, utilization_pct < 8
scenario passed in 85.0s
```

`expect` reads any field the API returns for a card and waits up to `within`
(30 seconds unless set) for it to hold. [examples/scenarios](examples/scenarios)
has this one and an xGMI link flap.

## Telemetry

Load is the only input. Power follows utilization, temperature drifts toward
whatever that power settles at, and a card that reaches 100 C cuts its own
budget. Every second the agent rewrites the `amdgpu` attributes a monitoring
tool reads: hwmon temperatures and power, `gpu_busy_percent`,
`mem_info_vram_used`, the active level in `pp_dpm_sclk`.

AMD's GPU Agent and metrics exporter read the same state through the mock
`libamd_smi.so`, so what reaches Grafana carries AMD's metric names. Exporter
v1.5.2 has no metric for retired pages or xGMI link state. The bundled
Prometheus takes those two from the agent, as `gpu_retired_pages` and
`gpu_xgmi_link_up`.

## HIP memory

`libfakehip.so` implements the device and memory half of the HIP runtime:
`hipGetDeviceCount`, `hipGetDeviceProperties`, `hipSetDevice`, `hipMalloc`,
`hipFree`, `hipMemcpy`, `hipMemset`, `hipMemGetInfo` and their neighbours, with
the error codes HIP 6.4 returns. A program that only allocates and copies builds
against `fakehip.h` and runs here:

```c
#include <fakehip.h>

void *weights;
if (hipMalloc(&weights, (size_t)64 << 30) == hipErrorOutOfMemory)
    /* your out-of-memory path, testable without a GPU */;
```

Device memory is host memory mapped without reservation, so 64 GiB costs
nothing until it is written. The limit is the VRAM in the profile. Clients
sharing a writable state directory share it; a read-only client enforces it for
its own process and cannot publish usage. A forked child counts as a new client
and does not inherit its parent's allocations. On a crashed card every
allocation fails with `hipErrorOutOfMemory`.

What a process holds is added to the VRAM the agent reports, so it shows in
`amd-smi`, in sysfs and in Grafana, and it is released when the process exits or
is killed.

`ROCR_VISIBLE_DEVICES` picks cards first, and `HIP_VISIBLE_DEVICES`, or
`CUDA_VISIBLE_DEVICES` when that is unset or empty, then narrows and reorders
what is left. Both take indices and `GPU-<unique id>`, and both stop at the first
invalid entry. They differ as in ROCm: an empty `ROCR_VISIBLE_DEVICES` hides
every card while an empty `HIP_VISIBLE_DEVICES` hides none, and a repeated card
ends the first list but is skipped in the second.

`hipGetDeviceProperties` fills in name, unique ID, VRAM, compute units, clocks,
PCI address, architecture, LDS size and wave size, plus the values HIP sets alike
for every AMD device. The other fields are zero, among them registers, work-group
limits, textures and caches. `gcnArchName` is the bare target, `gfx942`, without
the `sramecc` and `xnack` suffixes. Two cards are peers when the KFD topology
links them.

The agent stages the library and header under `/var/lib/fake-gpu/driver/usr/`
for other containers to build against. For source that includes
`hip/hip_runtime.h`, put a file of that name on the include path with the line
`#include <fakehip.h>` in it. AMD's `device_query` sample builds and runs that
way.

It does not run kernels. A program that calls `hipLaunchKernel` or is linked
against the real `libamdhip64` will not load against it.

### Running real kernels

Kernels can still run, on the CPU. [examples/hip-cpu](examples/hip-cpu) builds
a HIP program against the HIP CPU Runtime and starts it with

```bash
fakegpuctl exec -gpu 0 util=90 -- saxpy 16777216 400
```

`exec` keeps the card busy while the command runs, returns its exit code and
releases its workload lease afterwards. Concurrent commands keep the card busy
until the last one exits, using their highest requested load. It works for any command, so a CPU stand-in for
a training job shows up as GPU load in whatever is watching.

## Profiles

`--set gpu.profile=<name>` picks the card. Profiles are YAML files in
`profiles/`, described in [the profile reference](docs/reference/profiles.md).

| Profile | Card | Memory | TDP |
|---|---|---|---|
| `mi210` | Instinct MI210 | 64 GB | 300 W |
| `mi250x` | Instinct MI250X, 16 devices | 64 GB each | 500 W per module |
| `mi300a` | Instinct MI300A | 128 GB | 550 W |
| `mi300x` | Instinct MI300X, the default | 192 GB | 750 W |
| `mi325x` | Instinct MI325X | 256 GB | 1000 W |
| `mi350x` | Instinct MI350X | 288 GB | 1000 W |
| `mi355x` | Instinct MI355X | 288 GB | 1400 W |

An MI300X can also start split in two with `--set gpu.partition=DPX`, which
gives sixteen schedulable 96 GB devices;
[partition allocation](docs/guides/partition-allocation.md) covers it.

### Your own card

If you have an AMD GPU, describe it instead of picking from the list:

```bash
go run ./cmd/capture-profile --name "AMD Radeon RX 9070 XT" -o rx9070xt.yaml
node-agent --config rx9070xt.yaml --profiles profiles
```

`capture-profile` reads the `amdgpu` sysfs tree without root and writes a
profile for the card with the most VRAM;
[examples/captured/rx9070xt.yaml](examples/captured/rx9070xt.yaml) is what it
produced on a real one. Anything it could not read is listed
at the top of the file. A suspended card hides its power caps and sensors, so
run it while the GPU is awake. Unique, hive and xGMI device IDs are
replaced unless you pass `--keep-ids`. A card split into partitions is refused;
switch it to SPX first.

## What is in the image

`node-agent` renders the tree and serves the API and dashboard. `amd-smi` and
`rocm-smi` answer the read commands of the real tools from the same state, with
their flags, JSON and CSV, and print N/A for what the mock does not have.
`fakegpuctl` drives the faults. `libamd_smi.so` implements the calls AMD's GPU
Agent makes and returns `NOT_SUPPORTED` for the rest.

## Where it stops

A workload that opens `/dev/kfd` and expects a driver gets nothing back. The
sysfs attributes are read-only, so writing a power cap changes nothing. The
`amd-smi` output is shaped like the real tool's but is not byte-compatible.
Partition changes made through the dashboard are display state and do not
change what Kubernetes can schedule.
[Simulation depth by area](docs/reference/simulation-depth.md) goes through every
surface and names the test that guards it.

## Repository layout

| Path | Contents |
| --- | --- |
| `cmd/`, `pkg/` | Go: node agent, `amd-smi`, `fakegpuctl`, NRI plugin, renderer, AMD SMI and HIP mocks |
| `charts/fake-gpu/` | Helm chart, templates grouped by component (agent, device plugin, metrics exporter, monitoring) |
| `deploy/` | Docker compose, kind node image, DRA driver image and filter, metrics exporter image, CUSE driver image, example workloads |
| `profiles/` | GPU profiles shared by the image and the chart |
| `test/` | `lib/` shared helpers, `chart/` render-only checks, `container/` Docker checks, `e2e/` cluster suites |
| `docs/` | Guides, reference and contributor pages |
| `demo/` | Presenter walkthroughs |
| `scripts/` | Image and chart builds, docs site, repository and link checks |

## Tests

```bash
go test ./...                    # unit and contract tests
test/chart/run.sh                # chart render contracts, needs only helm
test/container/docker/run.sh     # the Docker mode above, end to end
```

The cluster suites under `test/e2e/` run AMD's device plugin and DRA driver
against all seven profiles and AMD's exporter against the MI300X.
[Testing](docs/contributing/testing.md) lists every check with its
prerequisites and the CI workflow that runs it.

## License

GNU Affero General Public License v3.0, see [LICENSE](LICENSE). AMD's SMI header
and DRA chart keep their own licenses; [NOTICE](NOTICE) lists them.
