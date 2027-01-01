# AMD's DRA driver chart

This is `helm-charts-k8s` from https://github.com/ROCm/k8s-gpu-dra-driver, tag
`v1.0.0`, commit `7bf0efa6704371a928b533fce8b33993631bdb8a`. It is AMD's work under
the Apache License 2.0 in `LICENSE`. Four things differ from the original:

- `mockSysPath` in `values.yaml` sets the host directory the driver sees as
  `/sys`. AMD's template has `/sys` fixed.
- `appVersion` is `v1.0.0`, the release the chart installs. AMD's file says `v0.1.0`.
- The init container runs in the driver's image. AMD's pulls busybox for it.
- `version` lacks the leading `v`.

To check, compare this directory with the one at that commit.
