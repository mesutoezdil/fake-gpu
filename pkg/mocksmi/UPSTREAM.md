# amdsmi.h

`amdsmi.h` is AMD's file, unmodified, under the MIT license in its first lines.
It comes from https://github.com/ROCm/gpu-agent, tag `v1.5.4`, commit
`49050ccfc6cdeff3e2834965a2cbb8f4e7a946db`, path
`sw/nic/third-party/rocm/amd_smi_lib/include/amd_smi/amdsmi.h`, and has the
SHA-256 `62c67e2e721ee51ca07d98f1a5cedcf6d099db1024f9271006be7293b6424ac9`.

The exporter image is still on GPU Agent v1.5.2 while this header is v1.5.4.
That is safe: between the two tags the only change in the header is extra
`amdsmi_gpu_block_t` enumerators (1<<19 and up) and the value of
`AMDSMI_GPU_BLOCK_LAST`. Every shared value and every structure is identical,
the v1.5.2 agent only loops over blocks up to `AMDSMI_GPU_BLOCK_MPIO`, and the
mock answers the UMC block only. When the header and the agent are moved
together, the structures can change between releases, so check again.
To update, replace the file and run `test/container/smi_abi/run.sh`. Calls that
are new in the header need no edit, `unsupported.c` picks them up when it is
compiled. The header is used without `ENABLE_ESMI_LIB`, so the CPU calls are
not part of the library.

`make` builds `libamd_smi.so` and creates the `libamd_smi.so.27` SONAME link.
Set `OUT` to an existing output directory to build outside this directory.
