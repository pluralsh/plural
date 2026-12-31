# Build the binary
FROM golang:1.27.5 as builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION
ARG GIT_COMMIT

WORKDIR /workspace/ai-proxy

# Retrieve application dependencies.
# This allows the container build to reuse cached dependencies.
# Expecting to copy go.mod and if present go.sum.
COPY go/ai-proxy/go.* ./
COPY go/polly /workspace/polly
RUN go mod download

COPY go/ai-proxy/*.go ./
COPY go/ai-proxy/api ./api
COPY go/ai-proxy/args ./args
COPY go/ai-proxy/environment ./environment
COPY go/ai-proxy/internal ./internal
COPY go/ai-proxy/proxy ./proxy

# Update dependencies after copying all source files
RUN go mod tidy

# Build
# the GOARCH has not a default value to allow the binary be built according to the host where the command
# was called. For example, if we call make docker-build in a local env which has the Apple Silicon M1 SO
# the docker BUILDPLATFORM arg will be linux/arm64 when for Apple x86 it will be linux/amd64. Therefore,
# by leaving it empty we can ensure that the container and binary shipped on it will have the same platform.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags "-s -w -X github.com/pluralsh/plural/go/ai-proxy/environment.Version=${VERSION} -X github.com/pluralsh/plural/go/ai-proxy/environment.Commit=${GIT_COMMIT}" -a -o ai-proxy .

# Use distroless as minimal base image to package the manager binary
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/ai-proxy .
USER 65532:65532

ENTRYPOINT ["/ai-proxy"]
HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD ["/ai-proxy", "--help"]
