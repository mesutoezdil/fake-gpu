# The fake-gpu image: node agent, command line tools and the staged libraries.
# Compilers run on the build machine and target TARGETARCH, so building for
# another architecture needs no emulation.

FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/golang:1.26-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS programs
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY pkg pkg
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags='-s -w' -o /out/ \
    ./cmd/node-agent ./cmd/nri-plugin ./cmd/amd-smi ./cmd/fakegpuctl

# Workloads load these from glibc distributions, so they are linked against
# Debian's glibc even though the image itself is Alpine.
FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS libraries
ARG TARGETARCH
RUN apt-get update \
    && apt-get install -y --no-install-recommends make "crossbuild-essential-$TARGETARCH" \
    && rm -rf /var/lib/apt/lists/*
COPY pkg/mocksmi /src/mocksmi
COPY pkg/hipshim /src/hipshim
RUN case "$TARGETARCH" in \
        amd64) cc=x86_64-linux-gnu-gcc ;; \
        arm64) cc=aarch64-linux-gnu-gcc ;; \
        *) echo "no compiler for $TARGETARCH" >&2; exit 1 ;; \
    esac \
    && make -B -C /src/mocksmi CC=$cc libamd_smi.so \
    && make -B -C /src/hipshim CC=$cc libfakehip.so libamdhip64.so.7

FROM public.ecr.aws/docker/library/alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
LABEL org.opencontainers.image.source=https://github.com/mesutoezdil/fake-gpu
# Upgrade past the fixed packages the pinned base lacks.
RUN apk upgrade --no-cache && apk add --no-cache tini \
    && mkdir -p /usr/lib64 \
    && ln -s libamd_smi.so /usr/lib64/libamd_smi.so.27 \
    && ln -s amd-smi /usr/local/bin/rocm-smi
COPY --from=libraries /src/mocksmi/libamd_smi.so /src/hipshim/libfakehip.so /usr/lib64/
# Under the ROCm 7 soname, in a directory of its own so that it never shadows a
# real ROCm install; a program opts in with LD_LIBRARY_PATH.
COPY --from=libraries /src/hipshim/libamdhip64.so.7 /usr/lib64/fake-rocm7/
COPY pkg/hipshim/fakehip.h /usr/include/
COPY --from=programs /out/ /usr/local/bin/
COPY profiles /etc/fake-gpu/profiles
COPY examples/scenarios /usr/share/fake-gpu/scenarios
COPY LICENSE* NOTICE /licenses/
# The agent serves /healthz on its API port. Kubernetes ignores this and uses the
# probes of the chart. The same image runs other commands, which have no such
# port and report unhealthy; that is harmless. FAKE_GPU_API_PORT matches --api.
# The agent stays root: it creates device nodes and state files on host paths.
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${FAKE_GPU_API_PORT:-8080}/healthz" || exit 1
ENTRYPOINT ["tini", "--"]
CMD ["node-agent"]
