# amdsmi.h

`amdsmi.h` is AMD's file, unmodified, under the MIT license in its first lines.
It comes from https://github.com/ROCm/gpu-agent, tag `v1.5.4`, commit
`49050ccfc6cdeff3e2834965a2cbb8f4e7a946db`, path
`sw/nic/third-party/rocm/amd_smi_lib/include/amd_smi/amdsmi.h`, and has the
SHA-256 `62c67e2e721ee51ca07d98f1a5cedcf6d099db1024f9271006be7293b6424ac9`.

The tag has to match the GPU Agent in `deploy/metrics-exporter/Dockerfile`: the
agent is built against this header, and the structures change between releases.
To update, replace the file and run `test/container/smi_abi/run.sh`. Calls that
are new in the header need no edit, `unsupported.c` picks them up when it is
compiled. The header is used without `ENABLE_ESMI_LIB`, so the CPU calls are
not part of the library.

`make` builds `libamd_smi.so` and creates the `libamd_smi.so.27` SONAME link.
Set `OUT` to an existing output directory to build outside this directory.
