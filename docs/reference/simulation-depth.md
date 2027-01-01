# Simulation depth

What each surface does and where it stops. The last column is the test that
fails when the surface breaks.

| Surface | Simulated | Not simulated | Checked by |
| --- | --- | --- | --- |
| KFD topology | A CPU node per NUMA node, node properties, memory banks, PCIe and xGMI `io_links`, link flags that follow xGMI faults | KFD ioctls, queues, process state | `go test ./pkg/sysfs`, `test/container/dra_discovery/run.sh` |
| Device nodes | `/dev/kfd`, card and render nodes with the real numbers | `open()`, unless the [CUSE image](../guides/driver-mock.md) is used; ioctls in either case | `test/e2e/profile/scheduling.py`, `test/e2e/driver/` |
| PCI and DRM sysfs | IDs, NUMA node, root complex, product name, xGMI hive, memory, clocks, hwmon, RAS and retired pages, updated every second | Attributes that can be written, fan, voltage, firmware files, PCI resources | `TestTelemetry` in `pkg/sysfs` |
| Allocation | AMD's device plugin and DRA driver on the mock tree, health through the device plugin, MI300X in DPX | Partition changes at run time as schedulable devices; health in the DRA driver, which has none | `test/e2e/profile/`, `test/e2e/dra/` |
| AMD SMI library | The calls GPU Agent v1.5.2 makes: identity, power, temperature, clocks, VRAM, ECC, bad pages, xGMI errors, thermal violations. Also the partition modes of a card, with XCCs as the only resource | Control calls, events and profiler counters, which return "not supported" | `test/container/smi_abi/run.sh` |
| Command line tools | The read commands of `amd-smi` and `rocm-smi` from ROCm 7.0 with their flags, JSON and CSV | Commands that change a card. Values the mock lacks, such as firmware, voltage and fan, are N/A | `cmd/amd-smi/main_test.go` |
| Metrics | AMD's exporter unmodified, with pod labels; pages and xGMI links from the agent | Exporter metrics that need a value the mock lacks | `test/e2e/telemetry/` |
| Load, power, heat | Load sets power, power sets temperature with a lag, throttling from 100 C | Fan curves, power per rail, the timing of any real card | `TestTelemetryFollowsLoad`, `TestBusyHoldsRequestedLoad` |
| Faults | Crash, overheating, ECC, throttling, retired pages, xGMI link down, and recovery | Reset sequences of the driver, a fault that spreads between two halves of a card | `TestFaultsReachTheTree` |
| Kernel log | One line per fault and recovery, if switched on | Everything else the driver logs | `TestKernelLog` |
| Profiles | Seven Instinct models, capture from a real card | Different models on one node | `TestShippedProfiles`, `TestCaptureRoundTrip` |
| HIP devices and memory | Enumeration, properties, visibility variables, allocation up to the card's VRAM, copies, usage per process | Kernels, streams, events, managed memory, programs linked to `libamdhip64` | `test/container/hipshim/` |
| Computing | Nothing. [HIP on the CPU](../guides/hip.md#real-kernels-on-the-cpu) runs beside the mock, and `fakegpuctl exec` reports the load you ask for | GPU code, ROCm libraries, DMA, SR-IOV | `test/container/hipcpu/run.sh` |
