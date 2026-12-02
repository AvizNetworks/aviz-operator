# Build the manager binary
# Override BASE_IMAGE to build from another registry, e.g. docker.io/library/golang:1.26
ARG BASE_IMAGE=golang:1.26
FROM ${BASE_IMAGE} AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer.
# The ONES SDK is a private module, fetched over the SSH key forwarded by `docker build --ssh`.
ENV GOPRIVATE=github.com/aviznetworks/*
RUN --mount=type=ssh mkdir -p -m 0700 /root/.ssh && ssh-keyscan github.com >> /root/.ssh/known_hosts && \
    git config --global url."git@github.com:aviznetworks/".insteadOf "https://github.com/aviznetworks/" && \
    go mod download

# Copy the Go source (relies on .dockerignore to filter)
COPY . .

# Build
# the GOARCH has no default value to allow the binary to be built according to the host where the command
# was called. For example, if we call make docker-build in a local env which has the Apple Silicon M1 SO
# the docker BUILDPLATFORM arg will be linux/arm64 when for Apple x86 it will be linux/amd64. Therefore,
# by leaving it empty we can ensure that the container and binary shipped on it will have the same platform.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -o manager cmd/main.go

# Package the manager binary on the Red Hat Universal Base Image, with the labels
# and license that Red Hat certification checks for.
FROM registry.access.redhat.com/ubi9/ubi-micro:9.9
ARG VERSION=0.0.1
LABEL name="aviz-operator" \
      vendor="Aviz Networks" \
      version="${VERSION}" \
      release="1" \
      summary="Aviz ONES Spectrum-X operator" \
      description="Manages ONES tenants, GPU allocations and VPC peerings from Kubernetes." \
      maintainer="Aviz Networks"
WORKDIR /
# ubi-micro has no CA bundle; Red Hat's, from ubi-minimal, lets the operator
# verify a ONES certificate issued by a public or company CA.
COPY --from=registry.access.redhat.com/ubi9/ubi-minimal:9.9 /etc/pki/tls/certs/ca-bundle.crt /etc/pki/tls/certs/ca-bundle.crt
COPY LICENSE /licenses/LICENSE
COPY --from=builder /workspace/manager .
USER 65532:65532

ENTRYPOINT ["/manager"]
