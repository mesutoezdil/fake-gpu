# Releases

Every release has a version X.Y.Z, a git tag vX.Y.Z and a
[GitHub release](https://github.com/mesutoezdil/fake-gpu/releases) whose notes list
what changed since the previous release; the notes of the first one, 0.3.0, cover
the whole history. Those notes are the changelog; there is no CHANGELOG.md.
Releases are frequent and small, so read the notes of each version between yours and the new one
before you upgrade.

## Which version to use

Use the newest release, and name its version every time you install. A tag is
never replaced, so the same version always installs the same thing. A version
counts as released once its git tag and GitHub release exist; the tag is created
after the images and the chart, so an image of a version without a release is from a
publish that is not finished yet. An image tag appears only with both
architectures in it: each architecture is pushed without a tag first, and the tag
is set once both are there.

| What | Where |
| --- | --- |
| Chart | `oci://ghcr.io/mesutoezdil/fake-gpu`, version X.Y.Z |
| Agent image | `ghcr.io/mesutoezdil/fake-gpu:vX.Y.Z` |
| Driver image | `ghcr.io/mesutoezdil/fake-gpu-driver:vX.Y.Z` |

The chart installs the images of its own release, so you pick one version, the
chart's. Other images, such as AMD's exporter and DRA driver, keep their own tags
until they change.

There is no `latest` tag, and none is planned. A floating tag would install a
different agent from one day to the next and break the guarantee above, so do not
use one.

## Install and pin

```bash
helm install fake-gpu oci://ghcr.io/mesutoezdil/fake-gpu --version X.Y.Z \
    -n fake-gpu --create-namespace --wait --timeout 10m
```

`--version` pins the chart. To pin the agent image by digest as well, read the
digest of the tag and give it to the chart; the chart renders the tag as
`repository:tag`, so the digest can follow the tag:

```bash
docker buildx imagetools inspect ghcr.io/mesutoezdil/fake-gpu:vX.Y.Z   # the Digest line
helm install fake-gpu oci://ghcr.io/mesutoezdil/fake-gpu --version X.Y.Z \
    --set image.tag=vX.Y.Z@sha256:<digest> -n fake-gpu --create-namespace
```

## Upgrade

```bash
helm upgrade fake-gpu oci://ghcr.io/mesutoezdil/fake-gpu --version X.Y.Z -n fake-gpu
```

Read the notes of every release you skip. When they say an upgrade needs more,
follow them; a release without such a note upgrades with this command alone.
