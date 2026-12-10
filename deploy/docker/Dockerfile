FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -mod=vendor -trimpath \
    -ldflags "-s -w -X github.com/akarso/vod/internal/platform/version.Version=${VERSION}" \
    -o /out/vod ./cmd/vod

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/vod /usr/local/bin/vod
ENTRYPOINT ["/usr/local/bin/vod"]
CMD ["serve"]
