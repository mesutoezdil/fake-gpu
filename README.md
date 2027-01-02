<p align="center">
  <img src="docs/img/title.svg" alt="F@k£ @₥Đ" width="640">
</p>

Test AMD GPU software without a GPU. fake-gpu makes your machine look like it
has eight AMD Instinct cards. AMD's own Kubernetes tools and `amd-smi` see them,
and you can load them, heat them up and break them.

![the fake-gpu console, a mixing desk with a strip per card: two faders pushed up, one card throttling, one with retired pages, one with its xGMI link down](docs/img/console.png)

It does not run GPU code. It is for testing scheduling, monitoring and what
happens when a card fails.

## Try it

You need Docker.

```bash
git clone https://github.com/mesutoezdil/fake-gpu && cd fake-gpu
docker compose -f deploy/docker/compose.yaml up -d --build
```

Open [localhost:8080](http://localhost:8080). Push a fader up to load a card.
Press a key to break it.

You can do the same in the terminal:

```bash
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
0    AMD Instinct MI300X  healthy         89 C  729 W  97 %  0    0
1    AMD Instinct MI300X  throttling      39 C  71 W   3 %   0    0
2    AMD Instinct MI300X  page_retired    44 C  122 W  1 %   0    2
3    AMD Instinct MI300X  healthy         45 C  147 W  5 %   0    0
4    AMD Instinct MI300X  healthy         77 C  566 W  70 %  0    0
5    AMD Instinct MI300X  xgmi_link_down  46 C  151 W  5 %   0    0
6    AMD Instinct MI300X  healthy         45 C  161 W  7 %   0    0
7    AMD Instinct MI300X  healthy         46 C  132 W  2 %   0    0
```

The cards warm up slowly, like real ones. This list is from 45 seconds later.
`fgpu amd-smi monitor` shows the same cards in AMD's format.

To stop: `docker compose -f deploy/docker/compose.yaml down -v`

## On Kubernetes

You need Docker, kubectl, Helm and kind v0.33 or newer. To install the published
release into a cluster you have, run the command below. On a kind cluster
it took about 2m17s:

```bash
helm install fake-gpu oci://ghcr.io/mesutoezdil/fake-gpu --version 0.3.1 \
    --namespace fake-gpu --create-namespace --wait
```

If the cluster node has a real `/dev/dri`, as on OrbStack and Docker Desktop,
add `--set keepRealNodes=true`, explained below.

To build from the repository instead, the developer path, run this in it:

```bash
kind create cluster --name fake-gpu --image kindest/node:v1.37.0 \
    --config deploy/kind-node/kind-config.yaml

docker build -t fake-gpu:dev .
kind load docker-image fake-gpu:dev --name fake-gpu

helm install fake-gpu charts/fake-gpu -n fake-gpu --create-namespace \
    --set image.repository=fake-gpu --set image.tag=dev --set image.pullPolicy=Never \
    --set dra.image.repository=docker.io/rocm/k8s-gpu-dra-driver --set dra.image.tag=v1.0.1 \
    --set monitoring.enabled=false --set metricsExporter.enabled=false
```

The chart opens no node port, so the console is not on the host yet. Run
`kubectl -n fake-gpu port-forward svc/fake-gpu-metrics 8080:8080`, or add
`--set dashboard.enabled=true` to the install above to use the node port the kind
configuration maps to [localhost:8080](http://localhost:8080).

If the cluster node has a real `/dev/dri`, as on OrbStack and Docker Desktop
(`docker exec fake-gpu-control-plane ls /dev/dri` prints something), the agent
stops with `belongs to a real device` and restarts in a loop. Add
`--set keepRealNodes=true` to the `helm install` command. The fake cards then sit
beside the real device, which no pod asks for. `demo/setup.sh` does this by itself.

`docker.io/rocm/k8s-gpu-dra-driver` is AMD's image and exists for amd64 only, so
it does not run on an arm64 machine such as an Apple silicon Mac. There, build the
driver image instead, load it and drop the two `dra.image` settings:

```bash
ARCHES=arm64 scripts/build-images.sh dra
kind load docker-image ghcr.io/mesutoezdil/amd-gpu-dra-driver:v1.0.1-fake.1 --name fake-gpu
```

`scripts/build-images.sh` builds the driver, node, agent, exporter and driver-mock
images of a release for amd64 and arm64. The one exception inside them is AMD's
exporter program, which is x86-64 only and runs under QEMU on arm64.

After about a minute the agent is ready and `kubectl get resourceslices` lists eight
GPUs. Check both, because the slices stay listed while a broken agent restarts:

```bash
kubectl -n fake-gpu rollout status ds/fake-gpu
kubectl get resourceslices
```

Now a pod can [ask for one](docs/guides/dra.md).

To delete the cluster: `kind delete cluster --name fake-gpu`

| I want to | Guide |
| --- | --- |
| use `amd.com/gpu` in my pods | [Device plugin](docs/guides/device-plugin.md) |
| see the cards in Prometheus and Grafana | [Full install](docs/guides/install.md) |
| split a card in two | [Partitions](docs/guides/partition-allocation.md) |

## Load or break a card

| Command | What happens |
|---|---|
| `crash` | The card is gone |
| `overheat` | The card is at 105 C and slows down |
| `throttle` | Half the power, half the clock |
| `ecc-error` | A memory error that cannot be corrected |
| `retire-page` | Bad memory pages |
| `xgmi-down` | The links to the other cards are down |
| `busy util=90` | 90 percent load |
| `idle` | No load |
| `recover` | Everything is fine again |

You see the fault where a real one would show: in `amd-smi`, in sysfs and, if the
metric exists, in Prometheus. [Faults](docs/guides/faults.md) has the details.

For CI, write the faults and the expected results in a file. `fakegpuctl run`
fails if a result is wrong:

```bash
fgpu fakegpuctl run /usr/share/fake-gpu/scenarios/thermal-runaway.yaml
```

## Choose a card

Add `--set gpu.profile=<name>` to the Helm command.

| Name | Card | Memory | Power |
|---|---|---|---|
| `mi210` | MI210 | 64 GB | 300 W |
| `mi250x` | MI250X, 16 GPUs | 64 GB each | 500 W per module |
| `mi300a` | MI300A | 128 GB | 550 W |
| `mi300x` | MI300X, the default | 192 GB | 750 W |
| `mi325x` | MI325X | 256 GB | 1000 W |
| `mi350x` | MI350X | 288 GB | 1000 W |
| `mi355x` | MI355X | 288 GB | 1400 W |
| `rx6900xt` | Radeon RX 6900 XT as a [WSL guest](docs/guides/wsl.md) | 16 GB | 300 W |

You can also [copy your own AMD card](docs/reference/profiles.md#copy-your-own-card).

## What does not work

- GPU programs do not run. A HIP program can find the cards and
  [allocate memory](docs/guides/hip.md), but not start a kernel.
- Settings are read-only. You cannot change a power limit, for example.
- Numbers are made up to look right. Do not use them to plan real hardware.

[Simulation depth](docs/reference/simulation-depth.md) lists what is simulated and
how it is tested.

## More

[All guides](docs/index.md) · [HTTP API](docs/reference/api.md) ·
[Problems and fixes](docs/troubleshooting.md) ·
[Build and test](docs/contributing/testing.md)

License: [AGPL-3.0](LICENSE). Files from AMD keep their own licenses, see
[NOTICE](NOTICE).
