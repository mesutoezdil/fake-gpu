# AMD's DRA driver for both architectures; AMD publishes amd64 only.
# scripts/build-images.sh compiles the unmodified source into the context.
FROM public.ecr.aws/docker/library/alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
ARG UPSTREAM_COMMIT
LABEL org.opencontainers.image.source=https://github.com/ROCm/k8s-gpu-dra-driver \
      org.opencontainers.image.revision=$UPSTREAM_COMMIT \
      org.opencontainers.image.licenses=Apache-2.0
# Upgrade past the fixed packages the pinned base lacks.
RUN apk upgrade --no-cache
COPY LICENSE /licenses/LICENSE
COPY gpu-kubeletplugin webhook /usr/bin/
