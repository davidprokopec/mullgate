# syntax=docker/dockerfile:1
# Multiarch: docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 .
# Base images are pinned by digest; bump tag and digest together.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
ARG TARGETOS TARGETARCH TARGETVARIANT

WORKDIR /src
COPY go.mod ./
COPY cmd/ cmd/
COPY web/ web/

RUN GOARM="${TARGETVARIANT#v}" CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
    go build -trimpath -ldflags="-s -w" -o /mullgate ./cmd/mullgate

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

LABEL org.opencontainers.image.licenses="MIT"

RUN apk add --no-cache \
    wireguard-tools \
    iptables \
    ip6tables \
    iproute2 \
    bash \
    curl \
    supervisor

# Official static Tailscale tarball, verified against the SHA-256 published at
# https://pkgs.tailscale.com/stable/<tarball>.sha256. Bump version and sums together.
ARG TAILSCALE_VERSION=1.94.1
ARG TAILSCALE_SHA256_amd64=84d907bcd6d22f94647aae810ff4383d607c50642c3d744674063b2a76d2461c
ARG TAILSCALE_SHA256_arm64=9438816b47d510f5ea26e577664cf228c8fc4eb323504e7d4f28b4a7d188972d
ARG TAILSCALE_SHA256_arm=c9a60ca41ab7aa88bad8b8802c519fa2dcc53acfe6970af9231a8be145705e78
ARG TARGETARCH
RUN set -eu; \
    case "$TARGETARCH" in \
        amd64) sum="$TAILSCALE_SHA256_amd64" ;; \
        arm64) sum="$TAILSCALE_SHA256_arm64" ;; \
        arm) sum="$TAILSCALE_SHA256_arm" ;; \
        *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    tgz="tailscale_${TAILSCALE_VERSION}_${TARGETARCH}.tgz"; \
    curl -fsSL --proto '=https' --tlsv1.2 -o "/tmp/$tgz" "https://pkgs.tailscale.com/stable/$tgz"; \
    echo "$sum  /tmp/$tgz" | sha256sum -c -; \
    tar xzf "/tmp/$tgz" -C /usr/local/bin --strip-components=1 \
        "tailscale_${TAILSCALE_VERSION}_${TARGETARCH}/tailscaled" \
        "tailscale_${TAILSCALE_VERSION}_${TARGETARCH}/tailscale"; \
    rm "/tmp/$tgz"

WORKDIR /app

COPY --from=builder /mullgate /app/mullgate
COPY docker/entrypoint.sh /app/entrypoint.sh
COPY docker/routing.sh /app/routing.sh
COPY docker/tailscale-up.sh /app/tailscale-up.sh
COPY docker/supervisord.conf /etc/supervisord.conf
COPY LICENSE /usr/share/licenses/mullgate/LICENSE

RUN chmod +x /app/entrypoint.sh /app/routing.sh /app/tailscale-up.sh /app/mullgate

# Needs NET_ADMIN and /dev/net/tun only; the host kernel must provide WireGuard (no SYS_MODULE).
ENTRYPOINT ["/app/entrypoint.sh"]
