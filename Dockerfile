# syntax=docker/dockerfile:1
ARG BINARY_SOURCE=source-build
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS source-build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go VERSION ./
COPY internal/ ./internal/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags='-s -w -buildid=' -o /out/caddygo .

# The release workflow reuses the exact validated GitHub Release binaries.
FROM scratch AS release-binary
ARG TARGETARCH
COPY dist/caddygo-linux-${TARGETARCH} /out/caddygo

FROM ${BINARY_SOURCE} AS selected-binary
FROM alpine:3.22
ARG VERSION=development
LABEL org.opencontainers.image.title="CaddyGo" \
      org.opencontainers.image.source="https://github.com/lifujie25/CaddyGo" \
      org.opencontainers.image.version=$VERSION
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 65532 caddy \
    && adduser -S -D -H -u 65532 -G caddy caddy \
    && install -d -m 700 -o caddy -g caddy /data
COPY --from=selected-binary --chmod=755 /out/caddygo /usr/local/bin/caddygo
COPY --chmod=755 deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
ENV CADDYGO_CONTAINER=1
ENV XDG_DATA_HOME=/data
VOLUME ["/data"]
EXPOSE 7080 80 443 443/udp
USER 0:0
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
