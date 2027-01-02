# Testing

The tests are in four groups by what they need: nothing but Go, Helm, Docker, or a
cluster. CI runs all of them, on changes to the code. Before a pull request, run
the first two groups and what covers your change from the others.

## Go, scripts and chart

```bash
gofmt -l .
go vet ./...
go test -race ./...

test/chart/run.sh
python3 -m unittest discover -s test/lib
node test/console/dashboard.js
```

`test/chart/run.sh` renders the chart with Helm and compares the result with what
AMD's components need, including the values it must refuse. It also runs
`test/e2e/dra/test_manifests.py`, which checks the DRA chart's names and
`deploy/dra/sys-remap.sh`. The console test needs
Node.js.

The linters, with the versions CI uses:

```bash
ruff check .                                  # 0.16.9
git ls-files -z '*.sh' | xargs -0 shellcheck -x
actionlint
scripts/check-links.py
scripts/ci/check-repository.py
```

Creating device nodes needs root, so those tests skip themselves elsewhere. A
skip reads `NOT RUN, needs root for mknod`, and `go test -v` shows it. On Linux:

```bash
sudo FAKE_GPU_REQUIRE_ROOT=1 "$(command -v go)" test -count=1 -v ./cmd/node-agent ./cmd/nri-plugin ./pkg/mockdriver ./pkg/sysfs
```

With `FAKE_GPU_REQUIRE_ROOT=1` a test that cannot run as root fails instead of
skipping.

What CI does not cover: the `unit-and-docker` job runs this command without
`./cmd/nri-plugin` and without the variable, so the NRI plugin's
`TestDeviceTakesNumbersOfStagedNode` is skipped there, and any root test that
lost its root would skip without failing. The NRI plugin's behaviour in a
cluster is covered by the `nri` suite. `TestNodesUncoversStaleMount` in
`pkg/mockdriver` also skips, with the reason of the failed bind mount, where
the runner does not allow mounting. Neither macOS nor Windows runs the Linux
tests at all.

## Containers

| Script | What it does |
| --- | --- |
| `test/container/docker/run.sh` | The Docker mode of the README: agent in one container, a reader in a second |
| `test/container/drm/run.sh` | The replacement libdrm_amdgpu: whole-card answers on partition nodes |
| `test/container/smi_abi/run.sh` | The SMI library: exports every call in AMD's header, layout of the structures, and runs under sanitizers |
| `test/container/hipshim/run.sh` | `libfakehip`: limits, managed memory, copies, accounting, visibility, the ROCm 7 soname |
| `test/container/hipshim/live.sh` | The same library against an agent, with AMD's `device_query` sample |
| `test/container/hipcpu/run.sh` | A HIP kernel on the CPU while a card reports load |
| `test/container/dra_discovery/run.sh` | The discovery code of AMD's DRA driver on the tree of every profile, or of the one you name |

The scripts need Docker with Compose. `smi_abi` takes Podman by default; set
`CONTAINER_RUNTIME=docker` for Docker. `SMI_NATIVE=1`, `DRM_NATIVE=1` and `HIPSHIM_NATIVE=1` compile on a Linux machine without a container.

`dra_discovery` also needs git and Go, for AMD's code.
`PARTITION_MODE=DPX test/container/dra_discovery/run.sh mi300x` checks the
partitioned card.

