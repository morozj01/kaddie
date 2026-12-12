# syntax=docker/dockerfile:1
# The e2e mutating webhook: a test-only image, apart from build/Dockerfile.
#   docker build -f test/mocks/mutatingwebhook/Dockerfile -t ghcr.io/kaddieorg/kaddie-mockwebhook:e2e .
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY test/mocks/mutatingwebhook ./test/mocks/mutatingwebhook
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/mutating-webhook ./test/mocks/mutatingwebhook/cmd/mutating-webhook

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/mutating-webhook /mutating-webhook
USER 65532:65532
ENTRYPOINT ["/mutating-webhook"]
