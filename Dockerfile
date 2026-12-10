# syntax=docker/dockerfile:1
ARG GO_VERSION=1.27.1

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" -o /out/server ./cmd/server

# debug-nonroot = distroless + busybox, so `kubectl exec -it <pod> -- /busybox/sh` works.
FROM gcr.io/distroless/static-debian12:debug-nonroot AS app
ARG VERSION=dev
LABEL org.opencontainers.image.source=https://github.com/rhapsody008/zy-ndk-demo \
      org.opencontainers.image.title=zy-ndk-demo \
      org.opencontainers.image.description="NDK Photo Journal - persistent data replicated between NKP clusters" \
      org.opencontainers.image.version=${VERSION}
COPY --from=build /out/server /server
USER nonroot
EXPOSE 8080
ENTRYPOINT ["/server"]
