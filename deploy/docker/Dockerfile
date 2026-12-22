FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -mod=vendor -trimpath \
    -ldflags "-s -w -X github.com/akarso/vod/internal/platform/version.Version=${VERSION}" \
    -o /out/vod ./cmd/vod

# vod encoder: the same binary next to ffmpeg (libx264). Build with --target encoder.
# Alpine 3.22 ships FFmpeg 6.1.2.
FROM alpine:3.22 AS encoder
RUN apk add --no-cache ffmpeg && adduser -D -H -u 65532 nonroot
COPY --from=build /out/vod /usr/local/bin/vod
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/vod"]
CMD ["encoder"]

# serve, worker, migrate and the CLI: the binary alone. Last, so it is the default target.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/vod /usr/local/bin/vod
ENTRYPOINT ["/usr/local/bin/vod"]
CMD ["serve"]
