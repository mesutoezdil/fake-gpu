# The fake-gpu image: node agent, command line tools and the staged libraries.
# Compilers run on the build machine and target TARGETARCH, so building for
# another architecture needs no emulation.

FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26-bookworm AS programs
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
FROM --platform=$BUILDPLATFORM docker.io/library/debian:bookworm-slim AS libraries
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
    && make -B -C /src/hipshim CC=$cc libfakehip.so

FROM docker.io/library/alpine:3.24
LABEL org.opencontainers.image.source=https://github.com/mesutoezdil/fake-gpu
RUN apk add --no-cache tini \
    && mkdir -p /usr/lib64 \
    && ln -s libamd_smi.so /usr/lib64/libamd_smi.so.27 \
    && ln -s amd-smi /usr/local/bin/rocm-smi
COPY --from=libraries /src/mocksmi/libamd_smi.so /src/hipshim/libfakehip.so /usr/lib64/
COPY pkg/hipshim/fakehip.h /usr/include/
COPY --from=programs /out/ /usr/local/bin/
COPY profiles /etc/fake-gpu/profiles
COPY examples/scenarios /usr/share/fake-gpu/scenarios
COPY LICENSE* NOTICE /licenses/
ENTRYPOINT ["tini", "--"]
CMD ["node-agent"]
