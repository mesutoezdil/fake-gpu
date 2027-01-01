# Building

## Images

One script builds everything that is released. Without names it builds all of it.

```bash
CONTAINER_RUNTIME=docker scripts/build-images.sh mock dra
```

| Name | Image | Contents |
| --- | --- | --- |
| `mock` | `fake-gpu` | Agent, tools, SMI and HIP libraries |
| `driver` | `fake-gpu-driver` | The same with the CUSE helper and libdrm |
| `dra` | `amd-gpu-dra-driver` | AMD's DRA driver, built from its release for amd64 and arm64 |
| `exporter` | `amd-device-metrics-exporter` | AMD's exporter with the SMI library replaced |
| `node` | `fake-gpu-node` | A kind node with AMD's container runtime. Only the test clusters use it |
| `chart` | `fake-gpu`, a Helm chart | |

Versions and image names are in `scripts/release.env`. `dra` and `node` compile Go
on your machine, so they need Go. `IMAGE_REGISTRY` changes the prefix of the names;
the chart then needs the new names in its values.

Docker builds, for the architecture of your machine. With Podman installed you get
amd64 and arm64 under one tag, and the script runs a program from each image to see
that it has the right architecture. That needs a buildx builder which can export
images, as `docker buildx create --use` makes one, and QEMU for the other
architecture.

While you work on the agent, a plain `docker build -t fake-gpu:dev .` is enough;
the [quick start](../getting-started.md) installs that image.

## Release

The steps are in [Releasing](releasing.md). `scripts/build-images.sh --push` publishes, from the workflow `release-images`,
started by hand on `main`. It needs Docker, Podman and skopeo. It asks the registry for
every tag first and stops if one exists, so a new release starts with new versions
in `scripts/release.env` and the chart. `scripts/ci/check-repository.py` finds the
places that still name the old one. A pull request with a new version, or a changed
Dockerfile, gets the same build without the push. After a release, start
`driver-backend-published`, which installs what users get.

## Chart

`test/chart/run.sh` renders the chart with good and bad values and checks the
result. It needs only Helm. After a change that should not alter what is
installed, compare two renders as well:

```bash
git stash
helm template fake-gpu charts/fake-gpu > /tmp/before.yaml
git stash pop
helm template fake-gpu charts/fake-gpu | diff /tmp/before.yaml -
```

## This site

The site is `docs/`, the pages in `demo/`, and the Kubernetes section of the
README as quick start.

```bash
python3 -m venv tmp/docs/venv
tmp/docs/venv/bin/pip install --require-hashes -r scripts/docs/requirements.txt
tmp/docs/venv/bin/python scripts/docs/build.py --serve
```

The requirements carry hashes. To change a version, edit
`scripts/docs/requirements.in` and run `uv pip compile scripts/docs/requirements.in
--generate-hashes --universal --python-version 3.12 -o scripts/docs/requirements.txt`.

Without `--serve` it writes the site to `tmp/docs/site`, as CI does. The build
takes only files git knows, so `git add` a new page first and give it a line in
`mkdocs.yml`. It fails on a page without one, on a dead link and on a missing
anchor. Links must work on GitHub too; `scripts/check-links.py` checks that.

Write what you have run. Copy output from the current build, and mark a command
you could not try.
