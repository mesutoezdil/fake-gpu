# AMD's metrics exporter and GPU Agent, unmodified, with the mock
# libamd_smi.so in place of AMD's. Build from the repository root.
#
# AMD ships x86-64 only. On arm64 the two binaries run under QEMU, started by a
# native shell, so the node needs no binfmt handler.
FROM --platform=linux/amd64 docker.io/rocm/device-metrics-exporter:v1.5.4@sha256:435f01bb20470c905f65e5fa09756210030a96fd6c9c17ab1a0c4fb5cda9185c AS amd

FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS smi
RUN apt-get update && apt-get install -y --no-install-recommends gcc-x86-64-linux-gnu libc6-dev-amd64-cross make
COPY pkg/mocksmi /src
RUN make -C /src -B CC=x86_64-linux-gnu-gcc

FROM public.ecr.aws/docker/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS native
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends busybox-static \
 && mkdir /native && cp /bin/busybox /native/ && /native/busybox --install -s /native \
 && if [ "$TARGETARCH" != amd64 ]; then \
      apt-get install -y --no-install-recommends qemu-user-static && cp /usr/bin/qemu-x86_64-static /native/qemu-x86_64; \
    fi

FROM scratch
COPY --from=amd / /
COPY --from=native /native /native
COPY --from=smi /src/libamd_smi.so /home/amd/lib/libamd_smi.so.27
COPY charts/fake-gpu/files/metrics-exporter.json /etc/metrics/config.json
COPY deploy/metrics-exporter/entrypoint.sh /entrypoint.sh
# As in AMD's image, plus /native.
ENV PATH=/native:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/home/amd/bin:/opt/rocm/bin \
    LD_LIBRARY_PATH=/home/amd/lib:/opt/rocm/lib:/opt/rocm-10.0.0/lib/rocm_sysdeps/lib \
    GPUAGENT_EVENTS_DISABLE=1 \
    AMD_METRICS_EXPORTER_ENABLE_CPER=1
EXPOSE 5000
ENTRYPOINT ["/native/sh", "/entrypoint.sh"]
