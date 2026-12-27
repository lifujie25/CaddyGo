# syntax=docker/dockerfile:1
ARG BINARY_SOURCE=source-build
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS source-build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go VERSION ./
COPY public/ ./public/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags='-s -w -buildid=' -o /out/caddy-manager .

# The release workflow reuses the exact validated GitHub Release binaries.
FROM scratch AS release-binary
ARG TARGETARCH
COPY dist/caddy-manager-linux-${TARGETARCH} /out/caddy-manager

FROM ${BINARY_SOURCE} AS selected-binary
FROM alpine:3.22
ARG VERSION=development
LABEL org.opencontainers.image.title="Caddy Manager Go" \
      org.opencontainers.image.source="https://github.com/lifujie25/CaddyManager-go" \
      org.opencontainers.image.version=$VERSION
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 65532 caddy \
    && adduser -S -D -H -u 65532 -G caddy caddy \
    && install -d -m 700 -o caddy -g caddy /data
COPY --from=selected-binary --chmod=755 /out/caddy-manager /usr/local/bin/caddy-manager
ENV CADDY_MANAGER_HOST=0.0.0.0 CADDY_MANAGER_PORT=7080 CADDY_MANAGER_DATA=/data
VOLUME ["/data"]
EXPOSE 7080 80 443 443/udp
USER 65532:65532
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/caddy-manager"]
