# Releasing

A release is one pull request and one workflow run.

1. Bump the version and open a pull request.

    ```bash
    scripts/release/bump.sh X.Y.Z
    ```

    The script changes `scripts/release.env`, `charts/fake-gpu/Chart.yaml` and
    [the install guide](../guides/install.md), and refuses a version that is not
    newer. Raise an image suffix in `scripts/release.env` by hand when the image
    changed without the agent, as the comment there says. CI runs
    `scripts/release/bump.sh --check` and `scripts/ci/check-repository.py`, so a
    place that still names the old version fails the pull request. The pull request
    also builds every image without pushing.
2. Merge it, then start the workflow `release-images` on `main`.
3. The workflow refuses to start when the tag vX.Y.Z exists. Otherwise it builds and
   pushes the images, and the chart to `oci://ghcr.io/mesutoezdil/fake-gpu`, then
   creates the tag vX.Y.Z on the commit it built and a GitHub release with generated
   notes. `scripts/build-images.sh` stops when any image or the chart is already
   published, so nothing is replaced.
4. Read the generated notes and edit them on GitHub: say what users must do when an
   upgrade needs more than `helm upgrade`.
5. Start `driver-backend-published`, which installs what users get.

A published version is final. If a release is wrong, bump to the next version; never
move a tag. If the images are published but the release step failed, create the
release by hand for the same commit:

```bash
gh release create vX.Y.Z --target <commit> --generate-notes
```

The workflow never pushes a `latest` tag, see [Releases](../guides/releases.md).
