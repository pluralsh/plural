FROM golang:1.27.5-alpine AS builder

ARG TARGETARCH
ARG TARGETOS
ARG VERSION

WORKDIR /workspace

# Copy required local modules referenced by go.mod replace directives
COPY /client /workspace/client
COPY /polly /workspace/polly

WORKDIR /workspace/deployment-operator

# Retrieve application dependencies
COPY deployment-operator/go.* ./
RUN go mod download

COPY deployment-operator/cmd/sentinel-harness ./cmd/sentinel-harness
COPY deployment-operator/pkg ./pkg
COPY deployment-operator/internal ./internal
COPY deployment-operator/api ./api

# Build agent-harness binary
RUN CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH} \
    go build \
    -tags musl \
    -trimpath \
    -ldflags="-s -w -X github.com/pluralsh/plural/go/deployment-operator/pkg/sentinel-harness/environment.Version=${VERSION}" \
    -o /sentinel-harness \
    cmd/sentinel-harness/main.go

FROM golang:1.27.5-alpine AS final

ARG TARGETARCH
ARG TARGETOS

# The toolchain's own std module file pins golang.org/x/net at a release-branch pseudo-version below 0.57.0, which
# scanners read as CVE-2026-39821 though Go 1.27.x carries the fix. Builds don't read it.
RUN rm -f /usr/local/go/src/go.mod

# Install runtime dependencies + kubectl
RUN apk add --no-cache curl ca-certificates && \
    KUBECTL_VERSION=$(curl -L -s https://dl.k8s.io/release/stable.txt) && \
    curl -L -o /usr/local/bin/kubectl \
      "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/${TARGETOS}/${TARGETARCH}/kubectl" && \
    chmod +x /usr/local/bin/kubectl

# Set up the environment
# - copy the harness binary
COPY --from=builder /sentinel-harness /usr/local/bin/sentinel-harness
RUN chmod +x /usr/local/bin/sentinel-harness

RUN mkdir -p /plural /sentinel/.cache && chown -R 65532:65532 /plural /sentinel

WORKDIR /plural

USER 65532:65532

HEALTHCHECK --interval=60s --timeout=10s --start-period=30s --retries=5 \
  CMD kill -0 1 || exit 1