# syntax=docker/dockerfile:1
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod ./
COPY test/e2e/capture ./test/e2e/capture
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/capture ./test/e2e/capture

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/capture /capture
USER 65532:65532
ENTRYPOINT ["/capture"]
