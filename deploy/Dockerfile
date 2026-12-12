# syntax=docker/dockerfile:1
# Build context is the repository root (see `make docker`).
# The build stage runs on the builder's native platform and cross-compiles for
# TARGETPLATFORM, so multi-arch release builds need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
ARG TARGETOS TARGETARCH
ENV GOOS=$TARGETOS GOARCH=$TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/relay ./cmd/relay && \
    go build -trimpath -ldflags "-s -w" -o /out/fakereceiver ./cmd/fakereceiver

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/relay /out/fakereceiver /
USER nonroot:nonroot
EXPOSE 8080 9090
ENTRYPOINT ["/relay"]
CMD ["serve"]