`test/e2e/driver/native.py` belongs here too: it opens the CUSE devices from a
container. It needs a Linux host with the `cuse` module, see
[CUSE and libdrm](../guides/driver-mock.md#check-it).

## Clusters

One script builds the images from your checkout, creates a kind cluster, installs
the chart, runs a suite and deletes the cluster. CI calls the same script.

```bash
scripts/ci/cluster.sh allocation
```

| Suite | Covers |
| --- | --- |
| `allocation` | Console, a pod on a card, restarts; with DRA also claims, sharing, exhaustion, constraints |
| `upstream-dra` | The DRA driver installed on its own: the chart of this repository with its image, then AMD's own chart and image, which is for amd64 |
| `partition` | MI300X in DPX: two containers on one card, reuse of a released half |
| `profile` | Count, scheduling, crash and recovery with the device plugin, for one `PROFILE` |
| `switch` | `helm upgrade` to other GPUs; with DRA also MI300X to DPX and back, with the ResourceSlices after each switch, a new claim, and a claim from before (it stays allocated, its pod keeps running, and its device name stays taken); with the device plugin also that a faulty card leaves `allocatable` and returns |
| `nri` | Pods the NRI plugin changes, pods it leaves alone, HIP in them, and that a pod with one GPU sees only that card in `amd-smi`, with DRA and with the device plugin |
| `telemetry` | A fault through AMD's exporter, Prometheus Operator and Grafana, and pod labels |
| `demo` | The scripts in `demo/` |

| Variable | Values |
| --- | --- |
| `ALLOCATOR` | `dra`, the default, or `device-plugin` |
| `BACKEND` | `nodes`, the default, or `cuse` |
| `PROFILE` | A profile name, for the suite `profile` |
| `CLUSTER_NAME` | Another name than `fake-gpu`, except for the suite `demo` |
| `IMAGE_REGISTRY` | Another name for the images, so that two checkouts do not share tags |
| `KEEP_CLUSTER=1` | Leaves the cluster `fake-gpu` for a look |
| `PUBLISHED=1` | Tests the published release and builds nothing. Needs a login to the registry |

You need Docker, kind, kubectl, Helm, Go and Python 3, and the host ports 3000,
8080, 13000 and 19090. The script stops if a cluster named `fake-gpu` exists, and
uses a kubeconfig of its own in `tmp/ci`. After a failure the logs are in
`tmp/ci/logs`.

The suites call the Python files in `test/e2e`. With `KEEP_CLUSTER=1` you can
repeat one of them:

```bash
export KUBECONFIG=$PWD/tmp/ci/kubeconfig
python3 test/e2e/dra/constraints.py
```

They inject faults and use up all cards, so give them a cluster without other GPU
pods.

<a id="presenter-demos-and-default-dashboards"></a>

### Demos

`test/e2e/demo/presenter.py` runs the commands a presenter types, and checks what
they show. The files in `demo/` have to keep working with it.

## Workflows

| Workflow | Runs |
| --- | --- |
| `lint` | Linters, chart, helpers, console, links |
| `unit-and-docker` | Go and both libraries on amd64 and arm64, then the container scripts |
| `clusters` | Every cluster suite above on a cluster of its own, `native.py`, and AMD's discovery code on all profiles |
| `docs-site` | This site |
| `release-images` | Builds every release image and the chart. By hand it publishes them; on a pull request it builds without pushing |
| `driver-backend-published`, `spur-demo` | By hand only |

`lint`, `unit-and-docker` and `clusters` run on every pull request and every push to
`main`. `docs-site` runs on both when the site's files change, and `release-images`
runs on a pull request that changes the build, its chart or its images. `unit-and-docker` and `clusters`
skip their jobs when a pull request changes only text, and still report through
`unit-and-docker-result` and `clusters-result`. `clusters` builds each image once per
architecture and the suites load it. The Docker Hub images the suites pull (Prometheus,
Grafana, the device plugin) come from a cache of `docker save` archives, filled by
pushes and by pull requests from this repository and only read by pull requests from forks,
so a fork cannot change what `main` loads. The cache is renewed weekly and whenever the
image list changes; see `scripts/ci/image-cache.sh`. The branch requires `lint`, `unit-and-docker-result`
and `clusters-result`; the ruleset on `main` requires the same three.

Three cluster suites are slow and repeat what others cover, so a pull request runs
them only in some cases:

| Suite | Every pull request | Also |
| --- | --- | --- |
| `allocation` with DRA, `nodes` backend | no | yes |
| `demo` with DRA | no | yes |
| `demo` with the device plugin | no | yes |
| every other suite and job of `clusters` | yes | yes |

"Also" means a push to `main`, the weekly schedule, a manual run, and a pull request
that has the label `full-ci` or changes `demo/`, `charts/`, `deploy/`,
`test/e2e/demo/`, `test/e2e/dra/`, `scripts/setup-monitoring.sh`,
`scripts/ci/cluster.sh`, `scripts/ci/image-cache.sh`, or the workflows and actions
that build the images and run the suites. `scripts/ci/changed.sh` decides. Until then a
pull request still runs `allocation` with DRA on the `cuse` backend, which runs the same
checks, and `telemetry` with both allocators, which runs the bundled monitoring. When a
change could break the demos, add the label `full-ci`; the run starts when the label is
added. `clusters-result` passes when these jobs are skipped on purpose.

Releases start from `main`, and the release workflow refuses a commit whose required checks did not pass.

## Write a test

Python tests share `test/lib/e2e.py`: waiting with a timeout, kubectl, HTTP,
Prometheus and Grafana, and a namespace that is dumped on failure and deleted
afterwards. Shell tests source `test/lib/common.sh` for `pass`, `fail`, `expect`
and `eventually`. Both have comments on every function.

A test should fail when the thing it names is broken. Revert your fix once and see
it fail.
