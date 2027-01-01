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
    also builds every image for both architectures and runs the merge job without
    pushing.
2. Merge it, then start the workflow `release-images` on `main`.
3. The workflow refuses to start when the tag vX.Y.Z exists, and when the checks
   that `main` requires (`lint`, `unit-and-docker-result`, `clusters-result`) have
   not passed on the commit it runs on. Otherwise it builds every image on a
   machine of each architecture at once (`ubuntu-24.04` for amd64,
   `ubuntu-24.04-arm` for arm64) and pushes each by digest without a tag. One job
   then joins the two digests of each image into its release tag and pushes the
   chart to `oci://ghcr.io/mesutoezdil/fake-gpu`. Last it creates the tag vX.Y.Z on
   the commit it built and a GitHub release with generated notes. The tag comes
   last, so nothing is final before every image and the chart are out. The
   publish takes about 10 minutes. `scripts/build-images.sh` never replaces a
   published tag; run by hand with podman it still builds and pushes everything
   itself.
4. Read the generated notes and edit them on GitHub: say what users must do when an
   upgrade needs more than `helm upgrade`.
5. Start `driver-backend-published`, which installs what users get.

A version is final once its git tag exists; never move a tag. If a release is wrong,
bump to the next version. The repository protects `v*` tags from deletion and
updates.

If the run fails before the tag, for example while pushing the last image or
creating the release, start `release-images` again on the same commit, or rerun the
failed jobs. The first job asks the registry what is missing
(`scripts/build-images.sh --missing`): every image and the chart that the registry
already has for this version is kept, its digest printed, and only the rest is
built and pushed. Digests pushed without a tag by a run that stopped before the
merge are unreferenced and harmless. Check those digests against the first run's log. If the code
changed after a partial publish, bump the version instead of resuming.

The workflow never pushes a `latest` tag, see [Releases](../guides/releases.md).
