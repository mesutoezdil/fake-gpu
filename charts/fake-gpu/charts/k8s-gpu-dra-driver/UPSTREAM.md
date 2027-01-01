# AMD's DRA driver chart

This is `helm-charts-k8s` from https://github.com/ROCm/k8s-gpu-dra-driver, tag
`v1.0.0`, commit `7bf0efa6704371a928b533fce8b33993631bdb8a`. It is AMD's work under
the Apache License 2.0 in `LICENSE`. Differences from the original:

- `mockSysPath` in `values.yaml` sets the host directory the driver sees as
  `/sys`. AMD's template has `/sys` fixed.
- `appVersion` is `v1.0.0`, the release the chart installs. AMD's file says `v0.1.0`.
- The init container runs in the driver's image. AMD's pulls busybox for it.
- `version` lacks the leading `v`.
- The ResourceSlice policy matches v1 and both beta APIs. The optional
  webhook requires v1beta1 because AMD's binary only handles that version.
- The webhook uses the configured deployment strategy and a Service name
  limited to 63 characters, including its suffix.
<<<<<<< HEAD
- The webhook's certificate has a configurable duration and renewal window
  (`webhook.certificate`), and its Deployment restarts when the certificate's
  settings change and, through a stakater Reloader annotation, when cert-manager
  renews the secret. AMD's binary loads the certificate only at start and AMD's
  chart never restarts it.
||||||| parent of 054b307 (chart, docs: pull secrets, strict dra values, name fixes)
=======
- Names are DNS-1035 safe and bounded: dots in the release name become
  dashes, the DaemonSet is `<fullname cut to 48>-kubeletplugin`, the
  admission policy and its binding `resourceslices-policy-<fullname cut to 41>`,
  and the webhook Deployment shares the Service's name. AMD's templates
  produce names of up to 78 characters. Names of releases shorter than these
  limits are unchanged.
- The ClusterRole and ClusterRoleBinding have no `metadata.namespace`, as
  they are cluster-scoped. The binding's subject keeps its namespace.
>>>>>>> 054b307 (chart, docs: pull secrets, strict dra values, name fixes)
- A zero healthcheck port reaches the driver, and disabling DeviceClass
  creation skips DRA API discovery for that template.

To check, compare this directory with the one at that commit.
