# AMD's DRA driver chart

This is `helm-charts-k8s` from https://github.com/ROCm/k8s-gpu-dra-driver, tag
`v1.0.1`, commit `9eb4e2ea386e34581524b0110e24769654fcb8d2`. It is AMD's work under
the Apache License 2.0 in `LICENSE`. Differences from the original:

- `mockSysPath` in `values.yaml` sets the host directory the driver sees as
  `/sys`. AMD's template has `/sys` fixed.
- `appVersion` is `v1.0.1`, the release the chart installs. AMD's file says `v0.1.0`.
- The init container runs in the driver's image. AMD's pulls busybox for it.
- `version` lacks the leading `v`.
- The ResourceSlice policy matches `resource.k8s.io` v1, v1beta2 and v1beta1.
  The optional webhook, enabled by `webhook.enabled`, matches v1beta1 only,
  because AMD's binary only handles that version. Rendering fails when the
  cluster does not serve `resource.k8s.io/v1beta1` (checked through
  `.Capabilities`, so `helm template` needs `--api-versions` to see a
  cluster without it). The DeviceClass uses the newest of the three versions
  the cluster serves.
- The webhook uses the configured deployment strategy and a Service name
  limited to 63 characters, including its suffix.
- The webhook's certificate has a configurable duration and renewal window
  (`webhook.certificate`), and its Deployment restarts when the certificate's
  settings change and, through a stakater Reloader annotation, when cert-manager
  renews the secret. AMD's binary loads the certificate only at start and AMD's
  chart never restarts it.
- Names are DNS-1035 safe and bounded: the base name is `fullnameOverride`
  if set, else the release name (plus the chart name unless the release name
  contains it). Every dot in it becomes a dash, and it is cut to 63 characters,
  so `fullnameOverride: a.b` gives `a-b` too. The DaemonSet is
  `<fullname cut to 48>-kubeletplugin`, the admission policy and its binding `resourceslices-policy-<fullname cut to 41>`,
  and the webhook Deployment shares the Service's name. AMD's templates
  produce names of up to 78 characters. Names of releases shorter than these
  limits are unchanged.
- The ClusterRole and ClusterRoleBinding have no `metadata.namespace`, as
  they are cluster-scoped. The binding's subject keeps its namespace.
- A zero healthcheck port reaches the driver, and disabling DeviceClass
  creation skips DRA API discovery for that template.

To check, compare this directory with the one at that commit.
