# syntax=docker/dockerfile:1
# The e2e mock LLM: a test-only image, apart from build/Dockerfile, which
# builds cmd/ components. Standard library only, so no module download.
#   docker build -f test/e2e/mockllm/Dockerfile -t ghcr.io/kaddieorg/kaddie-mockllm:e2e .
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod ./
COPY test/e2e/mockllm ./test/e2e/mockllm
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/mockllm ./test/e2e/mockllm

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/mockllm /mockllm
USER 65532:65532
ENTRYPOINT ["/mockllm"]
