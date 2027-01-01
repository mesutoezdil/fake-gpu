# Exporter version

The image stays on `v1.5.2` (see `Dockerfile` and `scripts/release.env`).
v1.5.4 was tried and breaks the demo suites because of an exporter bug.

With high resolution mode off, v1.5.4 serves metrics from the snapshot store
(`RefreshStoreServingClients`, `pkg/exporter/metricsutil/metrics.go` lines
157-177) and never resets the gauge vectors, which only `UpdateMetrics` does.
The series of a deleted pod therefore stays, and `mirrorGPUFamiliesToStore` in
`pkg/amdgpu/gpuagent/gpuagent_gpu_store.go` (lines 435-475), which skips the
workload labels in its store key and lets the last child win, can serve it
instead of the new pod. `useSnapshotStoreServing` (same file, line 49) is
`!IsHighResolution`. No mock change can fix this.

With high resolution mode on, health comes from the per-block
`gpu_ecc_uncorrect_*` fields (`processEccHealthFromStore`, `gpuagent_health.go`),
so the chart needs `GPU_ECC_UNCORRECT_UMC` and a crashed card has to report one
uncorrectable error. The mock does both of these now, and it reports power as
the 16-bit not-available value that the v1.5.4 watcher checks for.

Revisit the bump when upstream resets the gauges in the snapshot path.
