# kind-aws's own image: one binary for every in-cluster and beside-cluster role. The pod identity webhook
# (`kind-aws webhook`) and agent (`kind-aws agent`) run in the cluster; the load balancer controller
# (`kind-aws lb-controller`) and its proxies (`kind-aws proxy`) run as containers beside the kind nodes.
#
# Distroless, static, non-root by default (the agent and the load balancer controller ask for root where they run).
# Base images are pinned by digest; Renovate moves the pins.

# Cross-compiles on the build host rather than emulating the target.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X github.com/kindstack-io/kind-aws/command.Version=${VERSION}" \
      -o /out/kind-aws ./cmd/kind-aws

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
LABEL org.opencontainers.image.title="kind-aws" \
      org.opencontainers.image.description="The in-cluster parts of kind-aws: a kind cluster shaped like EKS" \
      org.opencontainers.image.source="https://github.com/kindstack-io/kind-aws" \
      org.opencontainers.image.licenses="Apache-2.0"
ENTRYPOINT ["/kind-aws"]

# The published image: GoReleaser's build context holds <os>/<arch>/<binary> for the platform being built, so this
# stage compiles nothing; it ships the same binary as the release archives. See dockers_v2 in .goreleaser.yaml.
FROM runtime AS release
ARG TARGETOS TARGETARCH
COPY ${TARGETOS}/${TARGETARCH}/kind-aws /kind-aws

# Default: built from source (`make image`). Last, so a bare `docker build .` gets it.
FROM runtime
COPY --from=build /out/kind-aws /kind-aws
