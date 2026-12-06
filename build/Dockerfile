# syntax=docker/dockerfile:1
# Builds any cmd/ binary into a distroless static image:
#   docker build -f build/Dockerfile --build-arg COMPONENT=kaddie-sessions .
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
ARG COMPONENT
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY pkg ./pkg
COPY prompts ./prompts
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test -d "cmd/${COMPONENT}" \
    && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-X github.com/morozj01/kaddie/pkg/version.Version=${VERSION} -X github.com/morozj01/kaddie/pkg/version.Commit=${COMMIT}" \
      -o /out/component "./cmd/${COMPONENT}"

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/component /component
USER 65532:65532
ENTRYPOINT ["/component"]
