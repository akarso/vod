# syntax=docker/dockerfile:1.7
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -mod=vendor -trimpath \
    -ldflags "-s -w -X github.com/akarso/vod/internal/platform/version.Version=${VERSION}" \
    -o /out/vod ./cmd/vod

# vod encoder: the same binary next to ffmpeg (libx264) and Shaka Packager.
# Build with --target encoder. Alpine 3.22 ships FFmpeg 6.1.2; the packager
# is the static release binary, pinned by checksum.
FROM alpine:3.22 AS encoder
RUN apk add --no-cache ffmpeg && adduser -D -H -u 65532 nonroot
ADD --checksum=sha256:7a3cf35ad146fd7810b4ededab363c8a3e6121d1b2c8391f53863126186f9ee6 https://github.com/shaka-project/shaka-packager/releases/download/v3.9.3/packager-linux-x64 /usr/local/bin/packager
RUN chmod 0755 /usr/local/bin/packager
COPY --from=build /out/vod /usr/local/bin/vod
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/vod"]
CMD ["encoder"]

# serve, worker, migrate and the CLI: the binary alone. Last, so it is the default target.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/vod /usr/local/bin/vod
ENTRYPOINT ["/usr/local/bin/vod"]
CMD ["serve"]
