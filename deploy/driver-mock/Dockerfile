# The node agent image plus the CUSE backend: the device helper, the libdrm
# replacement it stages, and the probe the driver tests run. Debian, because
# the libraries are loaded into glibc workloads.
FROM public.ecr.aws/docker/library/golang:1.26-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS build
RUN apt-get update && apt-get install -y --no-install-recommends libdrm-dev libfuse3-dev pkg-config
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p /out/usr/local/bin /out/usr/lib64 /out/usr/include /out/usr/share/fake-gpu /out/etc/fake-gpu /out/opt/fake-gpu/lib
RUN CGO_ENABLED=0 go build -o /out/usr/local/bin/ ./cmd/node-agent ./cmd/nri-plugin ./cmd/amd-smi ./cmd/fakegpuctl
RUN make -C pkg/mocksmi && make -C pkg/hipshim libfakehip.so libamdhip64.so.7
RUN set -eux; \
    cflags="-std=gnu11 -O2 -Wall -Wextra -Werror"; \
    gcc $cflags -pthread -o /out/usr/local/bin/mock-device pkg/mockdriver/native/device.c $(pkg-config --cflags --libs fuse3); \
    gcc $cflags $(pkg-config --cflags libdrm) -fPIC -fvisibility=hidden -shared -Wl,-soname,libdrm_amdgpu.so.1 \
        -o /out/opt/fake-gpu/lib/libdrm_amdgpu.so.1 pkg/mockdriver/native/drm.c; \
    gcc $cflags $(pkg-config --cflags libdrm) -o /out/usr/local/bin/driver-probe test/e2e/driver/probe.c \
        -Wl,-rpath,/opt/fake-gpu/lib /out/opt/fake-gpu/lib/libdrm_amdgpu.so.1
RUN cp pkg/mocksmi/libamd_smi.so pkg/hipshim/libfakehip.so /out/usr/lib64/ && \
    mkdir -p /out/usr/lib64/fake-rocm7 && cp pkg/hipshim/libamdhip64.so.7 /out/usr/lib64/fake-rocm7/ && \
    ln -s libamd_smi.so /out/usr/lib64/libamd_smi.so.27 && \
    ln -s amd-smi /out/usr/local/bin/rocm-smi && \
    cp pkg/hipshim/fakehip.h /out/usr/include/ && \
    cp -r profiles /out/etc/fake-gpu/ && \
    cp -r examples/scenarios /out/usr/share/fake-gpu/

FROM public.ecr.aws/docker/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
# wget is how the tests and the docs reach the agent API from inside the pod.
RUN apt-get update && apt-get install -y --no-install-recommends libfuse3-3 tini wget && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /
# Same healthcheck and root user as the agent image, see the Dockerfile at the root.
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${FAKE_GPU_API_PORT:-8080}/healthz" || exit 1
ENTRYPOINT ["tini", "--"]
CMD ["node-agent"]
