# amdsmi.h

`amdsmi.h` is AMD's file, unmodified, under the MIT license in its first lines.
It comes from https://github.com/ROCm/gpu-agent, tag `v1.5.2`, commit
`4ce653089c09ae9be2503425d63d3e4452992813`, path
`sw/nic/third-party/rocm/amd_smi_lib/include/amd_smi/amdsmi.h`, and has the
SHA-256 `6179a07d1fd4a9aa709ed06241f76bb8f8835565e4ad5ef81b57917e1232b714`.

The tag has to match the GPU Agent in `deploy/metrics-exporter/Dockerfile`: the
agent is built against this header, and the structures change between releases.
To update, replace the file and run `test/container/smi_abi/run.sh`. Calls that
are new in the header need no edit, `unsupported.c` picks them up when it is
compiled. The header is used without `ENABLE_ESMI_LIB`, so the CPU calls are
not part of the library.

`make` builds `libamd_smi.so` and creates the `libamd_smi.so.27` SONAME link.
Set `OUT` to an existing output directory to build outside this directory.
