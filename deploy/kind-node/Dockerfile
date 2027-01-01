# A kind node whose containers start through AMD's container runtime.
# scripts/build-images.sh compiles ROCm/container-toolkit into bin/.
ARG BASE_IMAGE=docker.io/kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
FROM $BASE_IMAGE
COPY TOOLKIT-LICENSE /usr/share/doc/amd-container-toolkit/LICENSE
COPY bin/amd-container-runtime bin/amd-ctk /usr/bin/
COPY containerd-config.toml /etc/containerd/conf.d/amd.toml
# Extend kind's configuration instead of replacing it, then make sure that
# containerd accepted the result.
RUN sed -i '1i imports = ["/etc/containerd/conf.d/*.toml"]' /etc/containerd/config.toml \
 && containerd config dump | grep -q "BinaryName = '/usr/bin/amd-container-runtime'"
